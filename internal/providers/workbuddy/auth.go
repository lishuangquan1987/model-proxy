package workbuddy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/lishuangquan/model-proxy/internal/core"
)

const (
	activeAuthFileName = "workbuddy-desktop.info"
	authCacheFileName  = "auth-cache.json"

	defaultRefreshTimeout      = 10 * time.Second
	maxRefreshExpiresInSeconds = (1<<63 - 1) / 1_000_000_000
)

// errAuthFileAutoNotFound 仅表示自动探测没有找到桌面端凭据；显式指定路径失败使用独立错误。
var errAuthFileAutoNotFound = errors.New("WorkBuddy auth file not found; log in to the WorkBuddy desktop app or set WORKBUDDY_AUTH_FILE")

// errGlobalWorkBuddy 是 v1 对 Global 凭据的统一拒绝提示。
var errGlobalWorkBuddy = errors.New("当前版本仅支持 WorkBuddy 国内版 (global edition is not supported yet)")

// Auth 是解析后的 WorkBuddy 登录凭据；token 只驻留进程内或写入代理自己的 0600 缓存。
type Auth struct {
	AccessToken      string `json:"accessToken"`
	RefreshToken     string `json:"refreshToken"`
	ExpiresAt        int64  `json:"expiresAt"`        // 毫秒时间戳
	RefreshExpiresAt int64  `json:"refreshExpiresAt"` // 毫秒时间戳
	Domain           string `json:"domain"`
	UID              string `json:"uid"`
	EnterpriseID     string `json:"enterpriseId"`
	SourcePath       string `json:"sourcePath"`
	Encrypted        bool   `json:"encrypted"`
}

// AuthStore 只读 WorkBuddy 桌面端凭据，按需解密并刷新令牌；刷新结果只写自有缓存。
type AuthStore struct {
	mu          sync.Mutex
	commitMu    sync.Mutex
	locator     *ElectronLocator
	client      *http.Client
	cache       *Auth
	authFile    string // 配置；仅通过 setConfig 修改
	cacheDir    string
	electronBin string // 仅通过 setConfig 修改，配置变化需递增 generation 并清空 locator 的 key 缓存
	baseURL     string // 测试可覆盖；默认 https://copilot.tencent.com
	appVersion  string
	cliVersion  string

	cacheFromLoad  bool
	loadedAuthPath string
	loadedAuthInfo os.FileInfo
	generation     uint64

	refreshFlight  *refreshFlight
	refreshTimeout time.Duration

	// closed 由 Close 置位（受 mu 保护）：关闭后不再接受新的刷新，也不提交在途刷新结果。
	closed bool
	// lifecycleCtx/lifecycleCancel 取消在途刷新请求；nil 时（测试/旧构造）沿用旧语义。
	lifecycleCtx    context.Context
	lifecycleCancel context.CancelFunc
}

type refreshFlight struct {
	done chan struct{}
	auth *Auth
	err  error
}

func authCandidateDirsFor(goos, home string, getenv func(string) string) []string {
	buddyAuthDir := func(dir string) string {
		return filepath.Join(dir, "CodeBuddyExtension", "Data", "Public", "auth")
	}
	switch goos {
	case "windows":
		var dirs []string
		if local := getenv("LOCALAPPDATA"); local != "" {
			dirs = append(dirs, buddyAuthDir(local))
		}
		if appdata := getenv("APPDATA"); appdata != "" {
			dirs = append(dirs, buddyAuthDir(appdata))
		}
		if home != "" {
			dirs = append(dirs, filepath.Join(home, ".workbuddy", "auth"))
		}
		return dirs
	case "darwin":
		if home == "" {
			return nil
		}
		return []string{filepath.Join(home, "Library", "Application Support", "CodeBuddyExtension", "Data", "Public", "auth")}
	case "linux":
		var dirs []string
		cfg := getenv("XDG_CONFIG_HOME")
		if cfg == "" && home != "" {
			cfg = filepath.Join(home, ".config")
		}
		if cfg != "" {
			dirs = append(dirs, buddyAuthDir(cfg))
		}
		data := getenv("XDG_DATA_HOME")
		if data == "" && home != "" {
			data = filepath.Join(home, ".local", "share")
		}
		if data != "" {
			dirs = append(dirs, buddyAuthDir(data))
		}
		if home != "" {
			dirs = append(dirs, filepath.Join(home, ".workbuddy", "auth"))
		}
		return dirs
	default:
		return nil
	}
}

func authCandidateDirs() []string {
	home, _ := os.UserHomeDir()
	return authCandidateDirsFor(runtime.GOOS, home, os.Getenv)
}

// authCandidatePaths 是计划接口保留的候选视图：显式环境变量在前，随后是各平台活动凭据路径。
func authCandidatePaths() []string {
	var out []string
	if v := os.Getenv("WORKBUDDY_AUTH_FILE"); v != "" {
		out = append(out, v)
	}
	for _, dir := range authCandidateDirs() {
		out = append(out, filepath.Join(dir, activeAuthFileName))
	}
	return out
}

func isHistorySnapshotName(name string) bool {
	if name == activeAuthFileName {
		return false
	}
	if !strings.HasPrefix(name, "workbuddy-desktop.") || !strings.HasSuffix(name, ".info") {
		return false
	}
	if strings.Contains(strings.ToLower(name), "-ai") {
		return false
	}
	middle := strings.TrimSuffix(strings.TrimPrefix(name, "workbuddy-desktop."), ".info")
	return middle != ""
}

func explicitAuthFile(path, source string) (string, error) {
	st, err := os.Stat(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", fmt.Errorf("WorkBuddy auth file from %s does not exist: %s", source, path)
		}
		return "", fmt.Errorf("stat WorkBuddy auth file from %s: %w", source, err)
	}
	if !st.Mode().IsRegular() {
		return "", fmt.Errorf("WorkBuddy auth file from %s is not a regular file: %s", source, path)
	}
	return path, nil
}

// authFileReadHook 仅供测试模拟“打开后文件仍在变化”的竞态，生产路径为 nil。
var authFileReadHook func(*os.File)

var errAuthFileChanged = errors.New("WorkBuddy auth file changed while reading")

type authFileSnapshot struct {
	data []byte
	info os.FileInfo
}

// readAuthFileSnapshot 在同一打开句柄上读取，并用读取前/后的 fstat 以及路径身份核对内容与元数据一致。
func readAuthFileSnapshot(path string) (authFileSnapshot, error) {
	const attempts = 3
	for attempt := 0; attempt < attempts; attempt++ {
		snapshot, err := readAuthFileSnapshotOnce(path)
		if errors.Is(err, errAuthFileChanged) {
			continue
		}
		return snapshot, err
	}
	return authFileSnapshot{}, errAuthFileChanged
}

func readAuthFileSnapshotOnce(path string) (authFileSnapshot, error) {
	f, err := os.Open(path)
	if err != nil {
		return authFileSnapshot{}, err
	}
	defer f.Close()
	before, err := f.Stat()
	if err != nil {
		return authFileSnapshot{}, err
	}
	if !before.Mode().IsRegular() {
		return authFileSnapshot{}, errAuthFileChanged
	}
	if authFileReadHook != nil {
		authFileReadHook(f)
	}
	data, err := io.ReadAll(f)
	if err != nil {
		return authFileSnapshot{}, err
	}
	after, err := f.Stat()
	if err != nil {
		return authFileSnapshot{}, err
	}
	if before.Size() != after.Size() || !before.ModTime().Equal(after.ModTime()) {
		return authFileSnapshot{}, errAuthFileChanged
	}
	pathInfo, err := os.Stat(path)
	if err != nil || !pathInfo.Mode().IsRegular() || !os.SameFile(pathInfo, after) ||
		pathInfo.Size() != after.Size() || !pathInfo.ModTime().Equal(after.ModTime()) {
		return authFileSnapshot{}, errAuthFileChanged
	}
	return authFileSnapshot{data: data, info: after}, nil
}

type authFileCandidate struct {
	path string
	mod  time.Time
}

func pickAuthFile() (string, error) {
	return pickAuthFileWithOverride("")
}

// pickAuthFileWithOverride 严格按显式 override > WORKBUDDY_AUTH_FILE > 自动探测解析路径。
// 显式路径缺失或不是普通文件时立即报错，绝不回退到其它文件。
func pickAuthFileWithOverride(override string) (string, error) {
	if override != "" {
		return explicitAuthFile(override, "authFile")
	}
	if env := os.Getenv("WORKBUDDY_AUTH_FILE"); env != "" {
		return explicitAuthFile(env, "WORKBUDDY_AUTH_FILE")
	}

	dirs := authCandidateDirs()
	var candidates []authFileCandidate
	// 先全局寻找活动凭据文件；只要任一目录存在活动文件，就不扫描历史快照。
	for _, dir := range dirs {
		active := filepath.Join(dir, activeAuthFileName)
		if st, err := os.Stat(active); err == nil && st.Mode().IsRegular() {
			candidates = append(candidates, authFileCandidate{active, st.ModTime()})
		}
	}
	if len(candidates) == 0 {
		for _, dir := range dirs {
			entries, err := os.ReadDir(dir)
			if err != nil {
				continue
			}
			for _, entry := range entries {
				if !isHistorySnapshotName(entry.Name()) {
					continue
				}
				p := filepath.Join(dir, entry.Name())
				if st, err := os.Stat(p); err == nil && st.Mode().IsRegular() {
					candidates = append(candidates, authFileCandidate{p, st.ModTime()})
				}
			}
		}
	}
	if len(candidates) == 0 {
		return "", errAuthFileAutoNotFound
	}
	sort.SliceStable(candidates, func(i, j int) bool { return candidates[i].mod.After(candidates[j].mod) })
	return candidates[0].path, nil
}

func isGlobalDomain(domain string) bool {
	d := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(domain)), ".")
	return d == "workbuddy.ai" || strings.HasSuffix(d, ".workbuddy.ai")
}

func normMillis(v any) int64 {
	var n int64
	switch x := v.(type) {
	case float64:
		n = int64(x)
	case float32:
		n = int64(x)
	case int:
		n = int64(x)
	case int64:
		n = x
	case json.Number:
		if i, err := x.Int64(); err == nil {
			n = i
		} else if f, err := x.Float64(); err == nil {
			n = int64(f)
		} else {
			return 0
		}
	default:
		return 0
	}
	if n <= 0 {
		return 0
	}
	if n > 1e11 {
		return n
	}
	if n > 1e9 {
		return n * 1000
	}
	return 0
}

func strOf(v any) string {
	s, _ := v.(string)
	return s
}

func authSections(doc map[string]any) (authObj, acctObj map[string]any) {
	authObj, _ = doc["auth"].(map[string]any)
	acctObj, _ = doc["account"].(map[string]any)
	if authObj == nil {
		authObj = doc
	}
	if acctObj == nil {
		acctObj = doc
	}
	return authObj, acctObj
}

func fieldIsEncrypted(v any) bool {
	_, ok := v.(map[string]any)
	return ok
}

func parseDesktopAuth(ctx context.Context, path string, b []byte, locator *ElectronLocator) (*Auth, error) {
	var doc map[string]any
	if err := json.Unmarshal(b, &doc); err != nil {
		return nil, fmt.Errorf("parse WorkBuddy auth file %s: %w", path, err)
	}
	authObj, acctObj := authSections(doc)
	domain := strOf(authObj["domain"])
	if isGlobalDomain(domain) {
		return nil, errGlobalWorkBuddy
	}

	accessValue := authObj["accessToken"]
	refreshValue := authObj["refreshToken"]
	encrypted := fieldIsEncrypted(accessValue) || fieldIsEncrypted(refreshValue)
	var key []byte
	if encrypted {
		if locator == nil {
			locator = &ElectronLocator{}
		}
		var err error
		key, err = locator.AtRestKey(ctx)
		if err != nil {
			return nil, fmt.Errorf("get WorkBuddy at-rest key: %w", err)
		}
	}
	access, err := DecryptJSONValue(key, accessValue)
	if err != nil {
		return nil, fmt.Errorf("decrypt WorkBuddy accessToken: %w", err)
	}
	refresh, err := DecryptJSONValue(key, refreshValue)
	if err != nil {
		return nil, fmt.Errorf("decrypt WorkBuddy refreshToken: %w", err)
	}
	return &Auth{
		AccessToken:      access,
		RefreshToken:     refresh,
		ExpiresAt:        normMillis(authObj["expiresAt"]),
		RefreshExpiresAt: normMillis(authObj["refreshExpiresAt"]),
		Domain:           domain,
		UID:              strOf(acctObj["uid"]),
		EnterpriseID:     strOf(acctObj["enterpriseId"]),
		SourcePath:       path,
		Encrypted:        encrypted,
	}, nil
}

func readAuthCache(cacheDir string) (*Auth, time.Time, bool, error) {
	if cacheDir == "" {
		return nil, time.Time{}, false, nil
	}
	path := filepath.Join(cacheDir, authCacheFileName)
	snapshot, err := readAuthFileSnapshot(path)
	if err != nil {
		return nil, time.Time{}, false, nil
	}
	var auth Auth
	if err := json.Unmarshal(snapshot.data, &auth); err != nil {
		return nil, time.Time{}, false, nil
	}
	if auth.AccessToken == "" && auth.RefreshToken == "" {
		return nil, time.Time{}, false, nil
	}
	// 自有缓存此前可能由旧版本或其它进程以宽权限写入；在信任并返回 token 前先收紧权限。
	if err := hardenExistingCache(cacheDir, path); err != nil {
		return nil, time.Time{}, false, fmt.Errorf("secure WorkBuddy auth cache: %w", err)
	}
	return &auth, snapshot.info.ModTime(), true, nil
}

// chooseAuth 落实凭据比较策略：不同 uid 以桌面端为准；同 uid 优先刷新令牌寿命更长、
// 其次 access token 更新、最后较近修改的来源。加密桌面凭据读不到 refreshToken 时始终以桌面端为准。
func chooseAuth(desktop, cached *Auth, desktopMod, cacheMod time.Time) *Auth {
	if desktop == nil {
		return cached
	}
	if cached == nil {
		return desktop
	}
	if cached.UID != desktop.UID {
		return desktop
	}
	if desktop.Encrypted && desktop.RefreshToken == "" {
		return desktop
	}
	if cached.RefreshExpiresAt != desktop.RefreshExpiresAt {
		if cached.RefreshExpiresAt > desktop.RefreshExpiresAt {
			return cached
		}
		return desktop
	}
	if (cached.RefreshToken != "") != (desktop.RefreshToken != "") {
		if cached.RefreshToken != "" {
			return cached
		}
		return desktop
	}
	if cached.ExpiresAt != desktop.ExpiresAt {
		if cached.ExpiresAt > desktop.ExpiresAt {
			return cached
		}
		return desktop
	}
	if cacheMod.After(desktopMod) {
		return cached
	}
	return desktop
}

// authSubstantivelyEqual 仅比较凭据实质内容；路径、mtime、加密形态等元数据变化不参与 generation 判定。
func authSubstantivelyEqual(a, b *Auth) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.UID == b.UID &&
		a.AccessToken == b.AccessToken &&
		a.RefreshToken == b.RefreshToken &&
		a.ExpiresAt == b.ExpiresAt &&
		a.RefreshExpiresAt == b.RefreshExpiresAt &&
		a.Domain == b.Domain &&
		a.EnterpriseID == b.EnterpriseID
}

// setConfig 是 Task 7 更新 authFile/electronBin 的唯一入口；配置变化必须递增 generation 并丢弃旧状态，
// 使在途 Load/Refresh 的提交按 generation 失败重试或被拒绝，不能绕过 CAS。
func (s *AuthStore) setConfig(authFile, electronBin string) {
	s.commitMu.Lock()
	defer s.commitMu.Unlock()
	s.mu.Lock()
	changed := s.authFile != authFile || s.electronBin != electronBin
	s.authFile, s.electronBin = authFile, electronBin
	locator := s.locator
	if changed {
		s.cache = nil
		s.cacheFromLoad = false
		s.loadedAuthPath = ""
		s.loadedAuthInfo = nil
		s.generation++
		// 保留 refreshFlight 作为在途请求屏障：它完成后由 finishRefreshLocked 清理；
		// 期间新的 Refresh 继续等待同一 flight，并因 generation 变化收到 stale 冲突。
	}
	s.mu.Unlock()
	if locator != nil {
		locator.setExplicitPath(electronBin)
	}
}

// loadedSourcePath 返回最近一次成功加载实际使用的凭据文件路径（仅路径，不含 token）。
func (s *AuthStore) loadedSourcePath() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.loadedAuthPath != "" {
		return s.loadedAuthPath
	}
	if s.cache != nil {
		return s.cache.SourcePath
	}
	return ""
}

type authLoadSnapshot struct {
	authFile       string
	cacheDir       string
	electronBin    string
	generation     uint64
	cache          *Auth
	cacheFromLoad  bool
	loadedAuthPath string
	loadedAuthInfo os.FileInfo
	locator        *ElectronLocator
}

type loadedAuthResult struct {
	auth       *Auth
	loadedPath string
	loadedInfo os.FileInfo
}

func loadAuthFromSources(ctx context.Context, snap authLoadSnapshot, path string, pathErr error) (*loadedAuthResult, error) {
	if pathErr != nil {
		if !errors.Is(pathErr, errAuthFileAutoNotFound) {
			return nil, pathErr
		}
		cached, _, ok, err := readAuthCache(snap.cacheDir)
		if err != nil {
			return nil, err
		}
		if !ok {
			cached = nil
		}
		if snap.cacheFromLoad && snap.cache != nil {
			// 桌面端文件消失时，上一次成功加载或刷新得到的凭据同样是候选；
			// 内存可能比磁盘更新（例如刷新成功后写 auth-cache 失败）。
			cached = chooseAuth(snap.cache, cached, time.Time{}, time.Time{})
		}
		if cached == nil {
			return nil, pathErr
		}
		if isGlobalDomain(cached.Domain) {
			return nil, errGlobalWorkBuddy
		}
		return &loadedAuthResult{auth: cached}, nil
	}

	snapshot, err := readAuthFileSnapshot(path)
	if err != nil {
		if errors.Is(err, errAuthFileChanged) {
			return nil, errors.New("WorkBuddy auth file kept changing while reading; retry")
		}
		return nil, fmt.Errorf("read WorkBuddy auth file: %w", err)
	}
	desktop, err := parseDesktopAuth(ctx, path, snapshot.data, snap.locator)
	if err != nil {
		return nil, err
	}
	cached, cacheMod, ok, err := readAuthCache(snap.cacheDir)
	if err != nil {
		return nil, err
	}
	if !ok {
		cached = nil
	}
	if snap.cacheFromLoad && snap.cache != nil && snap.cache.UID == desktop.UID {
		// 内存缓存可能是刷新成功后尚未落盘的最新凭据（写盘失败时仍保留）
		// 或另一进程写盘前更早的凭据；但只与当前桌面账号同 UID 的候选参与比较，
		// 不能让仍停留在旧账号 B 的内存凭据短路掉桌面账号 A 的新磁盘缓存。
		if cached == nil || cached.UID != desktop.UID {
			cached = snap.cache
			cacheMod = time.Time{}
		} else {
			cached = chooseAuth(snap.cache, cached, time.Time{}, cacheMod)
			if cached == snap.cache {
				cacheMod = time.Time{}
			}
		}
	}
	chosen := chooseAuth(desktop, cached, snapshot.info.ModTime(), cacheMod)
	if isGlobalDomain(chosen.Domain) {
		return nil, errGlobalWorkBuddy
	}
	return &loadedAuthResult{auth: chosen, loadedPath: path, loadedInfo: snapshot.info}, nil
}

// commitLoaded 在提交锁内核对 generation 与配置，再替换内存；仅实质凭据变化才递增 generation。
// 已关闭的 store 不再提交迟到的 Load 结果（关闭后仍可能有一个在途 Load 完成）。
func (s *AuthStore) commitLoaded(snap authLoadSnapshot, result *loadedAuthResult) bool {
	s.commitMu.Lock()
	defer s.commitMu.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return false
	}
	if s.generation != snap.generation || s.authFile != snap.authFile || s.cacheDir != snap.cacheDir || s.electronBin != snap.electronBin {
		return false
	}
	if !authSubstantivelyEqual(s.cache, result.auth) {
		s.generation++
	}
	s.cache = result.auth
	s.cacheFromLoad = true
	s.loadedAuthPath = result.loadedPath
	s.loadedAuthInfo = result.loadedInfo
	return true
}

// Load 读取当前账号的 WorkBuddy 凭据。显式配置路径无效时直接返回错误；自动探测不到桌面端文件时
// 可使用代理自己的 auth-cache（但显式路径缺失不会回退到缓存）。读取/解密在状态锁外完成，
// 提交时若 generation 已因并发 Load/Refresh 提交变化（例如换账号）则安全重试。
func (s *AuthStore) Load(ctx context.Context) (*Auth, error) {
	for attempt := 0; attempt < 3; attempt++ {
		s.mu.Lock()
		if s.closed {
			s.mu.Unlock()
			return nil, &core.Error{Code: core.CodeProviderDisabled, Message: "provider closed"}
		}
		fresh := s.cache != nil && s.cache.AccessToken != "" && time.Now().UnixMilli() < s.cache.ExpiresAt-5*60*1000
		// 手动注入且未配置 authFile 的 fresh 缓存没有来源文件可核对，保持计划中的快速路径
		// （Task 7 测试这样注入）。显式 authFile 仍必须按 override 优先级重新读取。
		if fresh && !s.cacheFromLoad && s.authFile == "" {
			// 显式环境来源仍须有效；但不为已有内存缓存去自动探测任何凭据。
			if env := os.Getenv("WORKBUDDY_AUTH_FILE"); env != "" {
				if _, err := explicitAuthFile(env, "WORKBUDDY_AUTH_FILE"); err != nil {
					s.mu.Unlock()
					return nil, err
				}
			}
			if isGlobalDomain(s.cache.Domain) {
				s.mu.Unlock()
				return nil, errGlobalWorkBuddy
			}
			cache := s.cache
			s.mu.Unlock()
			return cache, nil
		}

		path, pathErr := pickAuthFileWithOverride(s.authFile)
		// fresh 且来源文件未变化时无需重读、重解密；任意账号/文件身份变化都会继续读取并提交新 generation。
		if fresh && s.cacheFromLoad && s.loadedAuthInfo != nil && pathErr == nil {
			if st, statErr := os.Stat(path); statErr == nil && path == s.loadedAuthPath &&
				os.SameFile(st, s.loadedAuthInfo) && st.Size() == s.loadedAuthInfo.Size() && st.ModTime().Equal(s.loadedAuthInfo.ModTime()) {
				if isGlobalDomain(s.cache.Domain) {
					s.mu.Unlock()
					return nil, errGlobalWorkBuddy
				}
				cache := s.cache
				s.mu.Unlock()
				return cache, nil
			}
		}
		snap := authLoadSnapshot{
			authFile: s.authFile, cacheDir: s.cacheDir, electronBin: s.electronBin, generation: s.generation,
			cache: s.cache, cacheFromLoad: s.cacheFromLoad,
			loadedAuthPath: s.loadedAuthPath, loadedAuthInfo: s.loadedAuthInfo, locator: s.locator,
		}
		if snap.locator == nil {
			snap.locator = &ElectronLocator{}
			s.locator = snap.locator
		}
		snap.locator.setExplicitPath(snap.electronBin)
		s.mu.Unlock()

		result, err := loadAuthFromSources(ctx, snap, path, pathErr)
		if err != nil {
			return nil, err
		}
		if s.commitLoaded(snap, result) {
			return result.auth, nil
		}
	}
	return nil, errors.New("WorkBuddy credentials changed concurrently; retry")
}

func writeAuthCache(cacheDir string, auth *Auth) error {
	if err := os.MkdirAll(cacheDir, 0700); err != nil {
		return err
	}
	if err := os.Chmod(cacheDir, 0700); err != nil {
		return err
	}
	if err := secureCacheDirectory(cacheDir); err != nil {
		return err
	}
	b, err := json.Marshal(auth)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(cacheDir, "auth-cache-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	if err := tmp.Chmod(0600); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := secureCacheFile(tmpName); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(b); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, filepath.Join(cacheDir, authCacheFileName)); err != nil {
		return err
	}
	cleanup = false
	return nil
}

func applyRefreshHeaders(req *http.Request, auth *Auth, appVersion, cliVersion string) {
	if appVersion == "" {
		appVersion = "5.9.3"
	}
	ua := "WorkBuddy/" + appVersion + " WorkBuddy/" + appVersion
	if cliVersion != "" {
		ua += " CLI/" + cliVersion
	}
	req.Header.Set("User-Agent", ua)
	req.Header.Set("Authorization", "Bearer "+auth.AccessToken)
	req.Header.Set("X-IDE-Type", "WorkBuddy")
	req.Header.Set("X-IDE-Name", "WorkBuddy")
	req.Header.Set("X-IDE-Version", appVersion)
	req.Header.Set("X-Product", "SaaS")
	if auth.UID != "" {
		req.Header.Set("X-User-Id", auth.UID)
	} else {
		req.Header.Set("X-No-User-Id", "1")
	}
	if auth.EnterpriseID != "" {
		req.Header.Set("X-Enterprise-Id", auth.EnterpriseID)
	} else {
		req.Header.Set("X-No-Enterprise-Id", "1")
	}
	if auth.Domain != "" {
		req.Header.Set("X-Domain", auth.Domain)
	} else {
		req.Header.Set("X-No-Department-Info", "1")
	}
}

// refreshHTTPClient 克隆调用方 client，并只允许同 scheme+host 的重定向，避免跨源泄漏 X-Refresh-Token。
func refreshHTTPClient(client *http.Client) *http.Client {
	if client == nil {
		client = http.DefaultClient
	}
	originalCheckRedirect := client.CheckRedirect
	return &http.Client{
		Transport: client.Transport,
		Jar:       client.Jar,
		Timeout:   client.Timeout,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) == 0 {
				return errors.New("WorkBuddy token refresh refused a redirect without request history")
			}
			origin := via[0].URL
			if !strings.EqualFold(req.URL.Scheme, origin.Scheme) || !strings.EqualFold(req.URL.Host, origin.Host) {
				return fmt.Errorf("WorkBuddy token refresh refused cross-origin redirect from %s://%s to %s://%s", origin.Scheme, origin.Host, req.URL.Scheme, req.URL.Host)
			}
			if originalCheckRedirect != nil {
				return originalCheckRedirect(req, via)
			}
			if len(via) >= 10 {
				return errors.New("stopped after 10 redirects")
			}
			return nil
		},
	}
}

func parseRefreshExpiresIn(raw json.Number) (float64, error) {
	text := strings.TrimSpace(string(raw))
	if text == "" {
		return 0, errors.New("WorkBuddy token refresh response is missing expiresIn")
	}
	seconds, err := strconv.ParseFloat(text, 64)
	if err != nil || math.IsNaN(seconds) || math.IsInf(seconds, 0) {
		return 0, fmt.Errorf("WorkBuddy token refresh response has invalid expiresIn %q", text)
	}
	if seconds <= 0 || seconds > maxRefreshExpiresInSeconds {
		return 0, fmt.Errorf("WorkBuddy token refresh response has out-of-range expiresIn (must be >0 and <= %d seconds)", int64(maxRefreshExpiresInSeconds))
	}
	return seconds, nil
}

func waitRefreshFlight(ctx context.Context, flight *refreshFlight) (*Auth, error) {
	select {
	case <-flight.done:
		return flight.auth, flight.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// performRefresh 在状态锁与提交锁之外完成网络请求与响应校验；不写盘、不提交状态。
func (s *AuthStore) performRefresh(ctx context.Context, auth *Auth, client *http.Client, baseURL, appVersion, cliVersion string) (*Auth, error) {
	if baseURL == "" {
		baseURL = "https://copilot.tencent.com"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(baseURL, "/")+"/v2/plugin/auth/token/refresh", nil)
	if err != nil {
		return nil, fmt.Errorf("create WorkBuddy refresh request: %w", err)
	}
	req.Header.Set("X-Refresh-Token", auth.RefreshToken)
	req.Header.Set("X-Auth-Refresh-Source", "workbuddy")
	applyRefreshHeaders(req, auth, appVersion, cliVersion)

	resp, err := refreshHTTPClient(client).Do(req)
	if err != nil {
		return nil, fmt.Errorf("WorkBuddy token refresh request: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 8<<10))
		return nil, fmt.Errorf("WorkBuddy token refresh failed: HTTP %s", resp.Status)
	}

	var body struct {
		Data struct {
			AccessToken  string      `json:"accessToken"`
			RefreshToken string      `json:"refreshToken"`
			ExpiresIn    json.Number `json:"expiresIn"`
			Domain       string      `json:"domain"`
		} `json:"data"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&body); err != nil {
		return nil, fmt.Errorf("decode WorkBuddy token refresh response: %w", err)
	}
	if body.Data.AccessToken == "" {
		return nil, errors.New("WorkBuddy token refresh response is missing accessToken")
	}
	expiresIn, err := parseRefreshExpiresIn(body.Data.ExpiresIn)
	if err != nil {
		return nil, err
	}

	next := *auth
	next.AccessToken = body.Data.AccessToken
	if body.Data.RefreshToken != "" {
		next.RefreshToken = body.Data.RefreshToken
	}
	if body.Data.Domain != "" {
		next.Domain = body.Data.Domain
	}
	if isGlobalDomain(next.Domain) {
		return nil, errGlobalWorkBuddy
	}
	next.ExpiresAt = time.Now().Add(time.Duration(expiresIn * float64(time.Second))).UnixMilli()
	return &next, nil
}

var errRefreshCredentialChanged = errors.New("WorkBuddy credentials changed while refreshing; discarded stale refresh result")

// finishRefreshLocked 必须在持有 s.mu 时调用。
func (s *AuthStore) finishRefreshLocked(flight *refreshFlight, auth *Auth, err error) {
	flight.auth, flight.err = auth, err
	if s.refreshFlight == flight {
		s.refreshFlight = nil
	}
	close(flight.done)
}

// commitRefresh 在提交锁内再次确认 generation（以及来源配置）未变后才落盘并提交内存。
// 写盘期间只释放状态锁，因此读取方仍可继续；但任何 Load/Refresh 提交都必须等待本提交锁，
// 不会在写盘期间切账号并让旧响应写回。
func (s *AuthStore) commitRefresh(flight *refreshFlight, next *Auth, baseGen uint64, baseAuth *Auth, baseAuthFile, cacheDir, baseElectronBin string) {
	s.commitMu.Lock()
	defer s.commitMu.Unlock()

	s.mu.Lock()
	if s.closed {
		// 所属 Provider 已关闭（退休/退出）：丢弃在途刷新结果，不写缓存也不提交内存。
		s.finishRefreshLocked(flight, nil, &core.Error{Code: core.CodeProviderDisabled, Message: "provider closed"})
		s.mu.Unlock()
		return
	}
	if s.generation != baseGen || !authSubstantivelyEqual(s.cache, baseAuth) || s.authFile != baseAuthFile || s.cacheDir != cacheDir || s.electronBin != baseElectronBin {
		s.finishRefreshLocked(flight, nil, errRefreshCredentialChanged)
		s.mu.Unlock()
		return
	}
	s.mu.Unlock()

	var persistErr error
	if cacheDir != "" {
		if err := writeAuthCache(cacheDir, next); err != nil {
			persistErr = fmt.Errorf("write WorkBuddy auth cache: %w", err)
		}
	}

	s.mu.Lock()
	if s.closed {
		s.finishRefreshLocked(flight, nil, &core.Error{Code: core.CodeProviderDisabled, Message: "provider closed"})
		s.mu.Unlock()
		return
	}
	if s.generation != baseGen || !authSubstantivelyEqual(s.cache, baseAuth) || s.authFile != baseAuthFile || s.cacheDir != cacheDir || s.electronBin != baseElectronBin {
		s.finishRefreshLocked(flight, nil, errRefreshCredentialChanged)
		s.mu.Unlock()
		return
	}
	s.cache = next
	s.generation++
	s.finishRefreshLocked(flight, next, persistErr)
	s.mu.Unlock()
}

func (s *AuthStore) runRefreshFlight(flight *refreshFlight, callerCtx context.Context, auth *Auth, baseGen uint64, baseAuthFile, cacheDir, baseElectronBin, baseURL, appVersion, cliVersion string, client *http.Client, timeout time.Duration) {
	// 共享 flight 不绑定首个调用者的取消/截止时间；使用独立 10s 超时，单个调用者的 ctx 只取消自己的等待。
	// 若 store 已随 Provider 关闭（lifecycleCtx 已取消），可在途刷新随之中断。
	base := context.WithoutCancel(callerCtx)
	if s.lifecycleCtx != nil {
		base = s.lifecycleCtx
	}
	flightCtx, cancel := context.WithTimeout(base, timeout)
	defer cancel()
	next, err := s.performRefresh(flightCtx, auth, client, baseURL, appVersion, cliVersion)
	if err != nil {
		s.mu.Lock()
		s.finishRefreshLocked(flight, nil, err)
		s.mu.Unlock()
		return
	}
	s.commitRefresh(flight, next, baseGen, auth, baseAuthFile, cacheDir, baseElectronBin)
}

// Close 幂等关闭 store：取消在途刷新请求，之后不再接受新的刷新，并拒绝提交在途刷新结果。
// 持有提交锁再置位，保证 Close 返回时不会再有提交线程正在写缓存。
func (s *AuthStore) Close() {
	s.commitMu.Lock()
	s.mu.Lock()
	s.closed = true
	cancel := s.lifecycleCancel
	s.mu.Unlock()
	s.commitMu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (s *AuthStore) isClosed() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.closed
}

// Refresh 用当前 refreshToken 换取新令牌，只写自有 auth-cache，绝不回写桌面端文件。
// 网络/响应校验失败时不更新内存或磁盘缓存；网络成功但缓存写入失败时返回 next 与非 nil 持久化错误，
// 并把新凭据（含可能轮换的 refreshToken）保留在内存供后续使用。若期间 Load 已因切换/轮换凭据
// 递增 generation，则丢弃旧响应并返回明确冲突错误；错误信息不包含 token 或响应正文。
func (s *AuthStore) Refresh(ctx context.Context) (*Auth, error) {
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		s.mu.Lock()
		if s.closed {
			s.mu.Unlock()
			return nil, &core.Error{Code: core.CodeProviderDisabled, Message: "provider closed"}
		}
		if s.refreshFlight != nil {
			flight := s.refreshFlight
			s.mu.Unlock()
			return waitRefreshFlight(ctx, flight)
		}
		if s.cache == nil {
			s.mu.Unlock()
			if _, err := s.Load(ctx); err != nil {
				return nil, err
			}
			continue
		}
		if err := ctx.Err(); err != nil {
			s.mu.Unlock()
			return nil, err
		}
		base := *s.cache
		if base.RefreshToken == "" {
			s.mu.Unlock()
			return nil, errors.New("no WorkBuddy refresh token available; log in to the WorkBuddy desktop app")
		}
		flight := &refreshFlight{done: make(chan struct{})}
		s.refreshFlight = flight
		baseGen := s.generation
		baseAuthFile := s.authFile
		cacheDir := s.cacheDir
		baseElectronBin := s.electronBin
		baseURL := s.baseURL
		appVersion := s.appVersion
		cliVersion := s.cliVersion
		client := s.client
		timeout := s.refreshTimeout
		if timeout <= 0 {
			timeout = defaultRefreshTimeout
		}
		s.mu.Unlock()

		go s.runRefreshFlight(flight, ctx, &base, baseGen, baseAuthFile, cacheDir, baseElectronBin, baseURL, appVersion, cliVersion, client, timeout)
		return waitRefreshFlight(ctx, flight)
	}
}
