//go:build windows

package workbuddy

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

type daclSummary struct {
	protected bool
	sids      []string
	masks     []windows.ACCESS_MASK
	flags     []uint8
}

func readPathDACL(t *testing.T, path string) daclSummary {
	t.Helper()
	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		t.Fatal(err)
	}
	if sd == nil {
		t.Fatal("GetNamedSecurityInfo returned no security descriptor")
	}
	control, _, err := sd.Control()
	if err != nil {
		t.Fatal(err)
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		t.Fatal(err)
	}
	if dacl == nil {
		t.Fatal("security descriptor has no DACL")
	}
	summary := daclSummary{protected: control&windows.SE_DACL_PROTECTED != 0}
	for i := uint32(0); i < uint32(dacl.AceCount); i++ {
		var ace *windows.ACCESS_ALLOWED_ACE
		if err := windows.GetAce(dacl, i, &ace); err != nil {
			t.Fatal(err)
		}
		if ace.Header.AceType != windows.ACCESS_ALLOWED_ACE_TYPE {
			t.Fatalf("unexpected ACE type %d in cache DACL", ace.Header.AceType)
		}
		sid := (*windows.SID)(unsafe.Pointer(&ace.SidStart))
		summary.sids = append(summary.sids, sid.String())
		summary.masks = append(summary.masks, ace.Mask)
		summary.flags = append(summary.flags, ace.Header.AceFlags)
	}
	return summary
}

func setTestDACL(t *testing.T, path, sddl string) {
	t.Helper()
	sd, err := windows.SecurityDescriptorFromString(sddl)
	if err != nil {
		t.Fatal(err)
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		t.Fatal(err)
	}
	info := windows.SECURITY_INFORMATION(windows.DACL_SECURITY_INFORMATION | windows.PROTECTED_DACL_SECURITY_INFORMATION)
	if err := windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, info, nil, nil, dacl, nil); err != nil {
		t.Fatal(err)
	}
}

func assertProtectedUserSystemDACL(t *testing.T, path string, directory bool) {
	t.Helper()
	summary := readPathDACL(t, path)
	if !summary.protected {
		t.Fatal("cache DACL is not protected from inherited ACEs")
	}
	if len(summary.sids) != 2 {
		t.Fatalf("cache DACL should contain exactly current user + SYSTEM, got SIDs %v", summary.sids)
	}
	userSID, err := currentUserSIDString()
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{userSID: true, "S-1-5-18": true}
	fullMask := windows.ACCESS_MASK(windows.STANDARD_RIGHTS_REQUIRED | windows.SYNCHRONIZE | 0x1FF)
	for i, sid := range summary.sids {
		if !want[sid] {
			t.Fatalf("cache DACL contains unexpected SID %q", sid)
		}
		if summary.masks[i] != fullMask {
			t.Fatalf("cache DACL ACE for %q mask = %#x, want full access %#x", sid, summary.masks[i], fullMask)
		}
		if directory && summary.flags[i]&(windows.OBJECT_INHERIT_ACE|windows.CONTAINER_INHERIT_ACE) != windows.OBJECT_INHERIT_ACE|windows.CONTAINER_INHERIT_ACE {
			t.Fatalf("cache directory ACE for %q lacks OICI inheritance flags: %#x", sid, summary.flags[i])
		}
	}
	if summary.sids[0] == summary.sids[1] {
		t.Fatal("cache DACL contains duplicate identical SIDs")
	}
}

func TestRefreshCacheProtectsTokenWithWindowsDACL(t *testing.T) {
	userSID, err := currentUserSIDString()
	if err != nil {
		t.Fatal(err)
	}
	cacheDir := filepath.Join(t.TempDir(), "workbuddy-cache")
	if err := os.MkdirAll(cacheDir, 0700); err != nil {
		t.Fatal(err)
	}
	// 先合成一个对 Everyone 完全开放且可继承的目录，模拟不安全的既有缓存目录。
	permissiveDir := fmt.Sprintf("D:P(A;OICI;FA;;;WD)(A;OICI;FA;;;SY)(A;OICI;FA;;;%s)", userSID)
	setTestDACL(t, cacheDir, permissiveDir)
	if s := readPathDACL(t, cacheDir); !containsSID(s.sids, "S-1-1-0") {
		t.Fatal("test setup failed: cache directory does not grant Everyone access")
	}

	cachePath := authCacheFileIn(cacheDir)
	old := Auth{
		AccessToken: "old-access-synthetic", RefreshToken: "old-refresh-synthetic",
		ExpiresAt: time.Now().Add(time.Hour).UnixMilli(), Domain: "cn.example.test", UID: "uid-refresh",
	}
	writeAuthFile(t, cachePath, old, time.Time{})
	permissiveFile := fmt.Sprintf("D:P(A;;FA;;;WD)(A;;FA;;;SY)(A;;FA;;;%s)", userSID)
	setTestDACL(t, cachePath, permissiveFile)
	if s := readPathDACL(t, cachePath); !containsSID(s.sids, "S-1-1-0") {
		t.Fatal("test setup failed: old cache file does not grant Everyone access")
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"data":{"accessToken":"new-access-synthetic","refreshToken":"new-refresh-synthetic","expiresIn":3600}}`)
	}))
	defer srv.Close()
	cachePtr := new(Auth)
	*cachePtr = old
	store := &AuthStore{baseURL: srv.URL, client: srv.Client(), cacheDir: cacheDir, cache: cachePtr}
	next, err := store.Refresh(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if next.AccessToken != "new-access-synthetic" || next.RefreshToken != "new-refresh-synthetic" {
		t.Fatal("refresh did not update the synthetic credential")
	}

	// 写入走临时文件 + 原子替换；替换后的缓存文件和目录都必须仍然只有当前用户与 SYSTEM。
	assertProtectedUserSystemDACL(t, cachePath, false)
	assertProtectedUserSystemDACL(t, cacheDir, true)

	raw, err := os.ReadFile(cachePath)
	if err != nil {
		t.Fatal(err)
	}
	var onDisk Auth
	if err := json.Unmarshal(raw, &onDisk); err != nil {
		t.Fatal(err)
	}
	if onDisk.AccessToken != "new-access-synthetic" || onDisk.RefreshToken != "new-refresh-synthetic" {
		t.Fatal("protected cache file does not contain the refreshed credential")
	}
	entries, err := os.ReadDir(cacheDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasSuffix(entry.Name(), ".tmp") {
			t.Fatal("Refresh left a temporary cache file behind")
		}
	}
}

func TestLoadOnlyMigratesExistingCacheDACL(t *testing.T) {
	userSID, err := currentUserSIDString()
	if err != nil {
		t.Fatal(err)
	}
	isolateAuthEnv(t)
	cacheDir := filepath.Join(t.TempDir(), "old-workbuddy-cache")
	if err := os.MkdirAll(cacheDir, 0700); err != nil {
		t.Fatal(err)
	}
	permissiveDir := fmt.Sprintf("D:P(A;OICI;FA;;;WD)(A;OICI;FA;;;SY)(A;OICI;FA;;;%s)", userSID)
	setTestDACL(t, cacheDir, permissiveDir)

	cachePath := authCacheFileIn(cacheDir)
	old := Auth{
		AccessToken: "old-cached-access-synthetic", RefreshToken: "old-cached-refresh-synthetic",
		ExpiresAt: time.Now().Add(time.Hour).UnixMilli(), Domain: "cn.example.test", UID: "uid-old-cache",
	}
	writeAuthFile(t, cachePath, old, time.Time{})
	permissiveFile := fmt.Sprintf("D:P(A;;FA;;;WD)(A;;FA;;;SY)(A;;FA;;;%s)", userSID)
	setTestDACL(t, cachePath, permissiveFile)
	if s := readPathDACL(t, cachePath); !containsSID(s.sids, "S-1-1-0") {
		t.Fatal("test setup failed: old cache file does not grant Everyone access")
	}

	store := &AuthStore{cacheDir: cacheDir}
	got, err := store.Load(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if got.AccessToken != old.AccessToken || got.RefreshToken != old.RefreshToken || got.UID != old.UID {
		t.Fatal("Load-only migration did not return the existing cache credential")
	}
	assertProtectedUserSystemDACL(t, cachePath, false)
	assertProtectedUserSystemDACL(t, cacheDir, true)
}

func containsSID(sids []string, want string) bool {
	for _, sid := range sids {
		if sid == want {
			return true
		}
	}
	return false
}
