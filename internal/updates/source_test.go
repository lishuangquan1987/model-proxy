package updates

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/netproxy"
)

const (
	testRepo   = "lishuangquan1987/model-proxy"
	testTarget = "windows-amd64"
	testAsset  = "https://github.com/lishuangquan1987/model-proxy/releases/download/v0.2.0/model-proxy-0.2.0-windows-amd64.tar.gz"
)

func manifestJSON(version string) string {
	return fmt.Sprintf(`{"version":%q,"notes":"test notes","url":%q,"size":123,"signature":"sig","signature2":"sig2"}`, version, testAsset)
}

// testClient 信任一组 httptest TLS 服务器的自签证书（每个服务器证书不同可能
// 不同，所以统一加入 RootCAs）。
func testClient(t *testing.T, servers ...*httptest.Server) *http.Client {
	t.Helper()
	pool := x509.NewCertPool()
	for _, srv := range servers {
		pool.AddCert(srv.Certificate())
	}
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.TLSClientConfig = &tls.Config{RootCAs: pool}
	t.Cleanup(tr.CloseIdleConnections)
	return &http.Client{Transport: tr}
}

func TestSourceUsesPackageMirrorList(t *testing.T) {
	s := NewSource(testRepo, testTarget, nil)
	got := s.mirrorBases()
	want := Mirrors()
	if len(want) != 16 {
		t.Fatalf("Mirrors() returned %d prefixes, want 16", len(want))
	}
	if len(got) != len(want) {
		t.Fatalf("mirror count = %d, want len(Mirrors()) = %d", len(got), len(want))
	}
	for i := range want {
		if !strings.HasPrefix(want[i], "https://") || !strings.HasSuffix(want[i], "/") {
			t.Fatalf("Mirrors()[%d] = %q, want https prefix with trailing slash", i, want[i])
		}
		if got[i] != strings.TrimRight(want[i], "/")+"/" {
			t.Fatalf("mirror[%d] = %q, want %q from Mirrors()", i, got[i], want[i])
		}
	}
	// 显式传入空列表表示不用镜像（测试用），nil 才回退共享清单。
	s.Mirrors = []string{}
	if n := len(s.mirrorBases()); n != 0 {
		t.Fatalf("explicit empty mirror list produced %d mirrors", n)
	}
}

func TestSourceMirrorBasesNormalizesAndDeduplicates(t *testing.T) {
	s := &Source{Mirrors: []string{" https://a.example/ ", "https://a.example", "", "https://b.example//"}}
	got := s.mirrorBases()
	want := []string{"https://a.example/", "https://b.example/"}
	if len(got) != len(want) {
		t.Fatalf("mirrorBases() = %q, want %q", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("mirrorBases()[%d] = %q, want %q", i, got[i], want[i])
		}
	}
}

func TestSourceTargetForRuntime(t *testing.T) {
	want := runtime.GOOS + "-" + runtime.GOARCH
	if runtime.GOOS == "darwin" {
		want = "darwin-universal"
	}
	if got := TargetForRuntime(); got != want {
		t.Fatalf("TargetForRuntime() = %q, want %q", got, want)
	}
}

func TestManifestIgnoresInvalidAndSlowMirrors(t *testing.T) {
	var fastHits, validHits atomic.Int32
	htmlStarted := make(chan struct{})
	var htmlOnce sync.Once
	invalidHTML := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/update-windows-amd64.json") {
			t.Errorf("invalid server path = %q", r.URL.Path)
		}
		fastHits.Add(1)
		htmlOnce.Do(func() { close(htmlStarted) })
		w.Header().Set("Content-Type", "text/html")
		_, _ = io.WriteString(w, "<html><body>mirror portal</body></html>")
	}))
	defer invalidHTML.Close()
	notFound := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	}))
	defer notFound.Close()
	// 有效但很慢的镜像：请求会一直挂到上下文取消；Manifest 等 RankGrace 后
	// 就采用已收到的合法清单，不会因为它而拖慢检查。
	slowValid := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-time.After(30 * time.Second):
			_, _ = io.WriteString(w, manifestJSON("0.5.0-slow"))
		}
	}))
	defer slowValid.Close()
	valid := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// 等 HTML 镜像确实收到请求再回答：避免断言依赖 goroutine 调度顺序。
		select {
		case <-htmlStarted:
		case <-r.Context().Done():
			return
		}
		validHits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, manifestJSON("0.5.0"))
	}))
	defer valid.Close()

	s := &Source{
		Repo:   testRepo,
		Target: testTarget,
		// 无效镜像排在前面 + 一个永不返回的慢镜像；只有 valid 返回合法清单。
		Mirrors:   []string{invalidHTML.URL, notFound.URL, slowValid.URL, valid.URL},
		RankGrace: 100 * time.Millisecond,
	}
	// valid 镜像要等 HTML 请求先到；两段请求在负载高 / 杀软扫描时可能超过 1 秒，
	// 给 15 秒上限避免测试自身因过紧 deadline 偶发失败（正常路径仍毫秒级返回）。
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	rc, err := s.Manifest(ctx, false)
	if err != nil {
		t.Fatalf("Manifest: %v", err)
	}
	body, err := io.ReadAll(rc)
	_ = rc.Close()
	if err != nil {
		t.Fatalf("read manifest: %v", err)
	}
	if got := string(body); got != manifestJSON("0.5.0") {
		t.Fatalf("manifest = %q, want valid mirror's body", got)
	}
	if fastHits.Load() == 0 || validHits.Load() == 0 {
		t.Fatalf("race did not query all candidates: html=%d valid=%d", fastHits.Load(), validHits.Load())
	}
}

func TestManifestPrefersNewestOverFastStaleMirror(t *testing.T) {
	staleHit := make(chan struct{}, 1)
	stale := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case staleHit <- struct{}{}:
		default:
		}
		_, _ = io.WriteString(w, manifestJSON("0.1.0"))
	}))
	defer stale.Close()
	freshBody := fmt.Sprintf(`{"version":"0.2.1","notes":"test notes","url":%q,"size":456,"signature":"sig","signature2":"sig2"}`, testAsset)
	fresh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-staleHit:
		case <-r.Context().Done():
			return
		}
		// 旧缓存先到；新清单慢一些，但仍在竞速窗口内。
		select {
		case <-time.After(200 * time.Millisecond):
			_, _ = io.WriteString(w, freshBody)
		case <-r.Context().Done():
		}
	}))
	defer fresh.Close()

	s := &Source{
		Repo: testRepo, Target: testTarget,
		Mirrors:   []string{stale.URL, fresh.URL},
		RankGrace: 2 * time.Second,
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	rc, err := s.Manifest(ctx, false)
	if err != nil {
		t.Fatalf("Manifest: %v", err)
	}
	body, err := io.ReadAll(rc)
	_ = rc.Close()
	if err != nil {
		t.Fatalf("read manifest: %v", err)
	}
	if got := string(body); got != freshBody {
		t.Fatalf("manifest = %q, want newest version 0.2.1, not the fast stale 0.1.0", got)
	}
	// Open 的续传/截断判断用选中清单的 size，不能沿用先到的旧缓存 size。
	if got := s.expectedSize(testAsset); got != 456 {
		t.Fatalf("expectedSize = %d, want 456 from the selected manifest", got)
	}
}

func TestManifestPicksHighestOfSeveralValidMirrors(t *testing.T) {
	var servers []*httptest.Server
	var mirrors []string
	for _, version := range []string{"0.9.0", "0.10.0", "0.2.1", "0.10.0-rc.1"} {
		version := version
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.WriteString(w, manifestJSON(version))
		}))
		servers = append(servers, srv)
		mirrors = append(mirrors, srv.URL)
	}
	defer func() {
		for _, srv := range servers {
			srv.Close()
		}
	}()
	// 全部镜像都已作答时应当立即决定，不能总是空等 RankGrace。
	s := &Source{Repo: testRepo, Target: testTarget, Mirrors: mirrors, RankGrace: 5 * time.Second}
	start := time.Now()
	rc, err := s.Manifest(context.Background(), false)
	if err != nil {
		t.Fatalf("Manifest: %v", err)
	}
	body, err := io.ReadAll(rc)
	_ = rc.Close()
	if err != nil {
		t.Fatalf("read manifest: %v", err)
	}
	if got := string(body); got != manifestJSON("0.10.0") {
		t.Fatalf("manifest = %q, want highest stable version 0.10.0", got)
	}
	if elapsed := time.Since(start); elapsed > 3*time.Second {
		t.Fatalf("Manifest took %v with all mirrors answered, want no wait for RankGrace", elapsed)
	}
}

func TestManifestCancelledDuringGrace(t *testing.T) {
	fastHit := make(chan struct{}, 1)
	fast := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case fastHit <- struct{}{}:
		default:
		}
		_, _ = io.WriteString(w, manifestJSON("0.2.1"))
	}))
	defer fast.Close()
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	defer slow.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		<-fastHit
		// 给 Manifest 时间收到首个合法响应并进入 RankGrace 等待。
		time.Sleep(200 * time.Millisecond)
		cancel()
	}()
	s := &Source{
		Repo: testRepo, Target: testTarget,
		Mirrors:   []string{fast.URL, slow.URL},
		RankGrace: 10 * time.Second,
	}
	rc, err := s.Manifest(ctx, false)
	if rc != nil {
		_ = rc.Close()
		t.Fatal("Manifest returned a manifest after its context was cancelled")
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Manifest error = %v, want context.Canceled", err)
	}
}

func TestManifestRejectsNonManifestResponses(t *testing.T) {
	html := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "<html>portal page</html>")
	}))
	defer html.Close()
	badJSON := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"version":"0.5.0"}`) // 缺 url
	}))
	defer badJSON.Close()
	s := &Source{
		Repo: testRepo, Target: testTarget,
		Mirrors:       []string{html.URL, badJSON.URL},
		HeaderTimeout: 400 * time.Millisecond,
	}
	_, err := s.Manifest(context.Background(), false)
	if err == nil {
		t.Fatal("Manifest succeeded for HTML / incomplete manifests")
	}
	if !errors.Is(err, errManifest) {
		t.Fatalf("error = %v, want errManifest", err)
	}
	if got := err.Error(); !strings.Contains(got, "mirror") || !strings.Contains(got, "manifest") {
		t.Fatalf("error is not the manifest error: %q", got)
	}
}

func TestManifestRejectsInvalidRepoAndTarget(t *testing.T) {
	for _, c := range []struct {
		repo   string
		target string
	}{
		{"bad repo", testTarget},
		{"owner/name/extra", testTarget},
		{"owner-only", testTarget},
		{testRepo, "windows amd64"},
		{testRepo, "windows/amd64"},
		{testRepo, ""},
	} {
		s := NewSource(c.repo, c.target, nil)
		if _, err := s.Manifest(context.Background(), false); !errors.Is(err, errManifest) {
			t.Errorf("Manifest(repo=%q, target=%q) error = %v, want errManifest", c.repo, c.target, err)
		}
	}
}

func TestSourceRejectsNonHTTPSRedirect(t *testing.T) {
	plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, manifestJSON("0.5.0"))
	}))
	defer plain.Close()
	redirector := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, plain.URL+r.URL.Path, http.StatusFound)
	}))
	defer redirector.Close()
	s := &Source{
		Repo: testRepo, Target: testTarget, Client: testClient(t, redirector),
		Mirrors:       []string{redirector.URL},
		HeaderTimeout: 2 * time.Second,
	}
	_, err := s.Manifest(context.Background(), false)
	if !errors.Is(err, errManifest) {
		t.Fatalf("Manifest following non-HTTPS redirect: error = %v, want errManifest", err)
	}
}

func TestSourceFollowsHTTPSRedirect(t *testing.T) {
	dest := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, manifestJSON("0.5.0"))
	}))
	defer dest.Close()
	redirector := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, dest.URL+r.URL.Path, http.StatusFound)
	}))
	defer redirector.Close()
	s := &Source{
		Repo: testRepo, Target: testTarget, Client: testClient(t, redirector, dest),
		Mirrors:       []string{redirector.URL},
		HeaderTimeout: 2 * time.Second,
	}
	rc, err := s.Manifest(context.Background(), false)
	if err != nil {
		t.Fatalf("Manifest via HTTPS redirect: %v", err)
	}
	body, err := io.ReadAll(rc)
	_ = rc.Close()
	if err != nil {
		t.Fatalf("read manifest: %v", err)
	}
	if got := string(body); got != manifestJSON("0.5.0") {
		t.Fatalf("manifest = %q, want redirected manifest", got)
	}
}

// 极小样本 + Windows 粗粒度时钟可能得到 0 耗时；probeSpeed 不能因此丢弃镜像。
func TestProbeSpeedDoesNotDiscardMirrorOnZeroElapsed(t *testing.T) {
	archive := "\x1f\x8b" + strings.Repeat("a", 32)
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Range") == "" {
			http.Error(w, "range required", http.StatusBadRequest)
			return
		}
		w.WriteHeader(http.StatusPartialContent)
		_, _ = io.WriteString(w, archive)
	}))
	defer srv.Close()
	s := &Source{Repo: testRepo, Target: testTarget, Mirrors: []string{srv.URL}, Client: testClient(t, srv)}
	if got := s.probeSpeed(context.Background(), srv.URL+"/archive.tar.gz"); got <= 0 || math.IsInf(got, 0) || math.IsNaN(got) {
		t.Fatalf("probeSpeed returned %v, want positive finite throughput", got)
	}
}

func TestDefaultUpdateClientUsesNetproxyTransport(t *testing.T) {
	s := &Source{Repo: testRepo, Target: testTarget}
	c := s.httpClient()
	if c.Transport == nil {
		t.Fatal("default update client has no transport")
	}
	if c.Transport != netproxy.Transport() {
		t.Fatalf("default update client must use netproxy.Transport() for system proxy support")
	}
}

func TestSourceUsesModelProxyUpdaterUserAgent(t *testing.T) {
	const body = "\x1f\x8bmodel-proxy archive"
	var seen atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if ua := r.Header.Get("User-Agent"); ua != "model-proxy-updater" {
			t.Errorf("User-Agent = %q, want %q", ua, "model-proxy-updater")
		}
		if strings.HasSuffix(r.URL.Path, ".json") {
			_, _ = io.WriteString(w, fmt.Sprintf(`{"version":"0.5.0","url":%q,"size":%d}`, testAsset, len(body)))
			return
		}
		seen.Add(1)
		if r.Header.Get("Range") != "" {
			w.WriteHeader(http.StatusPartialContent)
		}
		_, _ = io.WriteString(w, body)
	}))
	defer srv.Close()
	s := &Source{
		Repo: testRepo, Target: testTarget, Client: testClient(t, srv),
		Mirrors:      []string{srv.URL},
		ProbeTimeout: 2 * time.Second, RankGrace: 200 * time.Millisecond,
	}
	rc, err := s.Manifest(context.Background(), false)
	if err != nil {
		t.Fatalf("Manifest: %v", err)
	}
	if _, err := io.Copy(io.Discard, rc); err != nil {
		t.Fatalf("read manifest: %v", err)
	}
	_ = rc.Close()
	rc, err = s.Open(context.Background(), testAsset)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	got, err := io.ReadAll(rc)
	_ = rc.Close()
	if err != nil {
		t.Fatalf("read asset: %v", err)
	}
	if string(got) != body {
		t.Fatalf("asset = %q, want %q", got, body)
	}
	// 清单请求 + 吞吐探测 + 完整下载各一次。
	if seen.Load() < 2 {
		t.Fatalf("asset requests = %d, want probe + full download", seen.Load())
	}
}

func TestOpenPicksFastestMirrorByThroughput(t *testing.T) {
	const sample = 64 << 10
	const body = "\x1f\x8bfast full archive body"
	var slowActual, fastActual, slowRange, fastRange atomic.Int32

	newMirror := func(name string, chunkBytes int, perChunk time.Duration, actualStatus int, actualBody string, actual, ranges *atomic.Int32) *httptest.Server {
		return httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			path := r.URL.Path
			if !strings.HasPrefix(path, "/https://github.com/"+testRepo+"/releases/download/") {
				t.Errorf("%s requested unexpected path %q", name, path)
			}
			if r.Header.Get("Range") != "" {
				ranges.Add(1)
				w.Header().Set("Content-Type", "application/octet-stream")
				w.WriteHeader(http.StatusPartialContent)
				flusher, _ := w.(http.Flusher)
				remaining := sample
				first := true
				for remaining > 0 {
					n := min(chunkBytes, remaining)
					chunk := make([]byte, n)
					if first {
						copy(chunk, []byte{0x1f, 0x8b})
						first = false
					}
					if _, err := w.Write(chunk); err != nil {
						return
					}
					remaining -= n
					if flusher != nil {
						flusher.Flush()
					}
					select {
					case <-r.Context().Done():
						return
					case <-time.After(perChunk):
					}
				}
				return
			}
			actual.Add(1)
			w.WriteHeader(actualStatus)
			_, _ = io.WriteString(w, actualBody)
		}))
	}
	slow := newMirror("slow", 4<<10, 25*time.Millisecond, http.StatusOK, "\x1f\x8bslow full archive body", &slowActual, &slowRange)
	defer slow.Close()
	// 最快的探测镜像在实际打开时失败，Open 必须按吞吐排名退到下一个镜像。
	fastBroken := newMirror("fast-broken", sample, 0, http.StatusInternalServerError, "broken", &fastActual, &fastRange)
	defer fastBroken.Close()
	good := newMirror("good", 8<<10, 20*time.Millisecond, http.StatusOK, body, &fastActual, &fastRange)
	defer good.Close()

	client := testClient(t, slow, fastBroken, good)
	s := &Source{
		Repo: testRepo, Target: testTarget, Client: client,
		Mirrors:      []string{slow.URL, fastBroken.URL, good.URL},
		SampleBytes:  sample,
		RankGrace:    600 * time.Millisecond,
		ProbeTimeout: 3 * time.Second,
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	rc, err := s.Open(ctx, testAsset)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	got, err := io.ReadAll(rc)
	_ = rc.Close()
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if string(got) != body {
		t.Fatalf("downloaded body = %q, want from the next-ranked working mirror", got)
	}
	if slowRange.Load() == 0 || fastRange.Load() < 2 {
		t.Fatalf("expected Range probes on slow and both fast mirrors; slow=%d fast=%d", slowRange.Load(), fastRange.Load())
	}
	if fastActual.Load() < 1 {
		t.Fatal("fast mirror was not tried for the full download")
	}
	// slow 没有被选为 full GET 目标（比 fastBroken 与 good 慢）。
	if slowActual.Load() != 0 {
		t.Fatalf("slow mirror got %d full downloads, want 0", slowActual.Load())
	}
}

func TestOpenRejectsNonGitHubURLs(t *testing.T) {
	s := &Source{Repo: testRepo, Target: testTarget}
	for _, raw := range []string{
		"http://github.com/a/b/releases/download/v1/x.tar.gz",
		"https://example.com/x.tar.gz",
		"https://github.com@evil.example/x.tar.gz",
		"https://user@github.com/a/b/releases/download/v1/x.tar.gz",
		"https://github.com/a/b/releases/download/v1/model-proxy.exe",
		"file:///tmp/x.tar.gz",
	} {
		if _, err := s.Open(context.Background(), raw); !errors.Is(err, errBadURL) {
			t.Errorf("Open(%q) error = %v, want errBadURL", raw, err)
		}
	}
}

func TestOpenSkips200HTMLMirrorAtProbe(t *testing.T) {
	const body = "\x1f\x8bgood archive body"
	var htmlHits atomic.Int32
	portal := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		htmlHits.Add(1)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = io.WriteString(w, "<html><body>mirror portal</body></html>")
	}))
	defer portal.Close()
	good := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Range") != "" {
			w.Header().Set("Content-Type", "application/octet-stream")
			w.WriteHeader(http.StatusPartialContent)
		}
		_, _ = io.WriteString(w, body)
	}))
	defer good.Close()
	s := &Source{
		Repo: testRepo, Target: testTarget, Client: testClient(t, portal, good),
		Mirrors:     []string{portal.URL, good.URL},
		SampleBytes: 64 << 10, ProbeTimeout: 3 * time.Second, RankGrace: 500 * time.Millisecond,
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	rc, err := s.Open(ctx, testAsset)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	got, err := io.ReadAll(rc)
	_ = rc.Close()
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if string(got) != body {
		t.Fatalf("body = %q, want the working mirror's archive", got)
	}
	if htmlHits.Load() == 0 {
		t.Fatal("the 200 HTML mirror was never probed")
	}
}

func TestOpenSkipsHTMLReturnedForFullDownload(t *testing.T) {
	const body = "\x1f\x8bgood archive body"
	var brokenActual atomic.Int32
	// 探测时两镜像都返回合法 gzip 魔数；最快镜像在实际 GET 时才返回 200 HTML。
	broken := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Range") != "" {
			w.WriteHeader(http.StatusPartialContent)
			_, _ = io.WriteString(w, body)
			return
		}
		brokenActual.Add(1)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = io.WriteString(w, "<html><body>mirror portal</body></html>")
	}))
	defer broken.Close()
	good := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Range") != "" {
			// 慢一点，让探测排名把 broken 放前面；仍在 RankGrace 内返回。
			time.Sleep(40 * time.Millisecond)
			w.WriteHeader(http.StatusPartialContent)
			_, _ = io.WriteString(w, body)
			return
		}
		_, _ = io.WriteString(w, body)
	}))
	defer good.Close()
	s := &Source{
		Repo: testRepo, Target: testTarget, Client: testClient(t, broken, good),
		Mirrors:     []string{broken.URL, good.URL},
		SampleBytes: 64 << 10, ProbeTimeout: 3 * time.Second, RankGrace: 500 * time.Millisecond,
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	rc, err := s.Open(ctx, testAsset)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	got, err := io.ReadAll(rc)
	_ = rc.Close()
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if string(got) != body {
		t.Fatalf("body = %q, want the next-ranked working mirror's archive", got)
	}
	if brokenActual.Load() != 1 {
		t.Fatalf("fast mirror full GET attempts = %d, want 1", brokenActual.Load())
	}
}

func TestOpenResumesAfterTruncatedResponse(t *testing.T) {
	payload := make([]byte, 256)
	payload[0], payload[1] = 0x1f, 0x8b
	for i := 2; i < len(payload); i++ {
		payload[i] = byte(i)
	}
	var brokenActual, resumed atomic.Int32
	broken := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Range") != "" {
			w.Header().Set("Content-Range", fmt.Sprintf("bytes 0-%d/%d", len(payload)-1, len(payload)))
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write(payload)
			return
		}
		brokenActual.Add(1)
		// 声明完整长度却只写 10 字节后断流：客户端会读到 unexpected EOF。
		w.Header().Set("Content-Length", strconv.Itoa(len(payload)))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(payload[:10])
	}))
	defer broken.Close()
	good := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rangeHeader := r.Header.Get("Range")
		if rangeHeader == "" {
			_, _ = w.Write(payload)
			return
		}
		time.Sleep(40 * time.Millisecond) // 让 broken 排第一
		if rangeHeader == "bytes=10-" {
			resumed.Add(1)
			w.Header().Set("Content-Range", fmt.Sprintf("bytes 10-%d/%d", len(payload)-1, len(payload)))
			w.Header().Set("Content-Length", strconv.Itoa(len(payload)-10))
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write(payload[10:])
			return
		}
		w.Header().Set("Content-Range", fmt.Sprintf("bytes 0-%d/%d", len(payload)-1, len(payload)))
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write(payload)
	}))
	defer good.Close()
	s := &Source{
		Repo: testRepo, Target: testTarget, Client: testClient(t, broken, good),
		Mirrors:     []string{broken.URL, good.URL},
		SampleBytes: 64 << 10, ProbeTimeout: 3 * time.Second, RankGrace: 500 * time.Millisecond,
	}
	// 与真实调用一样，Manifest 先把归档 / 增量的 size 记进 Source。
	s.rememberAssets([]byte(fmt.Sprintf(`{"version":"9.9.9","url":%q,"size":%d}`, testAsset, len(payload))))
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	rc, err := s.Open(ctx, testAsset)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	got, err := io.ReadAll(rc)
	_ = rc.Close()
	if err != nil {
		t.Fatalf("read after truncation: %v", err)
	}
	if string(got) != string(payload) {
		t.Fatalf("resumed body differs: got %d bytes, want %d", len(got), len(payload))
	}
	if brokenActual.Load() != 1 || resumed.Load() != 1 {
		t.Fatalf("full attempts=%d resume requests=%d, want 1 / 1", brokenActual.Load(), resumed.Load())
	}
}

func TestOpenResumesWhenNextMirrorIgnoresRange(t *testing.T) {
	payload := make([]byte, 128)
	payload[0], payload[1] = 0x1f, 0x8b
	for i := 2; i < len(payload); i++ {
		payload[i] = byte(255 - i)
	}
	broken := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Range") != "" {
			w.Header().Set("Content-Range", fmt.Sprintf("bytes 0-%d/%d", len(payload)-1, len(payload)))
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write(payload)
			return
		}
		w.Header().Set("Content-Length", strconv.Itoa(len(payload)))
		_, _ = w.Write(payload[:7])
	}))
	defer broken.Close()
	var fullHits atomic.Int32
	good := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fullHits.Add(1)
		if r.Header.Get("Range") != "" {
			time.Sleep(40 * time.Millisecond)
		}
		// 完全忽略 Range，始终 200 + 全量内容。
		_, _ = w.Write(payload)
	}))
	defer good.Close()
	s := &Source{
		Repo: testRepo, Target: testTarget, Client: testClient(t, broken, good),
		Mirrors:     []string{broken.URL, good.URL},
		SampleBytes: 64 << 10, ProbeTimeout: 3 * time.Second, RankGrace: 500 * time.Millisecond,
	}
	s.rememberAssets([]byte(fmt.Sprintf(`{"version":"9.9.9","url":%q,"size":%d}`, testAsset, len(payload))))
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	rc, err := s.Open(ctx, testAsset)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	got, err := io.ReadAll(rc)
	_ = rc.Close()
	if err != nil {
		t.Fatalf("read with Range-ignoring fallback: %v", err)
	}
	if string(got) != string(payload) {
		t.Fatalf("body differs: got %d bytes, want %d", len(got), len(payload))
	}
	if fullHits.Load() < 2 {
		t.Fatalf("full-response mirror hits = %d, want probe + resume attempts", fullHits.Load())
	}
}

func TestOpenResumesAfterIdleBodyStall(t *testing.T) {
	payload := make([]byte, 160)
	payload[0], payload[1] = 0x1f, 0x8b
	for i := 2; i < len(payload); i++ {
		payload[i] = byte(i * 3)
	}
	stop := make(chan struct{})
	stalledProbeDone := make(chan struct{})
	var stalledProbeOnce sync.Once
	var resumed atomic.Int32
	var stalledHits atomic.Int32
	stalled := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Range") != "" {
			w.Header().Set("Content-Range", fmt.Sprintf("bytes 0-%d/%d", len(payload)-1, len(payload)))
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write(payload)
			stalledProbeOnce.Do(func() { close(stalledProbeDone) })
			return
		}
		stalledHits.Add(1)
		w.Header().Set("Content-Length", strconv.Itoa(len(payload)))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(payload[:5])
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		// 响应头与 5 字节正文已发出后彻底停住；应被空闲读超时取消并换镜像。
		select {
		case <-r.Context().Done():
		case <-stop:
		}
	}))
	defer stalled.Close()
	defer close(stop) // LIFO：先 close(stop) 再 Close() 服务器，失败时也不挂住
	good := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rangeHeader := r.Header.Get("Range")
		if rangeHeader == "bytes=5-" {
			resumed.Add(1)
			w.Header().Set("Content-Range", fmt.Sprintf("bytes 5-%d/%d", len(payload)-1, len(payload)))
			w.Header().Set("Content-Length", strconv.Itoa(len(payload)-5))
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write(payload[5:])
			return
		}
		if rangeHeader != "" {
			// 等待 stalled 探测确实完成后再作答，把 40ms 延迟作为固定次位差，
			// 避免全量并发下 TLS/调度抖动让正常镜像意外排到前面。
			select {
			case <-stalledProbeDone:
			case <-r.Context().Done():
				return
			}
			time.Sleep(40 * time.Millisecond)
			w.Header().Set("Content-Range", fmt.Sprintf("bytes 0-%d/%d", len(payload)-1, len(payload)))
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write(payload)
			return
		}
		_, _ = w.Write(payload)
	}))
	defer good.Close()
	s := &Source{
		Repo: testRepo, Target: testTarget, Client: testClient(t, stalled, good),
		Mirrors:     []string{stalled.URL, good.URL},
		SampleBytes: 64 << 10, ProbeTimeout: 3 * time.Second,
		RankGrace: 500 * time.Millisecond, IdleTimeout: 300 * time.Millisecond,
	}
	s.rememberAssets([]byte(fmt.Sprintf(`{"version":"9.9.9","url":%q,"size":%d}`, testAsset, len(payload))))
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	rc, err := s.Open(ctx, testAsset)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	started := time.Now()
	got, err := io.ReadAll(rc)
	_ = rc.Close()
	if err != nil {
		t.Fatalf("read after idle stall: %v", err)
	}
	if string(got) != string(payload) {
		t.Fatalf("body differs after stall resume: got %d bytes, want %d", len(got), len(payload))
	}
	if resumed.Load() != 1 || stalledHits.Load() != 1 {
		t.Fatalf("resume requests=%d stalled full GETs=%d, want 1 / 1", resumed.Load(), stalledHits.Load())
	}
	if time.Since(started) > 3*time.Second {
		t.Fatalf("stalled mirror was not abandoned promptly: %v", time.Since(started))
	}
}

func TestOpenReturnsLocalErrorWhenNoMirrorWorks(t *testing.T) {
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	}))
	defer bad.Close()
	s := &Source{
		Repo: testRepo, Target: testTarget, Client: bad.Client(),
		Mirrors:      []string{bad.URL},
		ProbeTimeout: 500 * time.Millisecond,
	}
	_, err := s.Open(context.Background(), testAsset)
	if err == nil {
		t.Fatal("Open succeeded with a 404-only mirror")
	}
	if !errors.Is(err, errDownload) {
		t.Fatalf("error = %v, want errDownload", err)
	}
	if got := err.Error(); !strings.Contains(got, "mirror") || !strings.Contains(got, "download") {
		t.Fatalf("error is not the download error: %q", got)
	}
}

func TestOpenHonorsCancelledContext(t *testing.T) {
	started := make(chan struct{})
	stalled := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(started)
		<-r.Context().Done()
	}))
	defer stalled.Close()
	s := &Source{
		Repo: testRepo, Target: testTarget,
		Mirrors:      []string{stalled.URL},
		ProbeTimeout: time.Minute,
	}
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		<-started
		cancel()
	}()
	if _, err := s.Open(ctx, testAsset); !errors.Is(err, context.Canceled) {
		t.Fatalf("Open with cancelled context error = %v, want context.Canceled", err)
	}
}

func TestOpenAcceptsDeltaAsset(t *testing.T) {
	payload := append([]byte(deltaMagic), []byte("delta payload")...)
	raw := "https://github.com/lishuangquan1987/model-proxy/releases/download/v0.2.0/model-proxy-0.2.0-windows-amd64.delta"
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Range") != "" {
			w.WriteHeader(http.StatusPartialContent)
		}
		_, _ = w.Write(payload)
	}))
	defer srv.Close()
	s := &Source{
		Repo: testRepo, Target: testTarget, Client: testClient(t, srv),
		Mirrors:      []string{srv.URL},
		SampleBytes:  64 << 10,
		ProbeTimeout: 2 * time.Second,
		RankGrace:    200 * time.Millisecond,
	}
	s.rememberAssets([]byte(fmt.Sprintf(`{"version":"0.2.0","url":%q,"size":%d}`, raw, len(payload))))
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	rc, err := s.Open(ctx, raw)
	if err != nil {
		t.Fatalf("Open delta: %v", err)
	}
	got, err := io.ReadAll(rc)
	_ = rc.Close()
	if err != nil {
		t.Fatalf("read delta: %v", err)
	}
	if string(got) != string(payload) {
		t.Fatalf("delta body = %q, want %q", got, payload)
	}
}

func TestParseContentRange(t *testing.T) {
	for _, c := range []struct {
		in        string
		start     int64
		total     int64
		wantValid bool
	}{
		{"bytes 10-99/100", 10, 100, true},
		{"bytes 0-9/*", 0, 0, true},
		{"items 0-9/10", 0, 0, false},
		{"bytes 10-9", 0, 0, false},
		{"bytes -1-9/10", 0, 0, false},
		{"bytes 0-9/x", 0, 0, false},
	} {
		start, total, ok := parseContentRange(c.in)
		if ok != c.wantValid || (ok && (start != c.start || total != c.total)) {
			t.Errorf("parseContentRange(%q) = %d, %d, %v; want %d, %d, %v", c.in, start, total, ok, c.start, c.total, c.wantValid)
		}
	}
}

func TestAssetKindRequiresArchiveOrDeltaSuffix(t *testing.T) {
	if got := assetKind("https://github.com/a/b/releases/download/v1/model-proxy-1.0.0-linux-amd64.tar.gz"); got != "gzip" {
		t.Fatalf("tar.gz kind = %q", got)
	}
	if got := assetKind("https://github.com/a/b/releases/download/v1/model-proxy-0.9.0-to-1.0.0-linux-amd64.delta"); got != "delta" {
		t.Fatalf("delta kind = %q", got)
	}
	if got := assetKind("https://github.com/a/b/releases/download/v1/SHA256SUMS"); got != "" {
		t.Fatalf("unexpected kind for SHA256SUMS: %q", got)
	}
	if assetMagicMatches("delta", []byte("mygo delta 1\nrest")) != true ||
		assetMagicMatches("delta", []byte("html")) != false ||
		assetMagicMatches("gzip", []byte{0x1f, 0x8b}) != true {
		t.Fatal("asset magic matching is wrong")
	}
}

func TestManifestHonorsCancelledContext(t *testing.T) {
	started := make(chan struct{})
	stalled := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(started)
		<-r.Context().Done()
	}))
	defer stalled.Close()
	s := &Source{
		Repo: testRepo, Target: testTarget,
		Mirrors:       []string{stalled.URL},
		HeaderTimeout: time.Minute,
	}
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		<-started
		cancel()
	}()
	if _, err := s.Manifest(ctx, false); !errors.Is(err, context.Canceled) {
		t.Fatalf("Manifest with cancelled context error = %v, want context.Canceled", err)
	}
}
