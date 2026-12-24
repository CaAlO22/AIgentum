package host

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"aigentum/terminal/internal/config"
)

// DefaultWindowClass 是 AIgentum 终端窗口的 Win32 窗口类名，独立于 WezTerm 的
// org.wezfurlong.wezterm，避免系统把本终端窗口当成 WezTerm。
const DefaultWindowClass = "AIgentum.Terminal"

type LaunchOptions struct {
	ConfigPath    string // 显式 --config（为空用默认解析）
	CWD           string // 工作目录；为空用当前目录（Desktop 模式默认主目录）
	CWDExplicit   bool   // true 表示用户显式 --cwd（不存在时报错）
	ShellOverride string // --shell
	AgBin         string // ag 可执行文件路径；默认 os.Executable()
	Desktop       bool   // 桌面入口（工作目录默认主目录）
	Wait          bool   // 等待窗口进程退出（--wait）
	WindowClass   string
	ExtraEnv      map[string]string
	TestHarness   string   // 测试驱动 Lua 路径（仅验收使用）
	HarnessConfig string   // 传给 harness 的配置 JSON 字符串
	CommandPrefix []string // 可选：测试包装器（仅验收使用）
}

type LaunchResult struct {
	InstanceID  string      `json:"instance_id"`
	PID         int         `json:"pid"`
	InstanceDir string      `json:"instance_dir"`
	BridgeDir   string      `json:"bridge_dir"`
	AssetsDir   string      `json:"assets_dir"`
	Settings    string      `json:"settings_path"`
	Host        WezTermInfo `json:"host"`
	Shell       ShellInfo   `json:"shell"`
	cmd         *exec.Cmd
}

type settingsJSON struct {
	InstanceID     string            `json:"instance_id"`
	BridgeDir      string            `json:"bridge_dir"`
	ConfigPath     string            `json:"config_path"`
	DefaultProg    []string          `json:"default_prog"`
	ShellKind      string            `json:"shell_kind"`
	ShellPath      string            `json:"shell_path"`
	ShellSupported bool              `json:"shell_supported"`
	CWD            string            `json:"cwd"`
	Appearance     config.Appearance `json:"appearance"`
	Env            map[string]string `json:"env"`
	TestHarness    string            `json:"test_harness,omitempty"`
	HarnessConfig  string            `json:"harness_config,omitempty"`
}

func newInstanceID() (string, error) {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return "inst" + hex.EncodeToString(b[:]), nil
}

func resolveConfigExplicit(p string) string {
	if p != "" {
		return p
	}
	return os.Getenv("AIGENTUM_TERMINAL_CONFIG")
}

// Launch 准备实例并启动原版 WezTerm 窗口。非 Wait 模式下调用方可立即退出，资源目录保留。
func Launch(opts LaunchOptions) (*LaunchResult, error) {
	cr := config.Load(resolveConfigExplicit(opts.ConfigPath))
	cfg := cr.Config

	wez := DetectWezTerm(cfg.Host.WezTerm, cfg.Host.WezTerm != "")
	if !wez.Found {
		return nil, errors.New(wez.Error)
	}
	sh := DetectShell(cfg.Host.Shell, opts.ShellOverride)
	if !sh.Found {
		return nil, errors.New(sh.Error)
	}

	cwd := opts.CWD
	if cwd == "" {
		if opts.Desktop {
			cwd, _ = os.UserHomeDir()
		} else {
			cwd, _ = os.Getwd()
			// Win+R（运行）启动程序时默认 cwd 是 C:\Windows\System32；零参数 ag 应像正常终端一样落在用户主目录。
			if runtime.GOOS == "windows" && !opts.CWDExplicit && isSystem32Dir(cwd) {
				if home, herr := os.UserHomeDir(); herr == nil && home != "" {
					cwd = home
				}
			}
		}
	}
	absCWD, err := filepath.Abs(cwd)
	if err != nil {
		return nil, fmt.Errorf("启动目录无效：%w", err)
	}
	if fi, err := os.Stat(absCWD); err != nil || !fi.IsDir() {
		if opts.CWDExplicit || opts.CWD != "" {
			return nil, fmt.Errorf("启动目录不存在或不是目录：%s", absCWD)
		}
		home, herr := os.UserHomeDir()
		if herr != nil || home == "" {
			return nil, fmt.Errorf("无法确定可用启动目录")
		}
		absCWD = home
	}

	assetDir, err := MaterializeAssets()
	if err != nil {
		return nil, fmt.Errorf("物化终端资源失败：%w", err)
	}
	agBin := opts.AgBin
	if agBin == "" {
		agBin, err = os.Executable()
		if err != nil {
			return nil, err
		}
	}
	if real, err := filepath.EvalSymlinks(agBin); err == nil {
		agBin = real
	}
	agBinAbs, err := filepath.Abs(agBin)
	if err != nil {
		return nil, err
	}

	instID, err := newInstanceID()
	if err != nil {
		return nil, err
	}
	instDir := filepath.Join(config.DataHome(), "instances", instID)
	bridgeDir := filepath.Join(instDir, "bridge")
	if err := os.MkdirAll(bridgeDir, 0700); err != nil {
		return nil, err
	}
	pruneStaleInstances(filepath.Dir(instDir), instDir)
	keepOnError := false
	defer func() {
		if !keepOnError {
			os.RemoveAll(instDir)
		}
	}()

	assetSlash := filepath.ToSlash(assetDir)
	var defaultProg []string
	env := map[string]string{
		"AIGENTUM_ASSETS_DIR":      assetSlash,
		"AIGENTUM_BRIDGE_DIR":      filepath.ToSlash(bridgeDir),
		"AIGENTUM_INSTANCE_ID":     instID,
		"AIGENTUM_AG_BIN":          filepath.ToSlash(agBinAbs),
		"AIGENTUM_TERMINAL_CONFIG": cr.Path,
		"AIGENTUM_SHELL_PATH":      sh.Path,
		"AIGENTUM_SHELL_KIND":      sh.Kind,
	}
	// Git Bash 的 \h 在中文 Windows 主机名下输出 ANSI(GBK) 原始字节，UTF-8 终端会显示为乱码；
	// 这里通过宽字符 API（os.Hostname）把正确 UTF-8 主机名传入会话，由 ag.bash 替换 PS1 中的 \h。
	if hostName, herr := os.Hostname(); herr == nil && hostName != "" {
		env["AG_HOSTNAME_UTF8"] = strings.ToValidUTF8(hostName, "")
	}
	home, _ := os.UserHomeDir()
	origZdot := home
	if z := strings.TrimSpace(os.Getenv("ZDOTDIR")); z != "" {
		origZdot = z
	}
	if sh.Kind == "bash" {
		defaultProg = []string{sh.Path, "--rcfile", assetSlash + "/shell/ag.bashrc", "-i"}
	} else if sh.Kind == "zsh" {
		defaultProg = []string{sh.Path, "-i"}
		zdotDir := filepath.Join(instDir, "zdot")
		if err := os.MkdirAll(zdotDir, 0700); err != nil {
			return nil, err
		}
		zshenv, err := os.ReadFile(filepath.Join(assetDir, "zdot", "zshenv"))
		if err != nil {
			return nil, err
		}
		zshrc, err := os.ReadFile(filepath.Join(assetDir, "zdot", "zshrc"))
		if err != nil {
			return nil, err
		}
		if err := writeFileAtomic(filepath.Join(zdotDir, ".zshenv"), zshenv, 0600); err != nil {
			return nil, err
		}
		if err := writeFileAtomic(filepath.Join(zdotDir, ".zshrc"), zshrc, 0600); err != nil {
			return nil, err
		}
		env["ZDOTDIR"] = zdotDir
		env["AIGENTUM_ORIG_ZDOTDIR"] = origZdot
		env["AIGENTUM_ZDOT_WRAPPER"] = filepath.ToSlash(zdotDir)
	} else {
		defaultProg = []string{sh.Path}
	}

	for k, v := range opts.ExtraEnv {
		env[k] = v
	}

	// 初始强调色与主题预设保持一致，之后由 Lua 热重载同步更新。
	presetAccent := "#7dcfff"
	if cfg.Appearance.Scheme == "light" {
		presetAccent = "#1f6feb"
	}
	if cfg.Appearance.Colors.Accent != "" {
		presetAccent = cfg.Appearance.Colors.Accent
	}
	if err := os.WriteFile(filepath.Join(bridgeDir, "accent"), []byte(presetAccent), 0600); err != nil {
		return nil, err
	}
	env["AG_ACCENT"] = presetAccent

	sj := settingsJSON{
		InstanceID: instID, BridgeDir: filepath.ToSlash(bridgeDir), ConfigPath: cr.Path,
		DefaultProg: defaultProg, ShellKind: sh.Kind, ShellPath: sh.Path,
		ShellSupported: sh.Supported, CWD: absCWD, Appearance: cfg.Appearance,
		Env: env, TestHarness: opts.TestHarness, HarnessConfig: opts.HarnessConfig,
	}
	settingsPath := filepath.Join(instDir, "settings.json")
	sjData, err := json.MarshalIndent(sj, "", "  ")
	if err != nil {
		return nil, err
	}
	if err := writeFileAtomic(settingsPath, sjData, 0600); err != nil {
		return nil, err
	}

	windowClass := opts.WindowClass
	if windowClass == "" {
		windowClass = DefaultWindowClass
	}
	args := []string{"--config-file", filepath.Join(assetDir, "lua", "app.lua"), "start", "--class", windowClass}
	args = append(args, "--always-new-process", "--workspace", "aigentum-"+instID, "--cwd", absCWD)

	cmdName := wez.GUI
	cmdArgs := args
	if opts.CommandPrefix != nil {
		cmdName = opts.CommandPrefix[0]
		cmdArgs = append(append([]string{}, opts.CommandPrefix[1:]...), args...)
	}
	cmd := exec.Command(cmdName, cmdArgs...)
	cmd.Dir = absCWD
	// Resolve once through LookPath (reject current-directory executables).
	ffmpeg, _ := config.FindFFmpeg()
	cmd.Env = buildChildEnv(opts.ExtraEnv, map[string]string{"AIGENTUM_INSTANCE_SETTINGS": settingsPath, "AIGENTUM_VIDEO_FFMPEG": ffmpeg})
	applyLaunchSysProc(cmd, opts.Wait)
	// 防止从当前控制台继承 stdin/stdout/stderr 管道导致句柄悬挂或控制台附着。
	cmd.Stdin = nil
	if opts.Wait {
		cmd.Stdout = os.Stdout
		cmd.Stderr = os.Stderr
	} else {
		devNull, derr := os.OpenFile(os.DevNull, os.O_RDWR, 0)
		if derr == nil {
			cmd.Stdout = devNull
			cmd.Stderr = devNull
			defer devNull.Close()
		}
	}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("启动 WezTerm 失败：%w", err)
	}
	keepOnError = true

	lr := &LaunchResult{
		InstanceID: instID, PID: cmd.Process.Pid, InstanceDir: instDir,
		BridgeDir: bridgeDir, AssetsDir: assetDir, Settings: settingsPath,
		Host: wez, Shell: sh, cmd: cmd,
	}
	return lr, nil
}

func (lr *LaunchResult) Wait() error {
	if lr == nil || lr.cmd == nil {
		return nil
	}
	err := lr.cmd.Wait()
	lr.cmd = nil
	return err
}

func (lr *LaunchResult) Kill() {
	if lr == nil || lr.cmd == nil || lr.cmd.Process == nil {
		return
	}
	lr.cmd.Process.Kill()
	_ = lr.cmd.Wait()
	lr.cmd = nil
}

func isSystem32Dir(p string) bool {
	if strings.TrimSpace(p) == "" {
		return false
	}
	sysRoot := os.Getenv("SystemRoot")
	if sysRoot == "" {
		sysRoot = `C:\Windows`
	}
	return strings.EqualFold(filepath.Clean(p), filepath.Join(sysRoot, "System32"))
}

// Release 释放本进程持有的子进程句柄，不终止窗口进程。
func (lr *LaunchResult) Release() {
	if lr == nil || lr.cmd == nil || lr.cmd.Process == nil {
		return
	}
	lr.cmd.Process.Release()
	lr.cmd = nil
}

func (lr *LaunchResult) CleanupInstance() {
	if lr != nil && lr.InstanceDir != "" {
		os.RemoveAll(lr.InstanceDir)
	}
}

// pruneStaleInstances 清理超过 24 小时没有任何活动文件的旧实例目录。
// 启动器非 --wait 模式退出后窗口仍可能继续使用原实例目录，因此只按最近修改时间保守回收。
func pruneStaleInstances(parent, keep string) {
	cutoff := time.Now().Add(-24 * time.Hour)
	entries, err := os.ReadDir(parent)
	if err != nil {
		return
	}
	for _, e := range entries {
		if !e.IsDir() || !strings.HasPrefix(e.Name(), "inst") {
			continue
		}
		dir := filepath.Join(parent, e.Name())
		if sameDirPath(dir, keep) {
			continue
		}
		if dirActiveAfter(dir, cutoff) {
			continue
		}
		os.RemoveAll(dir)
	}
}

func sameDirPath(a, b string) bool {
	aa, bb := filepath.Clean(a), filepath.Clean(b)
	if runtime.GOOS == "windows" {
		return strings.EqualFold(aa, bb)
	}
	return aa == bb
}

func dirActiveAfter(dir string, cutoff time.Time) bool {
	info, err := os.Stat(dir)
	if err != nil {
		return true
	}
	if info.ModTime().After(cutoff) {
		return true
	}
	for _, sub := range []string{"", "bridge"} {
		items, rerr := os.ReadDir(filepath.Join(dir, sub))
		if rerr != nil {
			continue
		}
		for _, it := range items {
			if it.IsDir() {
				continue
			}
			if fi, serr := it.Info(); serr == nil && fi.ModTime().After(cutoff) {
				return true
			}
		}
	}
	return false
}

// buildChildEnv 合并父环境与覆盖项（大小写不敏感键在 Windows 上去重）。
func buildChildEnv(overrides map[string]string, extra map[string]string) []string {
	base := os.Environ()
	m := make(map[string]string, len(base)+len(overrides)+len(extra))
	keys := make(map[string]string, len(base))
	put := func(k, v string) {
		ck := k
		if runtime.GOOS == "windows" {
			ck = strings.ToUpper(k)
		}
		if old, ok := keys[ck]; ok && old != k {
			delete(m, old)
		}
		keys[ck] = k
		m[k] = v
	}
	for _, kv := range base {
		if i := strings.IndexByte(kv, '='); i > 0 {
			put(kv[:i], kv[i+1:])
		}
	}
	for k, v := range overrides {
		put(k, v)
	}
	for k, v := range extra {
		put(k, v)
	}
	out := make([]string, 0, len(m))
	for k, v := range m {
		out = append(out, k+"="+v)
	}
	return out
}
