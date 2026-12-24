// Command verify runs offline contract checks, real-host GUI checks and
// isolated installer acceptance checks for AIgentum Terminal.
package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	exitPass       = 0
	exitFail       = 1
	exitUsage      = 2
	exitUnverified = 77 // 缺依赖、无图形会话或本次范围未跑平台
)

const (
	statusPassed  = "passed"
	statusFailed  = "failed"
	statusEnvMiss = "env_missing"
	statusNotRun  = "not_run"
)

type options struct {
	offline             bool
	host                bool
	installers          bool
	currentPlatformOnly bool
	shell               string
	wezterm             string
	weztermCLI          string
	bash                string
	zsh                 string
	baseConfig          string
	out                 string
	distDir             string
	keepArtifacts       bool
}

type CaseResult struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Status    string `json:"status"` // passed, failed, env_missing, not_run
	Detail    string `json:"detail,omitempty"`
	ElapsedMS int64  `json:"elapsed_ms"`
}

type PlatformResult struct {
	Platform     string           `json:"platform"` // windows-git-bash, linux-bash, linux-zsh
	Status       string           `json:"status"`   // passed, failed, env_missing, not_run
	Reason       string           `json:"reason,omitempty"`
	ShellVersion string           `json:"shell_version,omitempty"`
	HostVersion  string           `json:"host_version,omitempty"`
	Cases        []CaseResult     `json:"cases,omitempty"`
	TimingsMS    map[string]int64 `json:"timings_ms,omitempty"`
}

type Report struct {
	Mode           string            `json:"mode"`
	Scope          string            `json:"scope"`
	StartedAt      string            `json:"started_at"`
	FinishedAt     string            `json:"finished_at"`
	OK             bool              `json:"ok"`
	ExitCode       int               `json:"exit_code"`
	ExitMeaning    string            `json:"exit_meaning"`
	OS             string            `json:"os"`
	Arch           string            `json:"arch"`
	GoVersion      string            `json:"go_version"`
	HostVersions   map[string]string `json:"host_versions,omitempty"`
	ShellVersions  map[string]string `json:"shell_versions,omitempty"`
	Cases          []CaseResult      `json:"cases,omitempty"`
	Platforms      []PlatformResult  `json:"platforms,omitempty"`
	MissingDeps    []string          `json:"missing_deps,omitempty"`
	NoGraphics     []string          `json:"no_graphics,omitempty"`
	UnrunPlatforms []string          `json:"unrun_platforms,omitempty"`
	ManualReview   []string          `json:"manual_review_items"`
	TimingsMS      map[string]int64  `json:"timings_ms,omitempty"`
	ReportPath     string            `json:"report_path,omitempty"`
	FailureBundle  string            `json:"failure_bundle,omitempty"`
	Notes          []string          `json:"notes,omitempty"`
}

type modeOutcome struct {
	report  Report
	samples map[string][]byte // 失败时写入脱敏样例（写入前统一经 sanitizeSample）
}

func (r *Report) addCase(id, name, status, detail string, start time.Time) {
	r.Cases = append(r.Cases, CaseResult{
		ID: id, Name: name, Status: status, Detail: detail,
		ElapsedMS: time.Since(start).Milliseconds(),
	})
}

func computeExitCode(r *Report, unrunBlocking bool) int {
	for _, c := range r.Cases {
		if c.Status == statusFailed {
			return exitFail
		}
	}
	for _, p := range r.Platforms {
		if p.Status == statusFailed {
			return exitFail
		}
	}
	if len(r.MissingDeps) > 0 || len(r.NoGraphics) > 0 || unrunBlocking {
		return exitUnverified
	}
	return exitPass
}

func exitMeaning(code int) string {
	switch code {
	case exitPass:
		return "本次范围内检查全部通过（未跑平台与人工复核项单独列出，不计为通过）"
	case exitFail:
		return "存在真实失败用例（见 status=failed 的用例与 failure_bundle）"
	case exitUnverified:
		return "缺依赖、无图形会话或存在未跑平台（见 missing_deps / no_graphics / unrun_platforms）"
	default:
		return "参数或内部错误"
	}
}

func baseReport(mode, scope string) Report {
	return Report{
		Mode:      mode,
		Scope:     scope,
		StartedAt: time.Now().UTC().Format(time.RFC3339Nano),
		OS:        runtime.GOOS,
		Arch:      runtime.GOARCH,
		GoVersion: runtime.Version(),
	}
}

type envGuard struct {
	saved map[string]*string
}

func pushEnv(sets map[string]string, unsets ...string) *envGuard {
	g := &envGuard{saved: map[string]*string{}}
	record := func(k string) {
		if _, ok := g.saved[k]; ok {
			return
		}
		if v, ok := os.LookupEnv(k); ok {
			vv := v
			g.saved[k] = &vv
		} else {
			g.saved[k] = nil
		}
	}
	for _, k := range unsets {
		record(k)
		os.Unsetenv(k)
	}
	for k, v := range sets {
		record(k)
		os.Setenv(k, v)
	}
	return g
}

func (g *envGuard) restore() {
	if g == nil {
		return
	}
	for k, v := range g.saved {
		if v == nil {
			os.Unsetenv(k)
		} else {
			os.Setenv(k, *v)
		}
	}
}

func isolateHomeEnv(homeRoot string) (map[string]string, []string) {
	sets := map[string]string{
		"HOME":                   filepath.Join(homeRoot, "home"),
		"USERPROFILE":            filepath.Join(homeRoot, "home"),
		"APPDATA":                filepath.Join(homeRoot, "appdata"),
		"LOCALAPPDATA":           filepath.Join(homeRoot, "localappdata"),
		"XDG_CONFIG_HOME":        filepath.Join(homeRoot, "xdg_config"),
		"XDG_DATA_HOME":          filepath.Join(homeRoot, "xdg_data"),
		"XDG_CACHE_HOME":         filepath.Join(homeRoot, "xdg_cache"),
		"AIGENTUM_TERMINAL_HOME": filepath.Join(homeRoot, "app_home"),
	}
	unsets := []string{
		"AIGENTUM_TERMINAL_CONFIG", "AIGENTUM_SHELL_PATH", "AIGENTUM_SHELL_KIND",
		"AIGENTUM_BRIDGE_DIR", "AIGENTUM_INSTANCE_ID", "AIGENTUM_SESSION", "AIGENTUM_PANE_ID",
		"AIGENTUM_ASSETS_DIR", "AIGENTUM_AG_BIN", "AIGENTUM_CAPTURE_TIMEOUT_MS",
		"AIGENTUM_COLS", "AIGENTUM_ROWS", "AIGENTUM_PANE", "ZDOTDIR",
	}
	for _, p := range sets {
		os.MkdirAll(p, 0700)
	}
	return sets, unsets
}

type loopbackRT struct {
	base    http.RoundTripper
	mu      sync.Mutex
	blocked []string
}

func (l *loopbackRT) RoundTrip(req *http.Request) (*http.Response, error) {
	h := req.URL.Hostname()
	if h != "127.0.0.1" && h != "::1" {
		l.mu.Lock()
		l.blocked = append(l.blocked, req.URL.Redacted())
		l.mu.Unlock()
		return nil, fmt.Errorf("离线验收禁止外部请求，已立即拦截: %s", req.URL.Redacted())
	}
	l.mu.Lock()
	base := l.base
	if base == nil {
		base = &http.Transport{Proxy: nil}
		l.base = base
	}
	l.mu.Unlock()
	return base.RoundTrip(req)
}

func (l *loopbackRT) blockedList() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string(nil), l.blocked...)
}

func (l *loopbackRT) closeIdle() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if t, ok := l.base.(*http.Transport); ok && t != nil {
		t.CloseIdleConnections()
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func findTermDir() (string, error) {
	try := func(start string) string {
		dir := start
		for i := 0; i < 6; i++ {
			gm := filepath.Join(dir, "go.mod")
			if b, err := os.ReadFile(gm); err == nil && strings.Contains(string(b), "module aigentum/terminal") {
				if fi, err := os.Stat(filepath.Join(dir, "cmd", "ag")); err == nil && fi.IsDir() {
					return dir
				}
			}
			parent := filepath.Dir(dir)
			if parent == dir {
				break
			}
			dir = parent
		}
		return ""
	}
	if wd, err := os.Getwd(); err == nil {
		if d := try(wd); d != "" {
			return d, nil
		}
	}
	if exe, err := os.Executable(); err == nil {
		if d := try(filepath.Dir(exe)); d != "" {
			return d, nil
		}
	}
	return "", errors.New("无法定位 terminal 模块目录（请在 terminal/ 下运行 go run ./scripts/verify）")
}

func examplesDirFor(termDir string) string {
	return filepath.Join(filepath.Dir(termDir), "docs", "terminal", "examples")
}

func buildAgBinary(ctx context.Context, termDir, destDir string) (string, error) {
	if err := os.MkdirAll(destDir, 0700); err != nil {
		return "", err
	}
	name := "ag"
	if runtime.GOOS == "windows" {
		name = "ag.exe"
	}
	out := filepath.Join(destDir, name)
	args := []string{"build"}
	if runtime.GOOS == "windows" {
		// 与安装包一致：Windows 用 GUI 子系统，直接打开 ag.exe 不再闪出控制台窗口。
		args = append(args, "-ldflags", "-H=windowsgui")
	}
	args = append(args, "-o", out, "./cmd/ag")
	cmd := exec.CommandContext(ctx, "go", args...)
	cmd.Dir = termDir
	env := append([]string{}, os.Environ()...)
	env = setEnvList(env, "GOTOOLCHAIN", "local")
	cmd.Env = env
	b, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("go build ./cmd/ag 失败: %v\n%s", err, tailStr(string(b), 4000))
	}
	return out, nil
}

func setEnvList(env []string, key, val string) []string {
	up := strings.ToUpper(key)
	out := make([]string, 0, len(env)+1)
	for _, kv := range env {
		k := kv
		if i := strings.IndexByte(kv, '='); i >= 0 {
			k = kv[:i]
		}
		if strings.ToUpper(k) == up {
			continue
		}
		out = append(out, kv)
	}
	return append(out, key+"="+val)
}

func locateBashExecutable() string {
	if runtime.GOOS == "windows" {
		for _, p := range []string{`C:\Program Files\Git\bin\bash.exe`, `C:\Program Files (x86)\Git\bin\bash.exe`} {
			if fi, err := os.Stat(p); err == nil && !fi.IsDir() {
				return p
			}
		}
		for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
			if dir == "" {
				continue
			}
			l := strings.ToLower(dir)
			if strings.Contains(l, "system32") || strings.Contains(l, "windowsapps") {
				continue
			}
			p := filepath.Join(dir, "bash.exe")
			if fi, err := os.Stat(p); err == nil && !fi.IsDir() {
				return p
			}
		}
		return ""
	}
	p, _ := exec.LookPath("bash")
	return p
}

func locateZshExecutable() string {
	p, _ := exec.LookPath("zsh")
	return p
}

func binaryVersion(ctx context.Context, path string, args ...string) string {
	if path == "" {
		return ""
	}
	c, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	cmd := exec.CommandContext(c, path, args...)
	b, err := cmd.CombinedOutput()
	s := strings.TrimSpace(string(b))
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = strings.TrimSpace(s[:i])
	}
	if err != nil && s == "" {
		return "version-check-failed: " + err.Error()
	}
	return s
}

func copyDirTree(src, dst string) error {
	return filepath.WalkDir(src, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, p)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0700)
		}
		if !d.Type().IsRegular() {
			return nil
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(target), 0700); err != nil {
			return err
		}
		return os.WriteFile(target, b, 0600)
	})
}

func writeJSONFile(path string, v any) error {
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return err
	}
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(b, '\n'), 0644)
}

func sha256Hex(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

func sha256File(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func tailStr(s string, max int) string {
	if len(s) <= max {
		return s
	}
	s = s[len(s)-max:]
	for len(s) > 0 && (s[0]&0xC0) == 0x80 {
		s = s[1:]
	}
	return "…" + s
}

func sanitizeSample(data []byte, replacements map[string]string) []byte {
	s := string(data)
	// 先替换更长路径，避免子串先命中留下半截路径。
	keys := make([]string, 0, len(replacements))
	for k := range replacements {
		if k != "" {
			keys = append(keys, k)
		}
	}
	sort.Slice(keys, func(i, j int) bool { return len(keys[i]) > len(keys[j]) })
	for _, k := range keys {
		s = strings.ReplaceAll(s, k, replacements[k])
		s = strings.ReplaceAll(s, filepath.ToSlash(k), replacements[k])
	}
	s = strings.ReplaceAll(s, "fake-key-123", "[已脱敏密钥]")
	s = strings.ReplaceAll(s, "supersecret123456", "[已脱敏密钥]")
	return []byte(s)
}

func buildCountingShell(ctx context.Context, scratchDir string) (string, error) {
	srcDir := filepath.Join(scratchDir, "countshell-src")
	if err := os.MkdirAll(srcDir, 0700); err != nil {
		return "", err
	}
	src := `package main

import (
	"fmt"
	"os"
	"os/exec"
)

func main() {
	if cf := os.Getenv("VERIFY_COUNT_FILE"); cf != "" {
		if f, err := os.OpenFile(cf, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600); err == nil {
			fmt.Fprintln(f, os.Getpid())
			f.Close()
		}
	}
	realShell := os.Getenv("VERIFY_REAL_SHELL")
	if realShell == "" {
		realShell = "bash"
	}
	cmd := exec.Command(realShell, os.Args[1:]...)
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	cmd.Env = os.Environ()
	if err := cmd.Run(); err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			os.Exit(ee.ExitCode())
		}
		os.Exit(1)
	}
}
`
	if err := os.WriteFile(filepath.Join(srcDir, "main.go"), []byte(src), 0600); err != nil {
		return "", err
	}
	if err := os.WriteFile(filepath.Join(srcDir, "go.mod"), []byte("module verifytmp\n\ngo 1.26\n"), 0600); err != nil {
		return "", err
	}
	out := filepath.Join(scratchDir, "countshell")
	if runtime.GOOS == "windows" {
		out += ".exe"
	}
	cmd := exec.CommandContext(ctx, "go", "build", "-o", out, ".")
	cmd.Dir = srcDir
	cmd.Env = setEnvList(setEnvList(os.Environ(), "GOTOOLCHAIN", "local"), "GOPROXY", "off")
	if b, err := cmd.CombinedOutput(); err != nil {
		return "", fmt.Errorf("构建子进程计数包装器失败: %v\n%s", err, string(b))
	}
	return out, nil
}

func countLogLines(path string) int {
	b, err := os.ReadFile(path)
	if err != nil {
		return 0
	}
	n := 0
	for _, line := range bytes.Split(b, []byte{'\n'}) {
		if len(bytes.TrimSpace(line)) > 0 {
			n++
		}
	}
	return n
}

func unrunBlocks(opts options) bool {
	return !opts.currentPlatformOnly && opts.shell == ""
}

func runAll(opts options) int {
	termDir, err := findTermDir()
	if err != nil {
		fmt.Fprintln(os.Stderr, "verify:", err)
		return exitUsage
	}
	outDir := opts.out
	if outDir == "" {
		outDir = filepath.Join(termDir, "build", "verify")
	}
	if abs, err := filepath.Abs(outDir); err == nil {
		outDir = abs
	}
	if err := os.MkdirAll(outDir, 0755); err != nil {
		fmt.Fprintln(os.Stderr, "verify: 创建输出目录失败:", err)
		return exitFail
	}

	scratch, err := os.MkdirTemp("", "ag-verify-")
	if err != nil {
		fmt.Fprintln(os.Stderr, "verify: 创建临时目录失败:", err)
		return exitFail
	}
	cleanupScratch := func() {
		if opts.keepArtifacts {
			fmt.Fprintf(os.Stderr, "[verify] --keep-artifacts 保留临时目录: %s\n", scratch)
			return
		}
		os.RemoveAll(scratch)
	}
	defer cleanupScratch()

	ctx := context.Background()
	finalExit := exitPass
	var outcomes []modeOutcome
	runOne := func(name string, fn func(context.Context, options, string, string) modeOutcome) {
		os.MkdirAll(filepath.Join(scratch, name), 0700)
		oc := fn(ctx, opts, termDir, filepath.Join(scratch, name))
		oc.report.FinishedAt = time.Now().UTC().Format(time.RFC3339Nano)
		reportFile := filepath.Join(outDir, name+"-report.json")
		if name == "host" && opts.shell != "" {
			reportFile = filepath.Join(outDir, "host-"+opts.shell+"-report.json")
		}
		oc.report.ReportPath = reportFile
		if oc.report.ExitCode == exitFail {
			stamp := time.Now().Format("20060102-150405")
			bundle := filepath.Join(outDir, "failures", fmt.Sprintf("%s-%s", name, stamp))
			if err := os.MkdirAll(filepath.Join(bundle, "samples"), 0755); err == nil {
				os.WriteFile(filepath.Join(bundle, "report.json"), mustJSONIndent(oc.report), 0644)
				rerun := buildRerunCommand(opts, name)
				os.WriteFile(filepath.Join(bundle, "RERUN.txt"), []byte(rerun+"\n"), 0644)
				reps := map[string]string{scratch: "<VERIFY_TMP>"}
				if home, herr := os.UserHomeDir(); herr == nil {
					reps[home] = "<USER_HOME>"
				}
				for fn, data := range oc.samples {
					cleanName := filepath.Base(fn)
					os.WriteFile(filepath.Join(bundle, "samples", cleanName), sanitizeSample(data, reps), 0644)
				}
				oc.report.FailureBundle = bundle
				os.WriteFile(filepath.Join(bundle, "report.json"), mustJSONIndent(oc.report), 0644)
			}
		}
		if err := writeJSONFile(reportFile, oc.report); err != nil {
			fmt.Fprintln(os.Stderr, "[verify] 写入报告失败:", err)
		}
		fmt.Printf("[verify] %s: exit=%d (%s)\n  报告: %s\n", name, oc.report.ExitCode, oc.report.ExitMeaning, reportFile)
		for _, c := range oc.report.Cases {
			if c.Status == statusFailed {
				fmt.Printf("  [FAIL] %s %s: %s\n", c.ID, c.Name, tailStr(c.Detail, 500))
			}
		}
		for _, p := range oc.report.Platforms {
			fmt.Printf("  平台 %-18s %s %s\n", p.Platform, p.Status, tailStr(p.Reason, 240))
		}
		outcomes = append(outcomes, oc)
		if oc.report.ExitCode == exitFail {
			finalExit = exitFail
		} else if oc.report.ExitCode == exitUnverified && finalExit == exitPass {
			finalExit = exitUnverified
		}
	}

	if opts.offline {
		runOne("offline", runOffline)
	}
	if opts.host {
		runOne("host", runHost)
	}
	if opts.installers {
		runOne("installers", runInstallers)
	}

	for _, oc := range outcomes {
		if len(oc.report.UnrunPlatforms) > 0 {
			fmt.Printf("[verify] %s 未跑平台（单列，不计为通过）: %s\n", oc.report.Mode, strings.Join(oc.report.UnrunPlatforms, "; "))
		}
		if len(oc.report.ManualReview) > 0 {
			fmt.Printf("[verify] %s 人工复核项（不计为通过）: %s\n", oc.report.Mode, strings.Join(oc.report.ManualReview, "; "))
		}
	}
	return finalExit
}

func mustJSONIndent(v any) []byte {
	b, _ := json.MarshalIndent(v, "", "  ")
	return append(b, '\n')
}

func buildRerunCommand(opts options, modeName string) string {
	parts := []string{"go", "run", "./scripts/verify"}
	switch modeName {
	case "offline":
		parts = append(parts, "--offline")
	case "host":
		parts = append(parts, "--host")
	case "installers":
		parts = append(parts, "--installers")
	}
	if opts.currentPlatformOnly {
		parts = append(parts, "--current-platform-only")
	}
	if opts.shell != "" {
		parts = append(parts, "--shell", opts.shell)
	}
	if opts.wezterm != "" {
		parts = append(parts, "--wezterm", opts.wezterm)
	}
	if opts.weztermCLI != "" {
		parts = append(parts, "--wezterm-cli", opts.weztermCLI)
	}
	if opts.bash != "" {
		parts = append(parts, "--bash", opts.bash)
	}
	if opts.zsh != "" {
		parts = append(parts, "--zsh", opts.zsh)
	}
	parts = append(parts, "--out", opts.out)
	var quoted []string
	for _, p := range parts {
		if strings.ContainsAny(p, " \t") {
			quoted = append(quoted, `"`+p+`"`)
		} else {
			quoted = append(quoted, p)
		}
	}
	return "# 工作目录: terminal/\n" + strings.Join(quoted, " ")
}

func main() {
	var opts options
	flag.BoolVar(&opts.offline, "offline", false, "离线契约验证（可控宿主适配器 + 回环假服务，不代表 GUI 通过）")
	flag.BoolVar(&opts.host, "host", false, "真实 WezTerm + 真实 Shell 宿主验证")
	flag.BoolVar(&opts.installers, "installers", false, "安装包隔离验收（A19，--sim-root 严格隔离）")
	flag.BoolVar(&opts.currentPlatformOnly, "current-platform-only", false, "只要求当前平台范围内项目通过；未跑其他平台仍单列但不阻塞退出码 0")
	flag.StringVar(&opts.shell, "shell", "", "仅验证指定 Shell（bash 或 zsh）")
	flag.StringVar(&opts.wezterm, "wezterm", "", "wezterm-gui 可执行文件路径（或设置 AIGENTUM_WEZTERM）")
	flag.StringVar(&opts.weztermCLI, "wezterm-cli", "", "wezterm CLI 可执行文件路径")
	flag.StringVar(&opts.bash, "bash", "", "Bash 可执行文件路径（或环境变量 AIGENTUM_HOST_BASH）")
	flag.StringVar(&opts.zsh, "zsh", "", "Zsh 可执行文件路径（或环境变量 AIGENTUM_HOST_ZSH）")
	flag.StringVar(&opts.baseConfig, "config", "", "基础配置 JSON 模板路径（默认读取 docs/terminal/examples/config.json 并改写）")
	flag.StringVar(&opts.out, "out", "", "报告输出目录（默认 terminal/build/verify）")
	flag.StringVar(&opts.distDir, "dist-dir", "", "安装包所在目录（默认 terminal/dist）")
	flag.BoolVar(&opts.keepArtifacts, "keep-artifacts", false, "保留临时工作目录便于调试")
	flag.Parse()

	if opts.shell != "" && opts.shell != "bash" && opts.shell != "zsh" {
		fmt.Fprintln(os.Stderr, "verify: --shell 只支持 bash 或 zsh")
		os.Exit(exitUsage)
	}
	if !opts.offline && !opts.host && !opts.installers {
		flag.Usage()
		os.Exit(exitUsage)
	}
	os.Exit(runAll(opts))
}
