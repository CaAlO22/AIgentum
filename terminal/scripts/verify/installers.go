package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"aigentum/terminal/internal/install"
)

type simEnvSnapshot struct {
	PathEntries []string       `json:"path_entries"`
	Registry    map[string]any `json:"registry"`
}

func runInstallerBinary(ctx context.Context, binPath string, args []string, extraEnv map[string]string) (install.Result, string, error) {
	cctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	cmd := exec.CommandContext(cctx, binPath, args...)
	cmd.Env = installerChildEnv(extraEnv)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	res := install.Result{}
	outStr := strings.TrimSpace(stdout.String())
	if outStr != "" {
		// Self-extractor writes a single JSON object to stdout when --json is passed.
		if jerr := json.Unmarshal([]byte(outStr), &res); jerr != nil {
			return res, outStr + "\n" + stderr.String(), fmt.Errorf("安装器 stdout 非 JSON: %v (%s)", jerr, truncateStr(outStr, 200))
		}
	}
	return res, stderr.String(), err
}

func installerChildEnv(extra map[string]string) []string {
	drop := map[string]bool{
		"AIGENTUM_WEZTERM":             true,
		"AIGENTUM_TERMINAL_CONFIG":     true,
		"AIGENTUM_TERMINAL_HOME":       true,
		"AIGENTUM_BUNDLED_WEZTERM_DIR": true,
	}
	env := []string{}
	for _, kv := range os.Environ() {
		i := strings.IndexByte(kv, '=')
		if i <= 0 {
			continue
		}
		k := kv[:i]
		up := strings.ToUpper(k)
		skip := false
		for dk := range drop {
			if strings.EqualFold(up, dk) {
				skip = true
				break
			}
		}
		if !skip {
			env = append(env, kv)
		}
	}
	for k, v := range extra {
		next := env[:0]
		for _, e := range env {
			if !strings.HasPrefix(strings.ToUpper(e), strings.ToUpper(k)+"=") {
				next = append(next, e)
			}
		}
		env = next
		env = append(env, k+"="+v)
	}
	return env
}

func truncateStr(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "..."
}

func loadSimEnvSnapshot(simRoot string) (simEnvSnapshot, error) {
	var snap simEnvSnapshot
	b, err := os.ReadFile(filepath.Join(simRoot, install.SimEnvFileName))
	if err != nil {
		return snap, err
	}
	err = json.Unmarshal(b, &snap)
	return snap, err
}

func canonicalPath(p string) string {
	c := filepath.Clean(p)
	if r, err := filepath.EvalSymlinks(c); err == nil {
		return r
	}
	return c
}

func countPathEntry(entries []string, dir, goos string) int {
	c := 0
	for _, e := range entries {
		if filepath.Clean(e) == filepath.Clean(dir) || (goos == "windows" && strings.EqualFold(filepath.Clean(e), filepath.Clean(dir))) {
			c++
		}
	}
	return c
}

func exeFor(goos, base string) string {
	if goos == "windows" {
		return base + ".exe"
	}
	return base
}

func guiRuntimePath(prefix, goos string) string {
	return filepath.Join(prefix, "runtime", exeFor(goos, "wezterm-gui"))
}

func findEditionInstaller(distDir, edition, goos, goarch string) (string, string) {
	ext := ".run"
	if goos == "windows" {
		ext = ".exe"
	}
	prefix := "aigentum-" + edition + "_"
	suffix := "_" + goos + "_" + goarch + "_installer" + ext
	matches, _ := filepath.Glob(filepath.Join(distDir, prefix+"*"+suffix))
	if len(matches) == 0 {
		return "", suffix
	}
	// Prefer deterministic newest-modified artifact if multiple versions exist.
	best := matches[0]
	bestMT := time.Time{}
	for _, m := range matches {
		if fi, err := os.Stat(m); err == nil && fi.ModTime().After(bestMT) {
			best = m
			bestMT = fi.ModTime()
		}
	}
	return best, suffix
}

func runInstallers(ctx context.Context, opts options, termDir, scratchRoot string) modeOutcome {
	start := time.Now()
	scope := fmt.Sprintf("安装包隔离验收 (%s/%s，--sim-root 严格隔离，双版本安装/升级/冲突/卸载)", runtime.GOOS, runtime.GOARCH)
	rep := baseReport("installers", scope)
	rep.ManualReview = []string{
		"真实桌面环境「设置 → 应用」搜索展示与 Win+R 实际键盘弹出交互（--sim-root 已核对对应注册表键与快捷方式文件内容）",
	}
	if !opts.currentPlatformOnly {
		otherOS := "linux"
		if runtime.GOOS == "linux" {
			otherOS = "windows"
		}
		rep.UnrunPlatforms = append(rep.UnrunPlatforms, fmt.Sprintf("%s（安装器二进制必须在对应 OS 上原生执行，请在 %s 机器另跑 --installers）", otherOS, otherOS))
	}
	rep.HostVersions = map[string]string{}
	rep.ShellVersions = map[string]string{}
	rep.TimingsMS = map[string]int64{}

	distDir := opts.distDir
	if distDir == "" {
		distDir = filepath.Join(termDir, "dist")
	}
	goos := runtime.GOOS
	arch := runtime.GOARCH

	termInst, termSuffix := findEditionInstaller(distDir, "terminal", goos, arch)
	fullInst, fullSuffix := findEditionInstaller(distDir, "full", goos, arch)
	if termInst == "" || fullInst == "" {
		rep.MissingDeps = append(rep.MissingDeps, fmt.Sprintf("在 %s 未同时找到 %s 与 %s 安装包（请先运行 go run ./scripts/package）", distDir, termSuffix, fullSuffix))
		rep.Cases = append(rep.Cases, CaseResult{ID: "A19", Name: "双版本安装包存在性与完整性", Status: statusEnvMiss, Detail: "安装包未齐备"})
		finishReport(&rep)
		rep.TimingsMS["total_installers_ms"] = time.Since(start).Milliseconds()
		return modeOutcome{report: rep, samples: map[string][]byte{"installers_missing.txt": []byte(distDir)}}
	}

	// Subcase helper: runs fn, appends CaseResult, returns ok.
	runCase := func(id, name string, fn func() (string, error)) bool {
		cs := time.Now()
		detail, err := fn()
		if err != nil {
			rep.addCase(id, name, statusFailed, err.Error(), cs)
			return false
		}
		if detail == "" {
			detail = "全部断言通过"
		}
		rep.addCase(id, name, statusPassed, detail, cs)
		return true
	}

	okBase := true

	okBase = runCase("A19", "安装包文件名、SHA-256 sidecar 与 --version 一致性", func() (string, error) {
		for _, p := range []string{termInst, fullInst} {
			b, err := os.ReadFile(p)
			if err != nil {
				return "", err
			}
			sum := sha256.Sum256(b)
			got := hex.EncodeToString(sum[:])
			sb, err := os.ReadFile(p + ".sha256")
			if err != nil {
				return "", fmt.Errorf("缺少 .sha256: %s (%v)", p, err)
			}
			fields := strings.Fields(string(sb))
			if len(fields) == 0 || !strings.EqualFold(fields[0], got) {
				return "", fmt.Errorf("%s 的 sha256 sidecar 与实际不符", p)
			}
			cctx, cancel := context.WithTimeout(ctx, 20*time.Second)
			out, err := exec.CommandContext(cctx, p, "--version").CombinedOutput()
			cancel()
			if err != nil {
				return "", fmt.Errorf("%s --version 失败: %v (%s)", p, err, string(out))
			}
			ver := strings.TrimSpace(string(out))
			if ver == "" {
				return "", fmt.Errorf("%s --version 输出为空", p)
			}
			rep.HostVersions[filepath.Base(p)] = ver
		}
		return fmt.Sprintf("terminal=%s, full=%s 校验通过", filepath.Base(termInst), filepath.Base(fullInst)), nil
	})

	if !okBase {
		finishReport(&rep)
		rep.TimingsMS["total_installers_ms"] = time.Since(start).Milliseconds()
		return modeOutcome{report: rep}
	}

	simRoot := filepath.Join(scratchRoot, "隔离 系统根 sim root")
	cleanHome := filepath.Join(simRoot, "用户配置 home")
	if err := os.MkdirAll(cleanHome, 0o755); err != nil {
		rep.Cases = append(rep.Cases, CaseResult{ID: "A19", Status: statusFailed, Detail: err.Error()})
		finishReport(&rep)
		return modeOutcome{report: rep}
	}

	var termPrefix, termBinDir string
	var termAppEntry string

	okInstall := runCase("A19-install", "终端版隔离安装、内嵌 runtime 指针、快捷方式、PATH/App Paths 与 doctor", func() (string, error) {
		res, stderrTxt, err := runInstallerBinary(ctx, termInst, []string{"--sim-root", simRoot, "--yes", "--json"}, nil)
		if err != nil || !res.OK || res.Edition != "terminal" {
			return "", fmt.Errorf("终端版安装失败: err=%v res=%+v stderr=%s", err, res, stderrTxt)
		}
		termPrefix, termBinDir, termAppEntry = res.Prefix, res.BinDir, res.AppEntry
		agPath := filepath.Join(termBinDir, exeFor(goos, "ag"))
		mustFiles := []string{
			agPath,
			guiRuntimePath(termPrefix, goos),
			filepath.Join(termPrefix, "runtime", exeFor(goos, "wezterm")),
			filepath.Join(termPrefix, install.StateFileName),
			filepath.Join(termBinDir, install.PointerFileName),
			termAppEntry,
		}
		if goos == "windows" {
			mustFiles = append(mustFiles,
				filepath.Join(termPrefix, "runtime", "conpty.dll"),
				filepath.Join(termPrefix, "runtime", "OpenConsole.exe"),
				filepath.Join(termPrefix, "runtime", "mesa", "opengl32.dll"),
			)
		}
		for _, mustExist := range mustFiles {
			if fi, serr := os.Stat(mustExist); serr != nil || !fi.Mode().IsRegular() {
				return "", fmt.Errorf("安装后缺少文件 %s (%v)", mustExist, serr)
			}
		}
		if _, err := os.Stat(filepath.Join(termBinDir, exeFor(goos, "agh"))); !os.IsNotExist(err) {
			return "", fmt.Errorf("终端版不应安装 agh: %v", err)
		}
		if _, err := os.Stat(filepath.Join(termBinDir, exeFor(goos, "ag-core"))); !os.IsNotExist(err) {
			return "", fmt.Errorf("终端版不应安装 ag-core: %v", err)
		}

		// Pointer JSON must point at Prefix so zero-arg ag finds runtime.
		ptrB, err := os.ReadFile(filepath.Join(termBinDir, install.PointerFileName))
		if err != nil {
			return "", err
		}
		var ptr struct {
			Prefix string `json:"prefix"`
		}
		if err := json.Unmarshal(ptrB, &ptr); err != nil || filepath.Clean(filepath.FromSlash(ptr.Prefix)) != filepath.Clean(termPrefix) {
			return "", fmt.Errorf("指针文件 prefix 与安装 Prefix 不一致: %s (%v)", ptrB, err)
		}

		// Notices must carry WezTerm MIT text and pinned commit.
		notB, err := os.ReadFile(filepath.Join(termPrefix, "THIRD_PARTY_NOTICES.md"))
		if err != nil {
			return "", err
		}
		for _, needle := range []string{"MIT License", "WezTerm", "d3ea91de7c80dbf1d4833c1e636ca4c9efe42630"} {
			if !strings.Contains(string(notB), needle) {
				return "", fmt.Errorf("THIRD_PARTY_NOTICES.md 缺少 %q", needle)
			}
		}

		winLauncherPath := agPath
		if goos == "windows" {
			if _, err := os.Stat(filepath.Join(termBinDir, "agw.exe")); err == nil {
				winLauncherPath = filepath.Join(termBinDir, "agw.exe")
			}
			// Inspect .lnk inside simulated Start Menu via pure-Go Shell Link parser:
			// zero-arg ag + normal window (WindowStyle=1).
			sc, err := install.ReadShortcut(termAppEntry)
			if err != nil {
				return "", fmt.Errorf("读取开始菜单 .lnk 失败: %v", err)
			}
			if canonicalPath(sc.TargetPath) != canonicalPath(winLauncherPath) || strings.TrimSpace(sc.Arguments) != "" || sc.WindowStyle != 1 {
				return "", fmt.Errorf("开始菜单快捷方式不符合零参数普通窗口要求: %+v", sc)
			}
		} else {
			db, err := os.ReadFile(termAppEntry)
			if err != nil {
				return "", err
			}
			hasCleanExec := false
			for _, line := range strings.Split(string(db), "\n") {
				if strings.HasPrefix(line, "Exec=") {
					v := strings.TrimSpace(strings.TrimPrefix(line, "Exec="))
					if v == agPath || v == `"`+agPath+`"` {
						hasCleanExec = true
					}
				}
			}
			if !hasCleanExec {
				return "", fmt.Errorf(".desktop Exec 应为零参数 ag，实际内容: %s", string(db))
			}
		}

		snap, err := loadSimEnvSnapshot(simRoot)
		if err != nil {
			return "", err
		}
		if countPathEntry(snap.PathEntries, termBinDir, goos) != 1 {
			return "", fmt.Errorf("模拟 PATH 中 BinDir 次数不是 1: %v", snap.PathEntries)
		}
		appKeyFound := false
		for k, v := range snap.Registry {
			if strings.Contains(strings.ToLower(k), "app paths") && strings.Contains(strings.ToLower(k), "(default)") {
				if s, ok := v.(string); ok && filepath.Clean(s) == filepath.Clean(winLauncherPath) {
					appKeyFound = true
				}
			}
		}
		if goos == "windows" && !appKeyFound {
			return "", fmt.Errorf("模拟注册表缺少 App Paths\\ag.exe (Default) = %s: %v", winLauncherPath, snap.Registry)
		}

		// Run installed ag doctor --json with isolated config home and NO explicit wezterm override.
		dctx, dcancel := context.WithTimeout(ctx, 30*time.Second)
		cmd := exec.CommandContext(dctx, agPath, "doctor", "--json")
		cmd.Env = installerChildEnv(map[string]string{
			"AIGENTUM_TERMINAL_HOME": cleanHome,
		})
		dout, derr := cmd.Output()
		dcancel()
		if derr != nil {
			return "", fmt.Errorf("安装后的 ag doctor --json 退出非零: %v (stdout=%s)", derr, string(dout))
		}
		var dr struct {
			OK   bool `json:"ok"`
			Host struct {
				Found bool   `json:"found"`
				GUI   string `json:"gui_path"`
			} `json:"host"`
			Provider struct {
				Enabled bool `json:"enabled"`
			} `json:"provider"`
		}
		if err := json.Unmarshal(dout, &dr); err != nil {
			return "", fmt.Errorf("doctor JSON 解析失败: %v", err)
		}
		if !dr.OK || !dr.Host.Found {
			return "", fmt.Errorf("doctor 未识别可用内嵌宿主: %+v", dr)
		}
		rtReal := filepath.Join(termPrefix, "runtime")
		if resolved, serr := filepath.EvalSymlinks(rtReal); serr == nil {
			rtReal = resolved
		}
		guiReal := dr.Host.GUI
		if resolved, serr := filepath.EvalSymlinks(guiReal); serr == nil {
			guiReal = resolved
		}
		rel, rerr := filepath.Rel(rtReal, guiReal)
		if rerr != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return "", fmt.Errorf("doctor 解析到的 wezterm-gui 不在 <Prefix>/runtime 下: %s (runtime=%s)", dr.Host.GUI, rtReal)
		}
		if dr.Provider.Enabled {
			return "", fmt.Errorf("隔离无配置环境下 provider 不应为已启用")
		}
		return fmt.Sprintf("安装到 %s；ag doctor 解析到内嵌 runtime (%s) 且模型未配置仍退出 0", termPrefix, dr.Host.GUI), nil
	})

	if okInstall {
		runCase("A19-upgrade", "完整版升级补齐 agh/ag-core 与幂等重装，再切回终端版移除受管组件", func() (string, error) {
			resF, stderrTxt, err := runInstallerBinary(ctx, fullInst, []string{"--sim-root", simRoot, "--yes", "--json"}, nil)
			if err != nil || !resF.OK || resF.Edition != "full" {
				return "", fmt.Errorf("完整版覆盖升级失败: err=%v res=%+v stderr=%s", err, resF, stderrTxt)
			}
			for _, n := range []string{exeFor(goos, "ag"), exeFor(goos, "agh"), exeFor(goos, "ag-core")} {
				if _, err := os.Stat(filepath.Join(termBinDir, n)); err != nil {
					return "", fmt.Errorf("完整版缺少 %s: %v", n, err)
				}
			}
			// Run real agh --help from installed BinDir (offline, no model needed).
			hctx, hcancel := context.WithTimeout(ctx, 30*time.Second)
			hcmd := exec.CommandContext(hctx, filepath.Join(termBinDir, exeFor(goos, "agh")), "--help")
			hcmd.Env = installerChildEnv(map[string]string{
				"HOME":                   cleanHome,
				"USERPROFILE":            cleanHome,
				"AIGENTUM_TERMINAL_HOME": cleanHome,
			})
			hout, herr := hcmd.CombinedOutput()
			hcancel()
			if herr != nil {
				return "", fmt.Errorf("安装后的 agh --help 失败: %v (%s)", herr, string(hout))
			}

			// Idempotent reinstall keeps PATH single entry.
			if resF2, _, err := runInstallerBinary(ctx, fullInst, []string{"--sim-root", simRoot, "--yes", "--json"}, nil); err != nil || !resF2.OK {
				return "", fmt.Errorf("完整版幂等重装失败: err=%v", err)
			}
			snap, err := loadSimEnvSnapshot(simRoot)
			if err != nil {
				return "", err
			}
			if countPathEntry(snap.PathEntries, termBinDir, goos) != 1 {
				return "", fmt.Errorf("重装后 PATH 出现重复 BinDir: %v", snap.PathEntries)
			}

			// Switch back to terminal removes agh/ag-core.
			resT, _, err := runInstallerBinary(ctx, termInst, []string{"--sim-root", simRoot, "--yes", "--json"}, nil)
			if err != nil || !resT.OK {
				return "", fmt.Errorf("切回终端版失败: err=%v res=%+v", err, resT)
			}
			joined := strings.Join(resT.RemovedComponents, ",")
			if !strings.Contains(joined, "agh") || !strings.Contains(joined, "ag-core") {
				return "", fmt.Errorf("removed_components 未列出移除组件: %v", resT.RemovedComponents)
			}
			for _, n := range []string{exeFor(goos, "agh"), exeFor(goos, "ag-core")} {
				if _, err := os.Stat(filepath.Join(termBinDir, n)); !os.IsNotExist(err) {
					return "", fmt.Errorf("切回终端版后 %s 仍存在", n)
				}
			}
			if _, err := os.Stat(guiRuntimePath(termPrefix, goos)); err != nil {
				return "", fmt.Errorf("切回终端版后内嵌 runtime 丢失: %v", err)
			}
			return "terminal→full→terminal 切换与幂等重装均通过，agh --help 可运行", nil
		})
	} else {
		rep.Cases = append(rep.Cases, CaseResult{ID: "A19-upgrade", Name: "完整版升级与版本切换", Status: statusNotRun, Detail: "前置 A19-install 未通过，跳过依赖步骤"})
	}

	runCase("A19-conflict", "外部来源 ag 命令冲突时拒绝安装且不覆盖文件/不改 PATH", func() (string, error) {
		sim2 := filepath.Join(scratchRoot, "冲突隔离 sim2")
		foreignDir := filepath.Join(sim2, "foreign-bin")
		if err := os.MkdirAll(foreignDir, 0o755); err != nil {
			return "", err
		}
		foreignPath := filepath.Join(foreignDir, exeFor(goos, "ag"))
		marker := "FOREIGN-AG-DO-NOT-OVERWRITE"
		if err := os.WriteFile(foreignPath, []byte(marker), 0o755); err != nil {
			return "", err
		}
		seed := fmt.Sprintf(`{"path_entries":[%q],"registry":{}}`, filepath.ToSlash(foreignDir))
		// JSON strings need forward slashes escaped properly; use json.Marshal to be exact.
		seedObj := map[string]any{"path_entries": []string{foreignDir}, "registry": map[string]any{}}
		sb, _ := json.Marshal(seedObj)
		_ = seed
		if err := os.WriteFile(filepath.Join(sim2, install.SimEnvFileName), sb, 0o644); err != nil {
			return "", err
		}
		res, stderrTxt, err := runInstallerBinary(ctx, termInst, []string{"--sim-root", sim2, "--yes", "--json"}, nil)
		if err == nil || res.OK || len(res.Conflicts) == 0 {
			return "", fmt.Errorf("预期冲突拒绝安装但得到 err=%v res=%+v stderr=%s", err, res, stderrTxt)
		}
		b, rerr := os.ReadFile(foreignPath)
		if rerr != nil || string(b) != marker {
			return "", fmt.Errorf("外来 ag 文件被修改或删除: %v", rerr)
		}
		snap, serr := loadSimEnvSnapshot(sim2)
		if serr != nil || countPathEntry(snap.PathEntries, foreignDir, goos) != 1 || len(snap.PathEntries) != 1 {
			return "", fmt.Errorf("冲突拒绝后模拟 PATH 被改动: %+v (%v)", snap, serr)
		}
		return "冲突项: " + strings.Join(res.Conflicts, "; "), nil
	})

	runCase("A19-uninstall", "卸载清理全部受管文件/指针/模拟 PATH/注册项，保留用户文件与配置", func() (string, error) {
		foreignUserFile := filepath.Join(termBinDir, "user-tool.txt")
		if err := os.WriteFile(foreignUserFile, []byte("keep me"), 0o644); err != nil {
			return "", err
		}
		userCfgFile := filepath.Join(cleanHome, "config.json")
		if err := os.WriteFile(userCfgFile, []byte(`{"version":1}`), 0o644); err != nil {
			return "", err
		}

		res, stderrTxt, err := runInstallerBinary(ctx, termInst, []string{"--uninstall", "--sim-root", simRoot, "--yes", "--json"}, map[string]string{
			"AIGENTUM_TERMINAL_HOME": cleanHome,
		})
		if err != nil || !res.OK {
			return "", fmt.Errorf("卸载失败: err=%v res=%+v stderr=%s", err, res, stderrTxt)
		}
		for _, gone := range []string{
			filepath.Join(termBinDir, exeFor(goos, "ag")),
			guiRuntimePath(termPrefix, goos),
			filepath.Join(termPrefix, install.StateFileName),
			filepath.Join(termBinDir, install.PointerFileName),
			termAppEntry,
		} {
			if _, err := os.Stat(gone); !os.IsNotExist(err) {
				return "", fmt.Errorf("卸载后文件仍存在: %s (%v)", gone, err)
			}
		}
		if goos == "windows" {
			for _, extraGone := range []string{"conpty.dll", "OpenConsole.exe"} {
				if _, err := os.Stat(filepath.Join(termPrefix, "runtime", extraGone)); !os.IsNotExist(err) {
					return "", fmt.Errorf("卸载后 runtime/%s 仍存在", extraGone)
				}
			}
		}
		if _, err := os.Stat(filepath.Join(termPrefix, "runtime")); !os.IsNotExist(err) {
			return "", fmt.Errorf("卸载后空的 runtime 目录未清理: %v", err)
		}
		b, rerr := os.ReadFile(foreignUserFile)
		if rerr != nil || string(b) != "keep me" {
			return "", fmt.Errorf("用户外来文件未保留: %v", rerr)
		}
		if _, err := os.Stat(userCfgFile); err != nil {
			return "", fmt.Errorf("用户配置文件被删除: %v", err)
		}
		snap, err := loadSimEnvSnapshot(simRoot)
		if err != nil {
			return "", err
		}
		if countPathEntry(snap.PathEntries, termBinDir, goos) != 0 {
			return "", fmt.Errorf("卸载后模拟 PATH 仍含 BinDir: %v", snap.PathEntries)
		}
		for k := range snap.Registry {
			lk := strings.ToLower(k)
			if strings.Contains(lk, "app paths") || strings.Contains(lk, "uninstall") {
				return "", fmt.Errorf("卸载后模拟注册表仍残留卸载/App Paths 项: %s", k)
			}
		}
		return "卸载清理完整，外来文件与用户配置保留", nil
	})

	finishReport(&rep)
	rep.TimingsMS = map[string]int64{"total_installers_ms": time.Since(start).Milliseconds()}
	samples := map[string][]byte{}
	if rep.ExitCode != exitPass {
		samples["cases_failed.txt"] = []byte(failedCasesSummary(rep.Cases))
	}
	return modeOutcome{report: rep, samples: samples}
}
