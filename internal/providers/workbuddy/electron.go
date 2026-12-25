package workbuddy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const electronScript = `try{process.stdout.write(String(process._linkedBinding('electron_browser_workbuddy_storage').loggerGet()))}catch(e){process.exitCode=3;process.stderr.write(String((e&&e.message)||e))}`

const defaultAtRestTimeout = 20 * time.Second

type atRestFlight struct {
	done chan struct{}
	key  []byte
	err  error
}

// ElectronLocator 定位本机 WorkBuddy Electron 可执行文件，并以 singleflight 在内存缓存 at-rest 密钥。
type ElectronLocator struct {
	mu     sync.Mutex
	key    []byte
	loaded bool
	flight *atRestFlight
	// lifecycleCtx 绑定到 Provider 生命周期；Close 取消它并等待全部在途查询退出。
	lifecycleCtx    context.Context
	lifecycleCancel context.CancelFunc
	closed          bool
	flights         map[*atRestFlight]struct{}
	// explicitPath 只经由 setExplicitPath 修改；变化后递增 configVersion，避免旧查询结果覆盖新配置的 key 缓存。
	explicitPath  string
	configVersion uint64
	// resolvedPath 是最近一次实际成功 resolve 的 Electron 路径（环境变量/配置/自动探测），仅驻留内存。
	resolvedPath string

	// 仅供测试注入；为 nil 时使用真实定位与 Electron 进程。
	locate  func(context.Context) (string, error)
	run     func(context.Context, string) ([]byte, error)
	timeout time.Duration
}

// setExplicitPath 更新 Task 7 配置的 Electron 可执行文件路径，并使已缓存 key 与在途查询失效。
func (l *ElectronLocator) setExplicitPath(path string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.explicitPath == path {
		return
	}
	l.explicitPath = path
	l.configVersion++
	l.resolvedPath = ""
	l.key = nil
	l.loaded = false
	// 保留旧 flight 指针让旧等待者仍能收到结果，但新调用必须按新配置重新查询。
	l.flight = nil
}

func waitAtRestKey(ctx context.Context, flight *atRestFlight) ([]byte, error) {
	select {
	case <-flight.done:
		if flight.err != nil {
			return nil, flight.err
		}
		return append([]byte(nil), flight.key...), nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

var errElectronLocatorClosed = errors.New("WorkBuddy Electron key lookup is closed")

// AtRestKey 返回用于解密凭据的 32 字节 key。并发调用共享一次 Electron 查询；
// 成功结果只保存在内存，失败不缓存以便安装路径修正后可重试。
func (l *ElectronLocator) AtRestKey(ctx context.Context) ([]byte, error) {
	l.mu.Lock()
	if l.closed {
		l.mu.Unlock()
		return nil, errElectronLocatorClosed
	}
	if l.loaded {
		key := append([]byte(nil), l.key...)
		l.mu.Unlock()
		return key, nil
	}
	if err := ctx.Err(); err != nil {
		l.mu.Unlock()
		return nil, err
	}
	if l.lifecycleCtx == nil {
		l.lifecycleCtx, l.lifecycleCancel = context.WithCancel(context.Background())
	}
	lifecycleCtx := l.lifecycleCtx
	if flight := l.flight; flight != nil {
		l.mu.Unlock()
		return waitAtRestKey(ctx, flight)
	}
	explicitPath := l.explicitPath
	locate := l.locate
	// 优先级：CLI/环境 WORKBUDDY_ELECTRON_BIN > electronBin 配置 > 自动探测。
	if envPath := os.Getenv("WORKBUDDY_ELECTRON_BIN"); envPath != "" {
		locate = func(ctx context.Context) (string, error) {
			if err := ctx.Err(); err != nil {
				return "", err
			}
			if !isRegularFile(envPath) {
				return "", fmt.Errorf("WORKBUDDY_ELECTRON_BIN points to %q, which is not a readable regular file; point it at the WorkBuddy desktop executable", envPath)
			}
			return envPath, nil
		}
	} else if explicitPath != "" {
		locate = func(ctx context.Context) (string, error) {
			if err := ctx.Err(); err != nil {
				return "", err
			}
			if !isRegularFile(explicitPath) {
				return "", fmt.Errorf("configured WorkBuddy Electron executable %q is not a readable regular file", explicitPath)
			}
			return explicitPath, nil
		}
	} else if locate == nil {
		locate = findExe
	}
	run := l.run
	if run == nil {
		run = runElectronKey
	}
	timeout := l.timeout
	if timeout <= 0 {
		timeout = defaultAtRestTimeout
	}
	flight := &atRestFlight{done: make(chan struct{})}
	l.flight = flight
	if l.flights == nil {
		l.flights = make(map[*atRestFlight]struct{})
	}
	l.flights[flight] = struct{}{}
	configVersion := l.configVersion
	l.mu.Unlock()

	resolve := func(ctx context.Context) (string, error) {
		path, err := locate(ctx)
		if err == nil && path != "" {
			l.mu.Lock()
			if l.configVersion == configVersion {
				l.resolvedPath = path
			}
			l.mu.Unlock()
		}
		return path, err
	}
	go func() {
		key, err := fetchAtRestKey(lifecycleCtx, resolve, run, timeout)
		l.mu.Lock()
		flight.key, flight.err = key, err
		if l.configVersion == configVersion {
			if err == nil {
				l.key = key
				l.loaded = true
			}
			if l.flight == flight {
				l.flight = nil
			}
		}
		delete(l.flights, flight)
		close(flight.done)
		l.mu.Unlock()
	}()

	return waitAtRestKey(ctx, flight)
}

// Close 取消并等待所有在途 Electron 密钥查询退出；重复调用是幂等的。
func (l *ElectronLocator) Close() {
	l.mu.Lock()
	l.closed = true
	cancel := l.lifecycleCancel
	flights := make([]*atRestFlight, 0, len(l.flights))
	for flight := range l.flights {
		flights = append(flights, flight)
	}
	l.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	for _, flight := range flights {
		<-flight.done
	}
}

// resolvedBinaryPath 返回最近一次实际成功解析到的 Electron 路径；尚未解析时为空。
func (l *ElectronLocator) resolvedBinaryPath() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.resolvedPath
}

func fetchAtRestKey(parent context.Context, locate func(context.Context) (string, error), run func(context.Context, string) ([]byte, error), timeout time.Duration) ([]byte, error) {
	// 查询使用独立超时 context，避免首个调用者取消导致共享结果被永久缓存为失败。
	ctx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()
	exe, err := locate(ctx)
	if err != nil {
		return nil, err
	}
	out, err := run(ctx, exe)
	if err != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return nil, fmt.Errorf("WorkBuddy at-rest key request timed out after %s: %w", timeout, err)
		}
		return nil, err
	}
	return parseAtRestKeyPayload(out)
}

func parseAtRestKeyPayload(out []byte) ([]byte, error) {
	var payload struct {
		Version         int    `json:"version"`
		AtRestSecretKey string `json:"atRestSecretKey"`
	}
	if err := json.Unmarshal(out, &payload); err != nil {
		return nil, fmt.Errorf("parse WorkBuddy at-rest key payload: %w", err)
	}
	if payload.Version != 1 {
		return nil, fmt.Errorf("unsupported WorkBuddy at-rest key payload version %d (expected 1); update model-proxy or WorkBuddy", payload.Version)
	}
	if payload.AtRestSecretKey == "" {
		return nil, errors.New("WorkBuddy at-rest key payload has no atRestSecretKey; update model-proxy or WorkBuddy desktop")
	}
	return deriveKey(payload.AtRestSecretKey)
}

func withElectronRunAsNode(environ []string) []string {
	out := make([]string, 0, len(environ)+1)
	for _, entry := range environ {
		name, _, ok := strings.Cut(entry, "=")
		if ok && strings.EqualFold(name, "ELECTRON_RUN_AS_NODE") {
			continue
		}
		out = append(out, entry)
	}
	return append(out, "ELECTRON_RUN_AS_NODE=1")
}

func newElectronKeyCommand(ctx context.Context, exe string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, exe, "-e", electronScript)
	cmd.Env = withElectronRunAsNode(os.Environ())
	// Electron 二进制在 stdin 是管道时会 EBUSY；nil 让子进程从 null device 读取。
	cmd.Stdin = nil
	return cmd
}

func runElectronKey(ctx context.Context, exe string) ([]byte, error) {
	cmd := newElectronKeyCommand(ctx, exe)
	out, err := cmd.Output()
	if err != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return nil, fmt.Errorf("WorkBuddy at-rest key query timed out: %w", ctx.Err())
		}
		return nil, fmt.Errorf("run WorkBuddy desktop to read the at-rest key: %w; verify WORKBUDDY_ELECTRON_BIN points to a WorkBuddy desktop installation", err)
	}
	return out, nil
}

func isRegularFile(path string) bool {
	st, err := os.Stat(path)
	return err == nil && st.Mode().IsRegular()
}

// findExe 按环境变量优先、平台安装目录其次的顺序定位 Electron 可执行文件。
func findExe(ctx context.Context) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if explicit := os.Getenv("WORKBUDDY_ELECTRON_BIN"); explicit != "" {
		if !isRegularFile(explicit) {
			return "", fmt.Errorf("WORKBUDDY_ELECTRON_BIN points to %q, which is not a readable regular file; point it at the WorkBuddy desktop executable", explicit)
		}
		return explicit, nil
	}
	if p := firstRegularFile(platformElectronExecutables()); p != "" {
		return p, nil
	}
	return "", errors.New("WorkBuddy desktop executable not found; install WorkBuddy desktop or set WORKBUDDY_ELECTRON_BIN to its Electron executable")
}

func firstRegularFile(paths []string) string {
	for _, p := range paths {
		if isRegularFile(p) {
			return p
		}
	}
	return ""
}

func uniqueInstallRoots(roots []string) []string {
	seen := make(map[string]bool, len(roots))
	out := make([]string, 0, len(roots))
	for _, root := range roots {
		root = strings.TrimSpace(root)
		if root == "" {
			continue
		}
		clean := filepath.Clean(root)
		key := strings.ToLower(clean)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, clean)
	}
	return out
}

type electronVersionExecutable struct {
	version string
	path    string
}

// versionedElectronExecutables 找出 versions 下的主程序；staging、非目录与无名目录不参与。
func versionedElectronExecutables(versionsDir string) []electronVersionExecutable {
	entries, err := os.ReadDir(versionsDir)
	if err != nil {
		return nil
	}
	var out []electronVersionExecutable
	for _, entry := range entries {
		if !entry.IsDir() || strings.HasPrefix(entry.Name(), ".") {
			continue
		}
		exe := filepath.Join(versionsDir, entry.Name(), "WorkBuddy-app.exe")
		if st, err := os.Stat(exe); err == nil && st.Mode().IsRegular() {
			out = append(out, electronVersionExecutable{version: entry.Name(), path: exe})
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		return compareVersions(out[i].version, out[j].version) > 0
	})
	return out
}

// electronExecutablesForRoots 将每个安装根内的 versions/<ver>/WorkBuddy-app.exe 排在外层 launcher 之前，
// 且版本目录主程序全局优先于任何安装根的外层 launcher。
func electronExecutablesForRoots(roots []string) []string {
	var versioned []electronVersionExecutable
	var launchers []string
	for _, root := range roots {
		if root == "" {
			continue
		}
		versioned = append(versioned, versionedElectronExecutables(filepath.Join(root, "versions"))...)
		launchers = append(launchers, filepath.Join(root, "WorkBuddy.exe"))
	}
	sort.SliceStable(versioned, func(i, j int) bool {
		return compareVersions(versioned[i].version, versioned[j].version) > 0
	})
	out := make([]string, 0, len(versioned)+len(launchers))
	seen := make(map[string]bool, len(versioned)+len(launchers))
	add := func(p string) {
		if p == "" || seen[p] {
			return
		}
		seen[p] = true
		out = append(out, p)
	}
	for _, v := range versioned {
		add(v.path)
	}
	for _, launcher := range launchers {
		add(launcher)
	}
	return out
}

func findElectronExecutableInRoots(roots []string) string {
	return firstRegularFile(electronExecutablesForRoots(roots))
}

func versionNumbers(v string) []int {
	var parts []int
	for _, field := range strings.FieldsFunc(v, func(r rune) bool { return r < '0' || r > '9' }) {
		n, err := strconv.Atoi(field)
		if err == nil {
			parts = append(parts, n)
		}
	}
	return parts
}

func compareVersions(a, b string) int {
	ap, bp := versionNumbers(a), versionNumbers(b)
	for i := 0; i < len(ap) && i < len(bp); i++ {
		if ap[i] != bp[i] {
			if ap[i] < bp[i] {
				return -1
			}
			return 1
		}
	}
	if len(ap) != len(bp) {
		if len(ap) < len(bp) {
			return -1
		}
		return 1
	}
	return strings.Compare(a, b)
}

func registryProgramPath(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if strings.HasPrefix(s, "\"") {
		if i := strings.IndexByte(s[1:], '"'); i >= 0 {
			return strings.TrimSpace(s[1 : i+2])
		}
		return strings.TrimSpace(s[1:])
	}
	lower := strings.ToLower(s)
	for _, ext := range []string{".exe", ".ico"} {
		if i := strings.Index(lower, ext); i >= 0 {
			return strings.TrimSpace(s[:i+len(ext)])
		}
	}
	if i := strings.IndexByte(s, ','); i >= 0 {
		s = s[:i]
	}
	if i := strings.IndexAny(s, " \t"); i >= 0 {
		s = s[:i]
	}
	return strings.TrimSpace(s)
}

func registryInstallRoot(executable string) string {
	p := strings.TrimSpace(executable)
	if p == "" {
		return ""
	}
	if st, err := os.Stat(p); err == nil && st.IsDir() {
		return filepath.Clean(p)
	}
	return filepath.Dir(filepath.Clean(p))
}

// installRootsFromRegistryValues 从卸载登记的 DisplayIcon/UninstallString/InstallLocation 推导安装根。
func installRootsFromRegistryValues(displayIcon, uninstallString, installLocation string) []string {
	var roots []string
	for _, raw := range []string{displayIcon, uninstallString} {
		p := registryProgramPath(raw)
		if p == "" {
			continue
		}
		if strings.EqualFold(filepath.Base(p), "msiexec.exe") {
			continue
		}
		roots = append(roots, registryInstallRoot(p))
	}
	if loc := strings.TrimSpace(installLocation); loc != "" {
		roots = append(roots, filepath.Clean(loc))
	}
	return uniqueInstallRoots(roots)
}

// candidateExePaths 是计划接口保留的候选视图：环境变量显式路径在前，随后是平台自动探测结果。
func candidateExePaths() []string {
	var out []string
	if v := os.Getenv("WORKBUDDY_ELECTRON_BIN"); v != "" {
		out = append(out, v)
	}
	return append(out, platformElectronExecutables()...)
}

func platformElectronExecutables() []string {
	switch runtime.GOOS {
	case "windows":
		var roots []string
		if local := os.Getenv("LOCALAPPDATA"); local != "" {
			roots = append(roots, filepath.Join(local, "Programs", "WorkBuddy"))
		}
		if pf := os.Getenv("ProgramFiles"); pf != "" {
			roots = append(roots, filepath.Join(pf, "WorkBuddy"))
		}
		if pf86 := os.Getenv("ProgramFiles(x86)"); pf86 != "" {
			roots = append(roots, filepath.Join(pf86, "WorkBuddy"))
		}
		roots = append(roots, registryElectronRoots()...)
		roots = append(roots, runningElectronRoots()...)
		return electronExecutablesForRoots(uniqueInstallRoots(roots))
	case "darwin":
		return []string{"/Applications/WorkBuddy.app/Contents/MacOS/Electron"}
	default:
		return nil
	}
}
