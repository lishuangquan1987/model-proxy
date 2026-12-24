package updates

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"os"
	"testing"
	"time"
)

// TestRealOpenViaMirrors 经真实 GitHub 镜像读取当前最新 Release 的更新清单，
// 再用清单里的 URL 下载对应更新归档并对长度、gzip 完整性做检查。需要外网访问
// 镜像，默认 Skip，只有显式 MODEL_PROXY_UPDATE_REAL_TEST=1 才运行。
func TestRealOpenViaMirrors(t *testing.T) {
	if os.Getenv("MODEL_PROXY_UPDATE_REAL_TEST") != "1" {
		t.Skip("set MODEL_PROXY_UPDATE_REAL_TEST=1 to exercise real GitHub mirrors")
	}
	s := NewSource(testRepo, TargetForRuntime(), nil)
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	rc, err := s.Manifest(ctx, false)
	if err != nil {
		t.Fatalf("Manifest via real mirrors: %v", err)
	}
	raw, err := io.ReadAll(rc)
	_ = rc.Close()
	if err != nil {
		t.Fatalf("read real manifest: %v", err)
	}
	var m struct {
		Version    string `json:"version"`
		URL        string `json:"url"`
		Size       int64  `json:"size"`
		Signature  string `json:"signature"`
		Signature2 string `json:"signature2"`
	}
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("decode real manifest: %v (%q)", err, raw)
	}
	if m.Version == "" || !validAssetURL(m.URL) || m.Size <= 0 || m.Signature == "" || m.Signature2 == "" {
		t.Fatalf("real manifest is incomplete: %+v", m)
	}
	rc, err = s.Open(ctx, m.URL)
	if err != nil {
		t.Fatalf("Open real archive via mirrors: %v", err)
	}
	body, err := io.ReadAll(rc)
	_ = rc.Close()
	if err != nil {
		t.Fatalf("read real archive: %v", err)
	}
	if int64(len(body)) != m.Size {
		t.Fatalf("real archive length = %d, manifest size = %d", len(body), m.Size)
	}
	if len(body) < 1<<20 {
		t.Fatalf("real archive too small: %d bytes", len(body))
	}
	if !bytes.HasPrefix(body, []byte{0x1f, 0x8b}) {
		t.Fatalf("real archive does not start with gzip magic: %q", body[:min(len(body), 16)])
	}
	zr, err := gzip.NewReader(bytes.NewReader(body))
	if err != nil {
		t.Fatalf("real archive is not gzip: %v", err)
	}
	header := make([]byte, 512)
	n, err := io.ReadFull(zr, header)
	_ = zr.Close()
	if err != nil && err != io.ErrUnexpectedEOF {
		t.Fatalf("decompress real archive: %v", err)
	}
	if n == 0 || len(bytes.Trim(header[:min(n, 100)], "\x00")) == 0 {
		t.Fatalf("real archive decompressed to an empty tar header")
	}
	t.Logf("real manifest version=%s archive=%d bytes", m.Version, len(body))
}
