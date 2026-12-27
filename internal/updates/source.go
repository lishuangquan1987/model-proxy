// Package updates 实现 model-proxy 的自定义 MyGo 更新源（mygo.UpdateSource）。
//
// 安装包的更新清单与归档仍由 `mygo build` 生成并用 Ed25519 私钥签名；本包只
// 决定“从哪里下载”。清单/归档地址来自 GitHub，逐个套上与 GitHub 加速相同的
// 镜像前缀（本包 Mirrors()），由竞速选出更快的镜像：
//   - 更新清单很小，并发请求全部镜像；首个合法响应后最多再等 RankGrace（默认
//     2 秒）收集其它响应，取其中版本号最高的清单。镜像可能缓存旧清单，不能
//     直接采用最先到达的响应；
//   - 归档 / 增量更新较大，先对全部镜像各取一段样本测吞吐，优先使用最快的
//     镜像；打开失败时按吞吐排名依次尝试其余镜像。
//
// 镜像可能返回门户 HTML、404、缓存旧清单，因此清单响应必须通过 JSON 与字段
// 校验，下载地址必须是 https://github.com/ 上的 MyGo 发布地址。归档内容是否
// 可信由 MyGo 用编译进应用的公钥验证签名，本包不自行信任任何镜像。
package updates

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/egoist/mygo/netproxy"
)

const (
	defaultHeaderTimeout = 20 * time.Second
	defaultSampleBytes   = 256 << 10
	defaultProbeTimeout  = 8 * time.Second
	defaultRankGrace     = 2 * time.Second
	defaultIdleTimeout   = 30 * time.Second
	maxManifestBytes     = 1 << 20
	// deltaMagic 是 MyGo 增量更新文件的开头（见 mygo internal/update/delta.go）；
	// 更新归档则是 gzip。用它们嗅探镜像门户返回的 HTML / 错误页。
	deltaMagic = "mygo delta 1\n"
)

// 本地错误语义（不随语言环境变化）：updater 窗口直接展示 err.Error() 作为
// 错误明细，本包测试用 errors.Is 断言输入错误 / 清单失败 / 下载失败的分类。
var (
	errManifest = errors.New("updates: all mirrors failed to return a valid manifest")
	errDownload = errors.New("updates: all mirrors failed to download the update")
	errBadURL   = errors.New("updates: unsupported update file URL")
)

// Source 是一个面向 GitHub Releases 的 MyGo UpdateSource：清单与更新文件都经
// 本包 Mirrors() 的镜像列表下载并自动挑选更快的镜像。
type Source struct {
	// Repo 是 GitHub 仓库（owner/name），需与 mygo.json 的 updates.github 一致。
	Repo string
	// Target 是 MyGo 的更新目标，如 windows-amd64、linux-arm64、
	// darwin-universal；cmd/model-proxy 用 TargetForRuntime() 生成默认值。
	Target string
	// Client 可注入测试用 HTTP 客户端；零值使用 http.DefaultClient 的副本，
	// 不设总超时（归档下载可能持续很久）。未自备 CheckRedirect 时，重定向只
	// 允许 HTTPS；调用方提供的 CheckRedirect 会被原样使用。
	Client *http.Client
	// Mirrors 是镜像前缀；nil 时使用本包 Mirrors()（与 GitHub 加速共用同一份
	// 清单）。测试可注入本地镜像。
	Mirrors []string
	// HeaderTimeout 是一次清单请求或下载响应头的等待上限；默认 20 秒。
	HeaderTimeout time.Duration
	// SampleBytes 是每个镜像吞吐探测最多读取的字节数；默认 256 KiB。
	SampleBytes int64
	// ProbeTimeout 是单个镜像吞吐探测（连接 + 读取样本）的上限；默认 8 秒。
	ProbeTimeout time.Duration
	// RankGrace 是首个合法清单响应 / 首个镜像探测成功后，继续等待其它镜像上缴
	// 结果的时间；默认 2 秒。超时未返回的慢镜像不参与本次排名。
	RankGrace time.Duration
	// IdleTimeout 是下载响应体两次收到数据之间允许的最长间隔；默认 30 秒。
	// 超过后取消当前镜像请求，由 mirrorReader 换下一个镜像续传。持续传输的慢
	// 速下载不受影响（每读到一段数据就重新计时）。
	IdleTimeout time.Duration

	// sizes 是最近一次清单里各更新文件（归档 / 增量）的预期总字节数，用于识别
	// 200 门户 HTML 与下载中途断流；由 Manifest 解析写入。
	mu    sync.Mutex
	sizes map[string]int64
}

// NewSource 返回一个使用共享 GitHub 镜像清单的更新源。
func NewSource(repo, target string, client *http.Client) *Source {
	return &Source{Repo: repo, Target: target, Client: client}
}

func (s *Source) headerTimeout() time.Duration {
	if s.HeaderTimeout > 0 {
		return s.HeaderTimeout
	}
	return defaultHeaderTimeout
}

func (s *Source) sampleBytes() int64 {
	if s.SampleBytes > 0 {
		return s.SampleBytes
	}
	return defaultSampleBytes
}

func (s *Source) probeTimeout() time.Duration {
	if s.ProbeTimeout > 0 {
		return s.ProbeTimeout
	}
	return defaultProbeTimeout
}

func (s *Source) rankGrace() time.Duration {
	if s.RankGrace > 0 {
		return s.RankGrace
	}
	return defaultRankGrace
}

func (s *Source) idleTimeout() time.Duration {
	if s.IdleTimeout > 0 {
		return s.IdleTimeout
	}
	return defaultIdleTimeout
}

// mirrorBases 返回规范的镜像前缀列表（去空白、去重、补尾斜杠）。显式传入空
// 切片表示不使用任何镜像，便于测试；nil 才回退到共享清单。
func (s *Source) mirrorBases() []string {
	bases := s.Mirrors
	if bases == nil {
		bases = Mirrors()
	}
	out := make([]string, 0, len(bases))
	seen := make(map[string]bool, len(bases))
	for _, base := range bases {
		base = strings.TrimRight(strings.TrimSpace(base), "/")
		if base == "" || seen[base] {
			continue
		}
		seen[base] = true
		out = append(out, base+"/")
	}
	return out
}

// wrapURL 把 GitHub 原始地址套到镜像前缀后面。镜像与 GitHub 加速共用同一份
// 清单（形如 https://<host>/https://github.com/...）。
func wrapURL(base, raw string) string {
	return base + raw
}

func validRepo(repo string) bool {
	owner, name, ok := strings.Cut(repo, "/")
	if !ok || owner == "" || name == "" || strings.Contains(name, "/") {
		return false
	}
	for _, r := range repo {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '/' || r == '-' || r == '_' || r == '.') {
			return false
		}
	}
	return true
}

func validTarget(target string) bool {
	if target == "" {
		return false
	}
	for _, r := range target {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-') {
			return false
		}
	}
	return true
}

// manifestURL 是 MyGo 默认（updates.github、tagPrefix=v）的“最新发布版清单”
// 地址；它与 `mygo build` 写进 packageUpdateFeed 的地址一致。
func (s *Source) manifestURL() (string, error) {
	if !validRepo(s.Repo) {
		return "", fmt.Errorf("%w: invalid GitHub repository", errManifest)
	}
	if !validTarget(s.Target) {
		return "", fmt.Errorf("%w: invalid update target", errManifest)
	}
	return "https://github.com/" + s.Repo + "/releases/latest/download/update-" + s.Target + ".json", nil
}

// httpClient 返回本次请求使用的客户端副本。默认不设总超时（由请求上下文与
// 响应头计时器控制），并拒绝非 HTTPS 重定向，避免镜像把请求降级成明文。
// 未传入 Client 时使用 MyGo 的 netproxy（Windows 读系统代理 / PAC，并支持环境变量），
// 与 MyGo updater 自身的网络行为一致；文档承诺支持系统代理。
func (s *Source) httpClient() *http.Client {
	base := s.Client
	if base == nil {
		base = &http.Client{Transport: netproxy.Transport()}
	}
	c := *base
	if c.CheckRedirect == nil {
		c.CheckRedirect = func(req *http.Request, via []*http.Request) error {
			if len(via) >= 10 {
				return errors.New("updates: too many redirects")
			}
			if req.URL.Scheme != "https" {
				return errors.New("updates: refusing non-HTTPS redirect")
			}
			return nil
		}
	}
	return &c
}

// Manifest 实现 mygo.UpdateSource：并发请求全部镜像上的最新清单，在返回 200、
// ≤1 MiB 且包含非空 version 与 url 的合法 JSON 中取版本号最高者。首个合法响应
// 之后最多再等 RankGrace（默认 2 秒）；全部镜像都已作答则立即决定。镜像可能
// 缓存旧清单，响应最快的不一定是最新版本，所以不能直接采用第一个合法响应。
// prereleases 当前不启用：本更新源只追 GitHub 的正式最新版本。
func (s *Source) Manifest(ctx context.Context, _ bool) (io.ReadCloser, error) {
	raw, err := s.manifestURL()
	if err != nil {
		// 保留具体配置错误（非法 repo/target）的诊断，同时仍可用 errors.Is 归类。
		return nil, err
	}
	bases := s.mirrorBases()
	if len(bases) == 0 {
		return nil, errManifest
	}
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	type result struct {
		body    []byte
		version string
		err     error
	}
	ch := make(chan result, len(bases))
	for _, base := range bases {
		go func(u string) {
			body, version, err := s.fetchManifest(runCtx, u)
			ch <- result{body: body, version: version, err: err}
		}(wrapURL(base, raw))
	}
	var (
		best        []byte
		bestVersion string
		remaining   = len(bases)
		grace       <-chan time.Time
		timer       *time.Timer
	)
	defer func() {
		if timer != nil {
			timer.Stop()
		}
	}()
	take := func(body []byte, version string) {
		if best == nil || compareVersions(version, bestVersion) > 0 {
			best, bestVersion = body, version
		}
	}
	for remaining > 0 {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-grace:
			// 到点后先把已到达但还没取出的响应也纳入比较，再取消其余慢镜像。
		drain:
			for {
				select {
				case r := <-ch:
					remaining--
					if r.err == nil {
						take(r.body, r.version)
					}
				default:
					break drain
				}
			}
			remaining = 0
		case r := <-ch:
			remaining--
			if r.err != nil {
				continue
			}
			take(r.body, r.version)
			if grace == nil {
				timer = time.NewTimer(s.rankGrace())
				grace = timer.C
			}
		}
	}
	// 其余镜像请求尽快停止；响应已读入内存，不依赖上下文存活。
	cancel()
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if best == nil {
		return nil, errManifest
	}
	s.rememberAssets(best)
	return io.NopCloser(bytes.NewReader(best)), nil
}

func (s *Source) fetchManifest(ctx context.Context, u string) ([]byte, string, error) {
	reqCtx, cancel := context.WithTimeout(ctx, s.headerTimeout())
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, u, nil)
	if err != nil {
		return nil, "", err
	}
	req.Header.Set("Accept-Encoding", "identity")
	req.Header.Set("User-Agent", "model-proxy-updater")
	resp, err := s.httpClient().Do(req)
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, "", fmt.Errorf("updates: manifest HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxManifestBytes+1))
	if err != nil {
		return nil, "", err
	}
	if len(data) > maxManifestBytes {
		return nil, "", errors.New("updates: manifest too large")
	}
	var header struct {
		Version string `json:"version"`
		URL     string `json:"url"`
	}
	if err := json.Unmarshal(data, &header); err != nil {
		return nil, "", err // 镜像门户 HTML / 截断响应等
	}
	if header.Version == "" || header.URL == "" {
		return nil, "", errors.New("updates: invalid manifest")
	}
	return data, header.Version, nil
}

// rememberAssets 记下清单里归档与增量更新的总字节数。MyGo 下载时会把
// io.LimitReader 设为 size+1，但读失败后不会再次调用 Open；更新源用这个 size
// 判断 EOF 是正常结束还是镜像提前断流，以便自动换下一个镜像续传。
func (s *Source) rememberAssets(data []byte) {
	var m struct {
		URL    string `json:"url"`
		Size   int64  `json:"size"`
		Deltas []struct {
			URL  string `json:"url"`
			Size int64  `json:"size"`
		} `json:"deltas"`
	}
	if err := json.Unmarshal(data, &m); err != nil {
		return
	}
	record := map[string]int64{}
	if m.URL != "" && m.Size > 0 {
		record[m.URL] = m.Size
	}
	for _, d := range m.Deltas {
		if d.URL != "" && d.Size > 0 {
			record[d.URL] = d.Size
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.sizes == nil {
		s.sizes = make(map[string]int64, len(record))
	}
	for u, size := range record {
		s.sizes[u] = size
	}
}

func (s *Source) expectedSize(raw string) int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sizes[raw]
}

// assetKind 只看 MyGo 会写进清单的两种更新文件：归档 .tar.gz 与增量 .delta。
func assetKind(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	p := strings.ToLower(u.Path)
	switch {
	case strings.HasSuffix(p, ".tar.gz"):
		return "gzip"
	case strings.HasSuffix(p, ".delta"):
		return "delta"
	}
	return ""
}

func assetMagicLen(kind string) int {
	switch kind {
	case "gzip":
		return 2
	case "delta":
		return len(deltaMagic)
	}
	return 0
}

func assetMagicMatches(kind string, p []byte) bool {
	switch kind {
	case "gzip":
		return len(p) >= 2 && p[0] == 0x1f && p[1] == 0x8b
	case "delta":
		return len(p) >= len(deltaMagic) && string(p[:len(deltaMagic)]) == deltaMagic
	}
	return false
}

// validAssetURL 限制更新文件只能是 HTTPS 的 github.com 地址（mygo build 写进
// 清单的归档 / 增量更新 URL 都长这样）。不接受清单里出现任意外部站点，避免
// 被篡改的清单（清单本身不签名）把下载引到内网或其他协议。
func validAssetURL(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && u.Scheme == "https" && strings.EqualFold(u.Hostname(), "github.com") &&
		u.User == nil && assetKind(raw) != ""
}

// Open 实现 mygo.UpdateSource.Open：对归档 / 增量更新的 GitHub 地址，先向
// 全部镜像并发取一段样本测吞吐，按速度从高到低依次尝试打开。成功后返回响应
// 体，由 MyGo 在下载完成后验证大小与 Ed25519 签名。
//
// 镜像可能在状态 200 下返回门户 HTML，也可能下载到一半断流；这两种情况不能
// 指望 MyGo 重试（它拿到 reader 后只读一次）。因此打开时先校验归档魔数 /
// 增量魔数与 Content-Length，读取中途遇错或提前 EOF 由 mirrorReader 从已读
// 位置继续向排名靠后的镜像续传。全部镜像都失败才把错误交给 MyGo。
func (s *Source) Open(ctx context.Context, raw string) (io.ReadCloser, error) {
	if !validAssetURL(raw) {
		return nil, errBadURL
	}
	ranked := s.rankMirrors(ctx, raw)
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if len(ranked) == 0 {
		return nil, errDownload
	}
	r := &mirrorReader{
		ctx:   ctx,
		s:     s,
		raw:   raw,
		kind:  assetKind(raw),
		bases: ranked,
		total: s.expectedSize(raw),
	}
	if err := r.ensureOpen(); err != nil {
		return nil, err
	}
	return r, nil
}

// rankMirrors 并发测出每个镜像的下载吞吐（字节 / 秒），返回从快到慢的前缀。
// 每个镜像最多读 SampleBytes、最多用 ProbeTimeout；读到的字节数除以耗时即为
// 简单吞吐。首个镜像成功后最多再等 RankGrace 收集其余结果，避免一个死镜像
// 拖住整个更新。没有读到任何字节的镜像不参与排名。
func (s *Source) rankMirrors(ctx context.Context, raw string) []string {
	bases := s.mirrorBases()
	if len(bases) == 0 {
		return nil
	}
	type speed struct {
		base string
		bps  float64
	}
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	ch := make(chan speed, len(bases))
	for _, base := range bases {
		go func(base string) {
			ch <- speed{base: base, bps: s.probeSpeed(runCtx, wrapURL(base, raw))}
		}(base)
	}
	ranked := make([]speed, 0, len(bases))
	remaining := len(bases)
	var grace <-chan time.Time
	var timer *time.Timer
	defer func() {
		if timer != nil {
			timer.Stop()
		}
	}()
	for remaining > 0 {
		select {
		case <-ctx.Done():
			return nil
		case sp := <-ch:
			remaining--
			if sp.bps <= 0 {
				continue
			}
			ranked = append(ranked, sp)
			if grace == nil {
				timer = time.NewTimer(s.rankGrace())
				grace = timer.C
			}
		case <-grace:
			// 已有可用镜像；不再等待迟迟不返回的慢 / 死镜像，取消它们。
			remaining = 0
		}
	}
	// 取消仍在探测的镜像；它们的结果（bps 多为 0）最多填满带缓存的 channel，
	// 不会阻塞 goroutine。先把已到达但还没读出的正吞吐结果收下再排序。
	cancel()
	for {
		select {
		case sp := <-ch:
			if sp.bps > 0 {
				ranked = append(ranked, sp)
			}
		default:
			goto sortResults
		}
	}
sortResults:
	sort.SliceStable(ranked, func(i, j int) bool { return ranked[i].bps > ranked[j].bps })
	out := make([]string, len(ranked))
	for i, sp := range ranked {
		out[i] = sp.base
	}
	return out
}

// probeSpeed 对镜像上的更新文件发一次带 Range 的 GET，最多读取 SampleBytes，
// 记录从发起请求到结束的耗时，返回实测吞吐。服务端可以忽略 Range 返回 200，
// 此时客户端只读 sampleBytes 就关闭连接。样本开头必须是归档的 gzip 魔数或
// 增量更新的 deltaMagic，否则（例如状态 200 的门户 HTML）返回 0，不参与排名。
// ProbeTimeout 届时的超时取消也会计入已读字节——读得慢的镜像得到较低吞吐，
// 但不会拖住选择过程。
func (s *Source) probeSpeed(ctx context.Context, u string) float64 {
	limit := s.sampleBytes()
	kind := assetKind(u)
	need := assetMagicLen(kind)
	if need == 0 || int64(need) > limit {
		return 0
	}
	probeCtx, cancel := context.WithTimeout(ctx, s.probeTimeout())
	defer cancel()
	req, err := http.NewRequestWithContext(probeCtx, http.MethodGet, u, nil)
	if err != nil {
		return 0
	}
	req.Header.Set("Range", fmt.Sprintf("bytes=0-%d", limit-1))
	req.Header.Set("Accept-Encoding", "identity")
	req.Header.Set("User-Agent", "model-proxy-updater")
	started := time.Now()
	resp, err := s.httpClient().Do(req)
	if err != nil {
		return 0
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusPartialContent {
		return 0
	}
	prefix := make([]byte, need)
	if _, err := io.ReadFull(resp.Body, prefix); err != nil || !assetMagicMatches(kind, prefix) {
		return 0
	}
	rest, _ := io.Copy(io.Discard, io.LimitReader(resp.Body, limit-int64(need)))
	n := int64(need) + rest
	// Windows 上 time.Now 粒度较粗，小样本 probe 可能得到 0 耗时；此时不能丢弃镜像，
	// 按最小正耗时估算（高吞吐），避免候选镜像被误排除。
	elapsed := time.Since(started).Seconds()
	if elapsed <= 0 {
		elapsed = 1e-9
	}
	if n <= 0 {
		return 0
	}
	return float64(n) / elapsed
}

// updatingStream 是打开的更新响应体：Close 时先关 Body 再取消请求上下文。
type updatingStream struct {
	io.ReadCloser
	cancel context.CancelFunc
	once   sync.Once
}

func (st *updatingStream) Close() error {
	var err error
	st.once.Do(func() {
		err = st.ReadCloser.Close()
		if st.cancel != nil {
			st.cancel()
		}
	})
	return err
}

// stalledBody 给下载响应体加「空闲超时」：只要还持续收到字节就允许慢速下载，
// 若整整 idleTimeout 没有任何数据，就取消请求让阻塞中的 Read 返回错误。
// mirrorReader 随后按已交付偏移换下一个镜像续传。实现思路参考 MyGo updater
// 的 stalledBody：不用整个请求的总超时，定时检查最后一次收到数据的时间。
type stalledBody struct {
	body    io.ReadCloser
	cancel  context.CancelFunc
	d       time.Duration
	last    atomic.Int64
	stalled atomic.Bool
	done    atomic.Bool
	timer   *time.Timer
}

func newStalledBody(body io.ReadCloser, cancel context.CancelFunc, d time.Duration) *stalledBody {
	b := &stalledBody{body: body, cancel: cancel, d: d}
	b.last.Store(time.Now().UnixNano())
	// 先发布 timer，再启动它，避免回调里访问尚未赋值的 timer。
	b.timer = time.AfterFunc(1<<63-1, b.check)
	b.timer.Stop()
	b.timer.Reset(d / 4)
	return b
}

func (b *stalledBody) check() {
	if b.done.Load() {
		return
	}
	if time.Since(time.Unix(0, b.last.Load())) >= b.d {
		b.stalled.Store(true)
		b.cancel()
		return
	}
	b.timer.Reset(b.d / 4)
}

func (b *stalledBody) Read(p []byte) (int, error) {
	n, err := b.body.Read(p)
	if n > 0 {
		b.last.Store(time.Now().UnixNano())
	}
	if err != nil && b.stalled.Load() {
		return n, errors.New("updates: download stalled")
	}
	return n, err
}

func (b *stalledBody) Close() error {
	b.done.Store(true)
	b.timer.Stop()
	b.cancel()
	return b.body.Close()
}

// mirrorResponse 是一次 GET 的响应头信息（响应体尚未读取）。
type mirrorResponse struct {
	stream        *updatingStream
	status        int
	contentLength int64
	contentRange  string
}

// requestStream 向一个镜像发起 GET；rangeStart > 0 时带 Range 续传。响应头
// 最多等 headerTimeout；响应体读取不受该等待上限约束，只受外层 ctx 控制。
func (s *Source) requestStream(ctx context.Context, u string, rangeStart int64) (*mirrorResponse, error) {
	reqCtx, cancel := context.WithCancel(ctx)
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, u, nil)
	if err != nil {
		cancel()
		return nil, err
	}
	if rangeStart > 0 {
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-", rangeStart))
	}
	req.Header.Set("Accept-Encoding", "identity")
	req.Header.Set("User-Agent", "model-proxy-updater")
	type head struct {
		resp *http.Response
		err  error
	}
	ch := make(chan head, 1)
	go func() {
		resp, err := s.httpClient().Do(req)
		ch <- head{resp: resp, err: err}
	}()
	timer := time.NewTimer(s.headerTimeout())
	defer timer.Stop()
	select {
	case <-ctx.Done():
		cancel()
		h := <-ch
		closeResponse(h.resp)
		return nil, ctx.Err()
	case <-timer.C:
		cancel()
		h := <-ch
		closeResponse(h.resp)
		return nil, errDownload
	case h := <-ch:
		if h.err != nil {
			cancel()
			return nil, h.err
		}
		if h.resp.StatusCode != http.StatusOK && h.resp.StatusCode != http.StatusPartialContent {
			closeResponse(h.resp)
			cancel()
			return nil, fmt.Errorf("updates: download HTTP %d", h.resp.StatusCode)
		}
		return &mirrorResponse{
			stream: &updatingStream{
				ReadCloser: newStalledBody(h.resp.Body, cancel, s.idleTimeout()),
				cancel:     cancel,
			},
			status:        h.resp.StatusCode,
			contentLength: h.resp.ContentLength,
			contentRange:  h.resp.Header.Get("Content-Range"),
		}, nil
	}
}

func closeResponse(resp *http.Response) {
	if resp != nil && resp.Body != nil {
		_ = resp.Body.Close()
	}
}

// parseContentRange 解析 "bytes <start>-<end>/<total>"（total 可为 *，返回 0
// 表示未知）；只关心起点与总长度，用于校验 206 续传响应对应的是同一文件。
func parseContentRange(v string) (start, total int64, ok bool) {
	rest, found := strings.CutPrefix(strings.ToLower(strings.TrimSpace(v)), "bytes ")
	if !found {
		return 0, 0, false
	}
	rangePart, totalPart, found := strings.Cut(rest, "/")
	if !found {
		return 0, 0, false
	}
	first, _, found := strings.Cut(strings.TrimSpace(rangePart), "-")
	if !found {
		return 0, 0, false
	}
	start, err := strconv.ParseInt(strings.TrimSpace(first), 10, 64)
	if err != nil || start < 0 {
		return 0, 0, false
	}
	if strings.TrimSpace(totalPart) == "*" {
		return start, 0, true
	}
	total, err = strconv.ParseInt(strings.TrimSpace(totalPart), 10, 64)
	if err != nil || total < 0 {
		return 0, 0, false
	}
	return start, total, true
}

// mirrorReader 是交给 MyGo 的更新文件流。主镜像中途断流 / 读错误时，它会用
// Range 从已交付的字节偏移继续向下一个排名的镜像请求；对忽略 Range 返回
// 200 全量内容的镜像，丢弃已收到的前缀后继续读。这样镜像返回门户 HTML 或
// 中途断线都能自动换镜像，而 MyGo 看到的仍是一个连续、总长度正确的 reader
// （字节签名校验在 MyGo 里完成）。
type mirrorReader struct {
	ctx    context.Context
	s      *Source
	raw    string
	kind   string
	bases  []string
	next   int
	total  int64
	offset int64
	reader io.Reader
	closer io.Closer
	done   bool
	closed bool
}

func (r *mirrorReader) Close() error {
	if r.closed {
		return nil
	}
	r.closed = true
	r.closeCurrent()
	return nil
}

func (r *mirrorReader) closeCurrent() {
	if r.closer != nil {
		_ = r.closer.Close()
		r.closer = nil
	}
	r.reader = nil
}

func (r *mirrorReader) ensureOpen() error {
	for r.reader == nil {
		if r.next >= len(r.bases) {
			// 最后一个镜像也失败时优先报告取消，而不是让调用方误以为只是下载失败。
			if r.ctx.Err() != nil {
				return r.ctx.Err()
			}
			return errDownload
		}
		base := r.bases[r.next]
		r.next++
		if err := r.openCandidate(base); err != nil {
			if r.ctx.Err() != nil {
				return r.ctx.Err()
			}
			continue
		}
		return nil
	}
	return nil
}

func (r *mirrorReader) openCandidate(base string) error {
	resp, err := r.s.requestStream(r.ctx, wrapURL(base, r.raw), r.offset)
	if err != nil {
		return err
	}
	ok := false
	defer func() {
		if !ok {
			_ = resp.stream.Close()
		}
	}()
	if r.offset == 0 {
		if resp.status != http.StatusOK {
			return fmt.Errorf("updates: initial download HTTP %d", resp.status)
		}
		if r.total > 0 && resp.contentLength >= 0 && resp.contentLength != r.total {
			return errors.New("updates: archive size does not match the manifest")
		}
		need := assetMagicLen(r.kind)
		if need == 0 {
			return errors.New("updates: unsupported asset kind")
		}
		prefix := make([]byte, need)
		if _, err := io.ReadFull(resp.stream, prefix); err != nil {
			return err
		}
		if !assetMagicMatches(r.kind, prefix) {
			return errors.New("updates: response is not an update archive")
		}
		if r.total <= 0 && resp.contentLength > 0 {
			r.total = resp.contentLength
		}
		r.reader = io.MultiReader(bytes.NewReader(prefix), resp.stream)
		r.closer = resp.stream
		ok = true
		return nil
	}
	switch resp.status {
	case http.StatusPartialContent:
		start, total, valid := parseContentRange(resp.contentRange)
		if !valid || start != r.offset {
			return errors.New("updates: range response starts at the wrong offset")
		}
		if r.total > 0 && total > 0 && total != r.total {
			return errors.New("updates: resumed archive size does not match the manifest")
		}
		if r.total <= 0 && total > 0 {
			r.total = total
		}
		if r.total > 0 && resp.contentLength >= 0 && r.offset+resp.contentLength != r.total {
			return errors.New("updates: range length does not match the manifest")
		}
		r.reader = resp.stream
		r.closer = resp.stream
	case http.StatusOK:
		if r.total > 0 && resp.contentLength >= 0 && resp.contentLength != r.total {
			return errors.New("updates: archive size does not match the manifest")
		}
		if r.total <= 0 && resp.contentLength > 0 {
			r.total = resp.contentLength
		}
		if _, err := io.CopyN(io.Discard, resp.stream, r.offset); err != nil {
			return err
		}
		r.reader = resp.stream
		r.closer = resp.stream
	default:
		return fmt.Errorf("updates: resume HTTP %d", resp.status)
	}
	ok = true
	return nil
}

func (r *mirrorReader) Read(p []byte) (int, error) {
	if r.closed {
		return 0, errors.New("updates: read from a closed download")
	}
	if len(p) == 0 {
		return 0, nil
	}
	if r.done {
		return 0, io.EOF
	}
	for {
		if r.reader == nil {
			if err := r.ensureOpen(); err != nil {
				return 0, err
			}
		}
		if r.total > 0 {
			remaining := r.total - r.offset
			if remaining <= 0 {
				r.done = true
				r.closeCurrent()
				return 0, io.EOF
			}
			if int64(len(p)) > remaining {
				p = p[:remaining]
			}
		}
		n, err := r.reader.Read(p)
		r.offset += int64(n)
		if r.total > 0 && r.offset >= r.total {
			// 已经交付了清单声明的全部字节：即使底层同时返回错误也视为读完，
			// 下一次 Read 直接 EOF（不能再开下一镜像 / 续传）。
			r.done = true
			r.closeCurrent()
			if n > 0 {
				return n, nil
			}
			return 0, io.EOF
		}
		if err == nil {
			if n == 0 {
				continue
			}
			return n, nil
		}
		if err == io.EOF && r.total <= 0 {
			r.done = true
			r.closeCurrent()
			if n > 0 {
				return n, nil
			}
			return 0, io.EOF
		}
		// 读错误，或已知总长度下的提前 EOF：关闭这个镜像，下次打开排名下一
		// 个镜像并从 r.offset 续传。已经读到的 n 字节先正常交给调用方。
		r.closeCurrent()
		if n > 0 {
			return n, nil
		}
	}
}
