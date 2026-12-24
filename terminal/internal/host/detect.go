// Package host 定位外部 WezTerm 与 Shell，物化资源并启动隔离实例，提供本地 doctor。
package host

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"aigentum/terminal/internal/redact"
)

type WezTermInfo struct {
	Found   bool   `json:"found"`
	GUI     string `json:"gui_path,omitempty"`
	CLI     string `json:"cli_path,omitempty"`
	Version string `json:"version,omitempty"`
	Error   string `json:"error,omitempty"`
}

type ShellInfo struct {
	Found     bool   `json:"found"`
	Path      string `json:"path"`
	Kind      string `json:"kind"` // bash, zsh, unsupported
	Supported bool   `json:"supported"`
	Version   string `json:"version,omitempty"`
	Error     string `json:"error,omitempty"`
}

func envMapFromList(list []string) map[string]string {
	m := make(map[string]string, len(list))
	for _, kv := range list {
		i := strings.IndexByte(kv, '=')
		if i > 0 {
			m[kv[:i]] = kv[i+1:]
		}
	}
	return m
}

func currentEnvMap() map[string]string { return envMapFromList(os.Environ()) }

func safeLookPath(name string, lookPath func(string) (string, error)) string {
	if lookPath == nil {
		lookPath = exec.LookPath
	}
	p, err := lookPath(name)
	if err != nil || p == "" {
		return ""
	}
	if !filepath.IsAbs(p) {
		abs, err := filepath.Abs(p)
		if err != nil {
			return ""
		}
		p = abs
	}
	if errors.Is(err, exec.ErrDot) {
		return ""
	}
	if inCurrentWorkingDir(p) {
		return ""
	}
	return p
}

func inCurrentWorkingDir(p string) bool {
	cwd, err := os.Getwd()
	if err != nil {
		return false
	}
	rel, err := filepath.Rel(cwd, p)
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func resolveRealFile(p string) (string, bool) {
	if p == "" {
		return "", false
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", false
	}
	fi, err := os.Stat(abs)
	if err != nil || !fi.Mode().IsRegular() {
		return "", false
	}
	if runtime.GOOS != "windows" && fi.Mode().Perm()&0111 == 0 {
		return "", false
	}
	if real, err := filepath.EvalSymlinks(abs); err == nil {
		abs = real
	}
	return abs, true
}

func isWSLBash(p string, goos string) bool {
	if goos != "windows" {
		return false
	}
	lp := strings.ToLower(strings.ReplaceAll(p, "/", `\`))
	return strings.HasSuffix(lp, `\system32\bash.exe`) ||
		strings.HasSuffix(lp, `\sysnative\bash.exe`) ||
		strings.Contains(lp, `\windowsapps\bash.exe`) ||
		strings.Contains(lp, `\microsoft.windows.subsystemforlinux`)
}

func isInsideWindowsApps(p string) bool {
	return strings.Contains(strings.ToLower(strings.ReplaceAll(p, "/", `\`)), `\windowsapps\`)
}

func wezNames(goos string) (gui, cli string) {
	if goos == "windows" {
		return "wezterm-gui.exe", "wezterm.exe"
	}
	return "wezterm-gui", "wezterm"
}

func wezCandidate(p, goos string) (guiPath, cliPath string, ok bool) {
	guiName, cliName := wezNames(goos)
	fi, err := os.Stat(p)
	if err != nil {
		return "", "", false
	}
	var gui, cli string
	if fi.IsDir() {
		gui = filepath.Join(p, guiName)
		cli = filepath.Join(p, cliName)
	} else {
		base := strings.ToLower(filepath.Base(p))
		if base == strings.ToLower(guiName) {
			gui = p
			cli = filepath.Join(filepath.Dir(p), cliName)
		} else if base == strings.ToLower(cliName) {
			cli = p
			gui = filepath.Join(filepath.Dir(p), guiName)
		} else {
			return "", "", false
		}
	}
	guiReal, gok := resolveRealFile(gui)
	cliReal, cok := resolveRealFile(cli)
	if !gok && cok {
		guiReal = cliReal
		gok = true
	}
	if !gok {
		return "", "", false
	}
	if !cok {
		cliReal = ""
	}
	return guiReal, cliReal, true
}

func probeVersion(exe string, args ...string) string {
	if exe == "" {
		return ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, exe, args...)
	cmd.Stdin = strings.NewReader("")
	cmd.Env = append(os.Environ(), "LC_ALL=C")
	applyNoWindowSysProc(cmd)
	out, err := cmd.Output()
	if len(out) == 0 && err != nil {
		return ""
	}
	line := redact.StripANSI(string(out))
	if i := strings.IndexByte(line, '\n'); i >= 0 {
		line = line[:i]
	}
	line = strings.TrimSpace(line)
	if len(line) > 120 {
		line = line[:120]
	}
	return line
}

func wezVersionFromLine(line string) string {
	fields := strings.Fields(line)
	if len(fields) >= 2 && strings.EqualFold(fields[0], "wezterm") {
		return fields[1]
	}
	return line
}

func DetectWezTerm(cfgPath string, cfgExplicit bool) WezTermInfo {
	env := currentEnvMap()
	if exe, err := os.Executable(); err == nil && exe != "" {
		env["AIGENTUM_EXE_DIR"] = filepath.Dir(exe)
	}
	if root := findDevRepoRoot(); root != "" {
		env["AIGENTUM_REPO_ROOT"] = root
	}
	return detectWezTerm(runtime.GOOS, cfgPath, cfgExplicit, env, exec.LookPath)
}

// findDevRepoRoot locates the AIgentum repository root from the caller working directory only
// (so isolated temp-dir doctor/install tests never accidentally pick up a dev build).
func findDevRepoRoot() string {
	cwd, err := os.Getwd()
	if err != nil || cwd == "" {
		return ""
	}
	d := cwd
	for i := 0; i < 8; i++ {
		if fileExists(filepath.Join(d, "wezterm", "Cargo.toml")) && fileExists(filepath.Join(d, "terminal", "go.mod")) {
			return d
		}
		parent := filepath.Dir(d)
		if parent == d {
			break
		}
		d = parent
	}
	return ""
}

func fileExists(p string) bool {
	fi, err := os.Stat(p)
	return err == nil && !fi.IsDir()
}

// bundledWezDirs returns candidate directories for our patched, bundled WezTerm build.
// Explicit AIGENTUM_WEZTERM / host.wezterm override is handled before these in detectWezTerm.
func bundledWezDirs(goos string, env map[string]string) []string {
	var dirs []string
	if d := strings.TrimSpace(env["AIGENTUM_BUNDLED_WEZTERM_DIR"]); d != "" {
		dirs = append(dirs, d)
	}
	exeDir := strings.TrimSpace(env["AIGENTUM_EXE_DIR"])
	if exeDir != "" {
		dirs = append(dirs, filepath.Join(exeDir, "runtime"))
		if data, err := os.ReadFile(filepath.Join(exeDir, "aigentum-managed.json")); err == nil {
			var ptr struct {
				Prefix string `json:"prefix"`
			}
			if json.Unmarshal(data, &ptr) == nil && strings.TrimSpace(ptr.Prefix) != "" {
				dirs = append(dirs, filepath.Join(ptr.Prefix, "runtime"))
			}
		}
	}
	if repo := strings.TrimSpace(env["AIGENTUM_REPO_ROOT"]); repo != "" {
		dirs = append(dirs, filepath.Join(repo, "wezterm", "target", "release"))
	}
	return dirs
}

func detectWezTerm(goos string, cfgPath string, cfgExplicit bool, env map[string]string, lookPath func(string) (string, error)) WezTermInfo {
	fillVersion := func(info *WezTermInfo) {
		vbin := info.CLI
		if vbin == "" {
			vbin = info.GUI
		}
		info.Version = wezVersionFromLine(probeVersion(vbin, "--version"))
	}
	explicitPath := cfgPath
	if explicitPath == "" {
		explicitPath = env["AIGENTUM_WEZTERM"]
	}
	if explicitPath != "" {
		gui, cli, ok := wezCandidate(explicitPath, goos)
		if !ok {
			return WezTermInfo{Error: "WezTerm 路径无效或不可执行：" + explicitPath}
		}
		info := WezTermInfo{Found: true, GUI: gui, CLI: cli}
		fillVersion(&info)
		return info
	}

	for _, d := range bundledWezDirs(goos, env) {
		if gui, cli, ok := wezCandidate(d, goos); ok {
			info := WezTermInfo{Found: true, GUI: gui, CLI: cli}
			fillVersion(&info)
			return info
		}
	}

	var candidates []string
	if goos == "windows" {
		pf := env["ProgramFiles"]
		if pf == "" {
			pf = `C:\Program Files`
		}
		pf86 := env["ProgramFiles(x86)"]
		if pf86 == "" {
			pf86 = `C:\Program Files (x86)`
		}
		if local := env["LOCALAPPDATA"]; local != "" {
			candidates = append(candidates, filepath.Join(local, "Programs", "WezTerm", "wezterm-gui.exe"))
		}
		candidates = append(candidates,
			filepath.Join(pf, "WezTerm", "wezterm-gui.exe"),
			filepath.Join(pf86, "WezTerm", "wezterm-gui.exe"),
		)
		if up := env["USERPROFILE"]; up != "" {
			candidates = append(candidates, filepath.Join(up, "scoop", "apps", "wezterm", "current", "wezterm-gui.exe"))
		}
		if p := safeLookPath("wezterm-gui", lookPath); p != "" && !isInsideWindowsApps(p) {
			candidates = append(candidates, p)
		}
	} else {
		if p := safeLookPath("wezterm", lookPath); p != "" {
			candidates = append(candidates, p)
		}
		if p := safeLookPath("wezterm-gui", lookPath); p != "" {
			candidates = append(candidates, p)
		}
		candidates = append(candidates, "/usr/local/bin/wezterm", "/usr/bin/wezterm", "/usr/local/bin/wezterm-gui", "/usr/bin/wezterm-gui")
	}
	for _, c := range candidates {
		if goos == "windows" && isInsideWindowsApps(c) {
			continue
		}
		gui, cli, ok := wezCandidate(c, goos)
		if ok {
			info := WezTermInfo{Found: true, GUI: gui, CLI: cli}
			fillVersion(&info)
			return info
		}
	}
	return WezTermInfo{Error: "未找到 WezTerm（随包内置终端运行库缺失，且未发现外部 WezTerm）。请重新安装完整安装包，或在配置 host.wezterm 中填写 wezterm-gui 路径后运行 ag doctor 复查。"}
}

func DetectShell(cfgPath, overridePath string) ShellInfo {
	overrideExplicit := overridePath != ""
	return detectShell(runtime.GOOS, cfgPath, overridePath, overrideExplicit, currentEnvMap(), exec.LookPath)
}

func shellKindFor(p string) (kind string, supported bool) {
	base := strings.ToLower(filepath.Base(p))
	base = strings.TrimSuffix(base, ".exe")
	switch base {
	case "bash":
		return "bash", true
	case "zsh":
		return "zsh", true
	default:
		return "unsupported", false
	}
}

func makeShellInfo(path string, goos string, errText string) ShellInfo {
	if path == "" {
		return ShellInfo{Kind: "unsupported", Error: errText}
	}
	real, ok := resolveRealFile(path)
	if !ok {
		return ShellInfo{Kind: "unsupported", Error: "Shell 不存在或不是可执行文件：" + path}
	}
	if isWSLBash(real, goos) {
		return ShellInfo{Kind: "unsupported", Error: "该路径是 Windows WSL 启动器而非 Git Bash，请使用 Git\\bin\\bash.exe：" + real}
	}
	kind, sup := shellKindFor(real)
	ver := probeVersion(real, "--version")
	return ShellInfo{Found: true, Path: real, Kind: kind, Supported: sup, Version: ver, Error: errText}
}

func detectShell(goos, cfgPath, overridePath string, overrideExplicit bool, env map[string]string, lookPath func(string) (string, error)) ShellInfo {
	explicit := overridePath
	if explicit == "" {
		explicit = cfgPath
	}
	if explicit != "" {
		si := makeShellInfo(explicit, goos, "")
		if !si.Found {
			if overrideExplicit {
				return si
			}
			// 配置中的无效 Shell 路径回退到自动探测，并保留原因说明。
			fallback := detectShellAuto(goos, env, lookPath)
			if fallback.Found {
				fallback.Error = "配置的 host.shell 不可用（" + si.Error + "），已回退自动探测"
			}
			return fallback
		}
		return si
	}
	return detectShellAuto(goos, env, lookPath)
}

func detectShellAuto(goos string, env map[string]string, lookPath func(string) (string, error)) ShellInfo {
	if goos == "windows" {
		var candidates []string
		pf := env["ProgramFiles"]
		if pf == "" {
			pf = `C:\Program Files`
		}
		pf86 := env["ProgramFiles(x86)"]
		if pf86 == "" {
			pf86 = `C:\Program Files (x86)`
		}
		candidates = append(candidates,
			filepath.Join(pf, "Git", "bin", "bash.exe"),
			filepath.Join(pf86, "Git", "bin", "bash.exe"),
		)
		if local := env["LOCALAPPDATA"]; local != "" {
			candidates = append(candidates, filepath.Join(local, "Programs", "Git", "bin", "bash.exe"))
		}
		if up := env["USERPROFILE"]; up != "" {
			candidates = append(candidates, filepath.Join(up, "scoop", "apps", "git", "current", "bin", "bash.exe"))
		}
		if git := safeLookPath("git.exe", lookPath); git != "" {
			dir := filepath.Dir(git) // ...\cmd or ...\bin
			parent := filepath.Dir(dir)
			candidates = append(candidates,
				filepath.Join(parent, "bin", "bash.exe"),
				filepath.Join(dir, "bash.exe"),
			)
		}
		if b := safeLookPath("bash.exe", lookPath); b != "" && strings.Contains(strings.ToLower(b), `\git\`) {
			candidates = append(candidates, b)
		}
		for _, c := range candidates {
			if isWSLBash(c, goos) {
				continue
			}
			if si := makeShellInfo(c, goos, ""); si.Found && si.Kind == "bash" {
				return si
			}
		}
		if b := safeLookPath("bash.exe", lookPath); b != "" && !isWSLBash(b, goos) {
			if si := makeShellInfo(b, goos, ""); si.Found && si.Kind == "bash" {
				return si
			}
		}
		if cmd := safeLookPath("cmd.exe", lookPath); cmd != "" {
			return makeShellInfo(cmd, goos, "未检测到 Git Bash，已回退普通终端 Shell")
		}
		if cmd := `C:\Windows\System32\cmd.exe`; isFileExecutable(cmd) {
			return makeShellInfo(cmd, goos, "未检测到 Git Bash，已回退普通终端 Shell")
		}
		return ShellInfo{Kind: "unsupported", Error: "未找到 Git Bash 或可用 Shell。请安装 Git for Windows（https://gitforwindows.org/）或配置 host.shell。"}
	}

	if sh := env["SHELL"]; sh != "" {
		kind, _ := shellKindFor(sh)
		if kind == "bash" || kind == "zsh" {
			if si := makeShellInfo(sh, goos, ""); si.Found {
				return si
			}
		}
	}
	for _, p := range []string{"/bin/bash", "/usr/bin/bash", "/usr/local/bin/bash"} {
		if si := makeShellInfo(p, goos, ""); si.Found {
			return si
		}
	}
	if b := safeLookPath("bash", lookPath); b != "" {
		if si := makeShellInfo(b, goos, ""); si.Found {
			return si
		}
	}
	for _, p := range []string{"/bin/zsh", "/usr/bin/zsh", "/usr/local/bin/zsh"} {
		if si := makeShellInfo(p, goos, ""); si.Found {
			return si
		}
	}
	if z := safeLookPath("zsh", lookPath); z != "" {
		if si := makeShellInfo(z, goos, ""); si.Found {
			return si
		}
	}
	if si := makeShellInfo("/bin/sh", goos, "未找到 Bash 或 Zsh，已回退 /bin/sh 普通终端"); si.Found {
		return si
	}
	return ShellInfo{Kind: "unsupported", Error: "未找到 Bash 或 Zsh。请安装 bash 或 zsh 后重试。"}
}

func isFileExecutable(p string) bool {
	fi, err := os.Stat(p)
	if err != nil || !fi.Mode().IsRegular() {
		return false
	}
	return runtime.GOOS == "windows" || fi.Mode().Perm()&0111 != 0
}
