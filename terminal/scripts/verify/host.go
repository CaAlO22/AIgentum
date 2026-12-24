package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	"aigentum/terminal/internal/config"
	"aigentum/terminal/internal/host"
)

type platformEnv struct {
	opts       options
	termDir    string
	platName   string
	scratch    string
	agBin      string
	wezGUI     string
	wezCLI     string
	shellPath  string
	shellKind  string
	countShell string
	countFile  string
	skillRoot  string
	extraEnv   map[string]string
}

func (pe *platformEnv) baseExtraEnv() map[string]string {
	out := map[string]string{}
	for k, v := range pe.extraEnv {
		out[k] = v
	}
	return out
}

func (pe *platformEnv) baseCfg(skillRoot string) config.Config {
	sr := skillRoot
	if sr == "" {
		sr = pe.skillRoot
	}
	return baseHostConfig(pe.wezGUI, pe.shellPath, sr)
}

func (pe *platformEnv) providerCfg(skillRoot, url string) config.Config {
	cfg := pe.baseCfg(skillRoot)
	if url != "" {
		cfg.Provider.URL = url
		cfg.Provider.Model = "test-model"
		cfg.Provider.APIKeyEnv = "AIGENTUM_TERMINAL_KEY"
	}
	return cfg
}

type caseSpec struct {
	id   string
	name string
	fn   func(*caseCtx)
}

type caseCtx struct {
	pe      *platformEnv
	id      string
	probs   []string
	notes   []string
	guis    []*guiInst
	samples map[string][]byte
	timings map[string]int64
}

func (c *caseCtx) failf(format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	c.probs = append(c.probs, msg)
}

func (c *caseCtx) check(cond bool, format string, args ...any) bool {
	if !cond {
		c.failf(format, args...)
	}
	return cond
}

func (c *caseCtx) notef(format string, args ...any) {
	c.notes = append(c.notes, fmt.Sprintf(format, args...))
}

func (c *caseCtx) launch(o guiLaunchOpts) (*guiInst, error) {
	if o.agBin == "" {
		o.agBin = c.pe.agBin
	}
	if o.wezCLI == "" {
		o.wezCLI = c.pe.wezCLI
	}
	g, err := startGUI(context.Background(), o)
	if err != nil {
		return nil, err
	}
	c.guis = append(c.guis, g)
	return g, nil
}

func (c *caseCtx) newHome(tag string) string {
	p := filepath.Join(c.pe.scratch, strings.ToLower(c.id)+"-"+tag)
	_ = os.MkdirAll(p, 0700)
	return p
}

func (c *caseCtx) cwdDir(tag string) string {
	p := filepath.Join(c.pe.scratch, strings.ToLower(c.id)+"-cwd-"+tag+" 含 中文 空格")
	_ = os.MkdirAll(p, 0700)
	return p
}

func (c *caseCtx) countRuns() int {
	return countLogLines(c.pe.countFile)
}

func (c *caseCtx) finishSamples() {
	if len(c.probs) == 0 {
		return
	}
	for i, g := range c.guis {
		for _, p := range mustPaneIDs(g) {
			pg := g.paneByID(p)
			if txt, err := pg.text(false); err == nil {
				key := fmt.Sprintf("%s_%s_gui%d_pane%d.txt", c.pe.platName, c.id, i, p)
				c.samples[key] = []byte(txt)
			}
			if txt, err := pg.text(true); err == nil {
				key := fmt.Sprintf("%s_%s_gui%d_pane%d_esc.txt", c.pe.platName, c.id, i, p)
				c.samples[key] = []byte(txt)
			}
		}
		if b, err := os.ReadFile(filepath.Join(g.bridgeDir, "..", "lua_debug.log")); err == nil {
			c.samples[fmt.Sprintf("%s_%s_gui%d_lua_debug.log", c.pe.platName, c.id, i)] = b
		}
	}
}

func mustPaneIDs(g *guiInst) []int {
	panes, err := g.panes()
	if err != nil {
		return nil
	}
	out := make([]int, 0, len(panes))
	for _, p := range panes {
		out = append(out, p.PaneID)
	}
	return out
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

func locateWezTermGUI(opts options) string {
	if p := firstNonEmpty(opts.wezterm, os.Getenv("AIGENTUM_WEZTERM")); p != "" {
		return p
	}
	if info := host.DetectWezTerm("", false); info.Found {
		return info.GUI
	}
	var pats []string
	if runtime.GOOS == "windows" {
		pats = append(pats, filepath.Join(os.TempDir(), "ag-cache", "wez-win", "*", "wezterm-gui.exe"))
	} else {
		pats = append(pats, "/home/*/.cache/ag-test/wez-linux/wezterm/usr/bin/wezterm-gui")
	}
	for _, pat := range pats {
		if m, _ := filepath.Glob(pat); len(m) > 0 {
			return m[0]
		}
	}
	return ""
}

func locateWezTermCLI(opts options, gui string) string {
	if p := firstNonEmpty(opts.weztermCLI, os.Getenv("AIGENTUM_WEZTERM_CLI")); p != "" {
		return p
	}
	if gui != "" {
		name := "wezterm"
		if runtime.GOOS == "windows" {
			name += ".exe"
		}
		sib := filepath.Join(filepath.Dir(gui), name)
		if fi, err := os.Stat(sib); err == nil && !fi.IsDir() {
			return sib
		}
	}
	if p, err := exec.LookPath("wezterm"); err == nil {
		return p
	}
	return ""
}

func linuxZshExtraEnv(zshPath string) map[string]string {
	out := map[string]string{}
	base := zshPath
	if strings.HasSuffix(base, "/bin/zsh") {
		base = strings.TrimSuffix(base, "/bin/zsh")
	}
	// 形如 .../libs/bin/zsh → libs 前缀
	if filepath.Base(filepath.Dir(base)) == "bin" {
		base = filepath.Dir(filepath.Dir(base))
	}
	modRoot := filepath.Join(base, "usr", "lib", "x86_64-linux-gnu", "zsh")
	if dirs, _ := filepath.Glob(filepath.Join(modRoot, "*")); len(dirs) > 0 {
		out["AIGENTUM_ZSH_MODULE_PATH"] = dirs[0]
	}
	fnRoot := filepath.Join(base, "usr", "share", "zsh", "functions")
	entries, _ := os.ReadDir(fnRoot)
	var fpaths []string
	for _, e := range entries {
		if e.IsDir() {
			fpaths = append(fpaths, filepath.Join(fnRoot, e.Name()))
		}
	}
	sort.Strings(fpaths)
	if len(fpaths) > 0 {
		out["AIGENTUM_ZSH_FPATH"] = strings.Join(fpaths, ":")
	}
	lib1 := filepath.Join(base, "usr", "lib", "x86_64-linux-gnu")
	lib2 := filepath.Join(base, "lib", "x86_64-linux-gnu")
	if dirExists(lib1) {
		out["LD_LIBRARY_PATH"] = lib1 + ":" + lib2
	}
	out["LANG"] = "C.UTF-8"
	out["LC_ALL"] = "C.UTF-8"
	return out
}

func dirExists(p string) bool {
	fi, err := os.Stat(p)
	return err == nil && fi.IsDir()
}

func locateZsh(opts options) (string, map[string]string) {
	p := firstNonEmpty(opts.zsh, os.Getenv("AIGENTUM_HOST_ZSH"))
	if p == "" {
		p = locateZshExecutable()
	}
	if p == "" && runtime.GOOS == "linux" {
		if m, _ := filepath.Glob("/home/*/.cache/ag-test/libs/bin/zsh"); len(m) > 0 {
			p = m[0]
		}
	}
	env := map[string]string{}
	if runtime.GOOS == "linux" && p != "" {
		// 若系统 zsh 不存在、使用了便携 libs 下的 zsh，需要配套 module/fpath/动态库路径。
		if _, err := os.Stat(filepath.Join(strings.TrimSuffix(p, "/bin/zsh"), "usr", "share", "zsh")); err == nil {
			env = linuxZshExtraEnv(p)
		}
	}
	return p, env
}

func runHost(ctx context.Context, opts options, termDir, scratchRoot string) modeOutcome {
	rep := baseReport("host", "real WezTerm GUI + real Shell (bash/zsh) host verification")
	rep.ManualReview = []string{
		"真实输入法（IME）预编辑上屏过程、候选窗位置与中文标点全/半角切换键位（原版 WezTerm 默认无中文标点切换）",
		"彩色 Emoji 字重/字形视觉效果与光标在复杂组合 Emoji 上的主观移动体验",
		"系统应用菜单搜索 AIgentum 的视觉呈现与真实开始菜单集成（隔离 --sim-root 只验证文件与注册项结构）",
	}
	samples := map[string][]byte{}
	_ = os.MkdirAll(scratchRoot, 0700)

	// 确保 go 工具链在 PATH 最前（runtime.GOROOT 与运行 verify 的 go 一致），并禁用代理/外网。
	goBin := filepath.Join(runtime.GOROOT(), "bin")
	pathVal := os.Getenv("PATH")
	if goBin != "" {
		pathVal = goBin + string(os.PathListSeparator) + pathVal
	}

	wezGUI := locateWezTermGUI(opts)
	wezCLI := locateWezTermCLI(opts, wezGUI)
	if wezCLI != "" && dirExists(filepath.Dir(wezCLI)) {
		pathVal = filepath.Dir(wezCLI) + string(os.PathListSeparator) + pathVal
	}
	procSets := map[string]string{
		"PATH":        pathVal,
		"GOTOOLCHAIN": "local",
		"GOPROXY":     "off",
		"NO_PROXY":    "127.0.0.1,localhost",
		"no_proxy":    "127.0.0.1,localhost",
	}
	if runtime.GOOS == "linux" {
		// WezTerm 便携包从 ag-test 缓存运行时，需要附带解压的共享库路径。
		if i := strings.Index(filepath.ToSlash(wezGUI), "/wez-linux/"); i > 0 {
			base := filepath.ToSlash(wezGUI)[:i]
			ld := base + "/libs/usr/lib/x86_64-linux-gnu:" + base + "/libs/lib/x86_64-linux-gnu"
			if dirExists(base + "/libs/usr/lib/x86_64-linux-gnu") {
				if cur := os.Getenv("LD_LIBRARY_PATH"); cur != "" {
					ld += ":" + cur
				}
				procSets["LD_LIBRARY_PATH"] = ld
			}
		}
	}
	guard := pushEnv(procSets,
		"HTTP_PROXY", "HTTPS_PROXY", "http_proxy", "https_proxy", "ALL_PROXY", "all_proxy",
		"AIGENTUM_TERMINAL_KEY", "OPENAI_API_KEY")
	defer guard.restore()

	missingGlobal := []string{}
	if wezGUI == "" {
		missingGlobal = append(missingGlobal, "wezterm-gui（未找到宿主 GUI；可用 --wezterm 或 AIGENTUM_WEZTERM 指定）")
	} else if fi, err := os.Stat(wezGUI); err != nil || fi.IsDir() {
		missingGlobal = append(missingGlobal, "wezterm-gui 路径不存在: "+wezGUI)
		wezGUI = ""
	}
	if wezCLI == "" {
		missingGlobal = append(missingGlobal, "wezterm CLI（可用 --wezterm-cli 指定）")
	}

	agBin, err := buildAgBinary(ctx, termDir, filepath.Join(scratchRoot, "bin"))
	if err != nil {
		rep.addCase("HOST-SETUP", "构建 ag 二进制", statusFailed, err.Error(), time.Now())
		rep.ExitCode = exitFail
		rep.ExitMeaning = exitMeaning(rep.ExitCode)
		rep.OK = false
		return modeOutcome{report: rep}
	}
	countShell, err := buildCountingShell(ctx, filepath.Join(scratchRoot, "countshell"))
	if err != nil {
		rep.addCase("HOST-SETUP", "构建子进程计数 shell", statusFailed, err.Error(), time.Now())
		rep.ExitCode = exitFail
		rep.ExitMeaning = exitMeaning(rep.ExitCode)
		rep.OK = false
		return modeOutcome{report: rep}
	}

	type platTarget struct {
		name      string
		shellKind string
		run       bool
		notRunWhy string
	}
	var targets []platTarget
	if runtime.GOOS == "windows" {
		targets = append(targets,
			platTarget{name: "windows-git-bash", shellKind: "bash", run: opts.shell == "" || opts.shell == "bash", notRunWhy: "--shell 指定为 " + opts.shell},
			platTarget{name: "linux-bash", shellKind: "bash", run: false, notRunWhy: "当前运行环境为 Windows"},
			platTarget{name: "linux-zsh", shellKind: "zsh", run: false, notRunWhy: "当前运行环境为 Windows"},
		)
	} else {
		targets = append(targets,
			platTarget{name: "windows-git-bash", shellKind: "bash", run: false, notRunWhy: "当前运行环境为 Linux"},
			platTarget{name: "linux-bash", shellKind: "bash", run: opts.shell == "" || opts.shell == "bash", notRunWhy: "--shell 指定为 " + opts.shell},
			platTarget{name: "linux-zsh", shellKind: "zsh", run: opts.shell == "" || opts.shell == "zsh", notRunWhy: "--shell 指定为 " + opts.shell},
		)
	}

	rep.HostVersions = map[string]string{}
	rep.ShellVersions = map[string]string{}
	rep.TimingsMS = map[string]int64{}

	if len(missingGlobal) > 0 {
		for _, m := range missingGlobal {
			rep.MissingDeps = appendUniqueStr(rep.MissingDeps, m)
		}
	}

	// 若 windows-git-bash 运行条件不满足 opts.shell==zsh 的情况，也如实说明未跑。
	specs := hostCaseList()
	rep.Notes = append(rep.Notes,
		"A10/A11/A16/A17/A18 属于协议、HTTP 失败与本地 Skill 索引契约，由 --offline 模式同名用例覆盖；A19 由 --installers 模式覆盖；A21 由根模块 TestAghFromProject 与独立 PTY 验收覆盖。",
		"所有模型请求仅发往 127.0.0.1 回环 testfake 服务，使用虚构 key fake-key-123；每次运行均使用隔离 HOME、隔离 Skill 目录与隔离实例桥接目录。",
	)
	if f := os.Getenv("AIGENTUM_VERIFY_CASES"); f != "" {
		rep.Notes = append(rep.Notes, "注意：本次设置了 AIGENTUM_VERIFY_CASES 过滤，仅运行匹配的用例，不可作为完整验收报告。")
	}

	for _, tg := range targets {
		if !tg.run {
			rep.UnrunPlatforms = append(rep.UnrunPlatforms, tg.name+" ("+tg.notRunWhy+")")
			rep.Platforms = append(rep.Platforms, PlatformResult{
				Platform: tg.name, Status: statusNotRun, Reason: tg.notRunWhy,
			})
			continue
		}
		platStart := time.Now()
		pr := PlatformResult{Platform: tg.name}
		platScratch := filepath.Join(scratchRoot, tg.name)
		_ = os.MkdirAll(platScratch, 0700)

		var shellPath string
		extraEnv := map[string]string{}
		if tg.shellKind == "bash" {
			shellPath = firstNonEmpty(opts.bash, os.Getenv("AIGENTUM_HOST_BASH"), locateBashExecutable())
			extraEnv["LANG"] = "C.UTF-8"
			extraEnv["LC_ALL"] = "C.UTF-8"
		} else {
			shellPath, extraEnv = locateZsh(opts)
		}
		extraEnv["TERM"] = "xterm-256color"
		if shellPath == "" {
			msg := fmt.Sprintf("%s 未找到（可用 --%s 或 AIGENTUM_HOST_%s 指定）", tg.shellKind, tg.shellKind, strings.ToUpper(tg.shellKind))
			pr.Status = statusEnvMiss
			pr.Reason = msg
			pr.Cases = appendPlatformSkippedCases(specs, statusEnvMiss, msg)
			rep.MissingDeps = appendUniqueStr(rep.MissingDeps, msg)
			rep.Platforms = append(rep.Platforms, pr)
			continue
		}
		if len(missingGlobal) > 0 {
			msg := "缺少全局宿主依赖: " + strings.Join(missingGlobal, "; ")
			pr.Status = statusEnvMiss
			pr.Reason = msg
			pr.Cases = appendPlatformSkippedCases(specs, statusEnvMiss, msg)
			rep.Platforms = append(rep.Platforms, pr)
			continue
		}
		if abs, aerr := filepath.Abs(shellPath); aerr == nil {
			shellPath = abs
		}

		skillRoot := filepath.Join(platScratch, "skills")
		_ = os.RemoveAll(skillRoot)
		if err := setupHostSkills(termDir, skillRoot); err != nil {
			rep.addCase("HOST-SETUP-SKILL-"+tg.shellKind, "准备隔离 Skill 目录", statusFailed, err.Error(), time.Now())
			pr.Status = statusFailed
			pr.Reason = err.Error()
			rep.Platforms = append(rep.Platforms, pr)
			continue
		}

		countFile := filepath.Join(platScratch, "count.log")
		_ = os.Remove(countFile)

		pe := &platformEnv{
			opts:       opts,
			termDir:    termDir,
			platName:   tg.name,
			scratch:    platScratch,
			agBin:      agBin,
			wezGUI:     wezGUI,
			wezCLI:     wezCLI,
			shellPath:  shellPath,
			shellKind:  tg.shellKind,
			countShell: countShell,
			countFile:  countFile,
			skillRoot:  skillRoot,
			extraEnv:   extraEnv,
		}

		// Linux 先做一次真实窗口探测，区分无图形会话与产品缺陷。
		if runtime.GOOS == "linux" && os.Getenv("AIGENTUM_VERIFY_SKIP_PROBE") == "" {
			cfg := pe.baseCfg("")
			h := filepath.Join(platScratch, "probehome")
			g, err := startGUI(ctx, guiLaunchOpts{
				agBin: agBin, wezCLI: wezCLI, cfg: cfg, homeRoot: h, shellOverride: "",
				extraEnv: pe.baseExtraEnv(), ps1: "PROBEPS1>",
			})
			if err != nil {
				var gse *guiStartError
				if errors.As(err, &gse) && gse.noGraphics {
					msg := "Linux 图形会话不可用（真实 WezTerm 窗口未能创建）: " + err.Error()
					rep.NoGraphics = appendUniqueStr(rep.NoGraphics, msg)
					pr.Status = statusEnvMiss
					pr.Reason = msg
					pr.Cases = appendPlatformSkippedCases(specs, statusEnvMiss, msg)
					rep.Platforms = append(rep.Platforms, pr)
					continue
				}
				rep.Notes = append(rep.Notes, fmt.Sprintf("%s 预探测未成功（交由 A01 判定为产品失败或环境原因）: %v", tg.name, err))
			} else {
				g.close()
			}
		}

		pr.ShellVersion = binaryVersion(ctx, shellPath, "--version")
		pr.HostVersion = binaryVersion(ctx, wezCLI, "--version")
		rep.ShellVersions[tg.name] = pr.ShellVersion
		rep.HostVersions[tg.name] = pr.HostVersion
		pr.TimingsMS = map[string]int64{}

		filter := os.Getenv("AIGENTUM_VERIFY_CASES")
		for _, spec := range specs {
			if filter != "" && !caseFilterMatch(filter, spec.id) {
				continue
			}
			start := time.Now()
			c := &caseCtx{
				pe: pe, id: spec.id,
				samples: map[string][]byte{}, timings: map[string]int64{},
			}
			fmt.Printf("[verify][%s] 运行 %s %s ...\n", tg.name, spec.id, spec.name)
			func() {
				defer func() {
					if r := recover(); r != nil {
						c.failf("用例 panic: %v", r)
					}
				}()
				spec.fn(c)
			}()
			c.finishSamples()
			for _, g := range c.guis {
				g.close()
			}
			elapsed := time.Since(start).Milliseconds()
			status := statusPassed
			if len(c.probs) > 0 {
				status = statusFailed
			}
			detail := strings.Join(c.probs, "\n")
			if status == statusPassed {
				detail = strings.Join(c.notes, "; ")
			} else if len(c.notes) > 0 {
				detail += "\n备注: " + strings.Join(c.notes, "; ")
			}
			cr := CaseResult{ID: spec.id, Name: spec.name, Status: status, Detail: detail, ElapsedMS: elapsed}
			pr.Cases = append(pr.Cases, cr)
			repCase := cr
			repCase.Detail = "[" + tg.name + "] " + repCase.Detail
			rep.Cases = append(rep.Cases, repCase)
			pr.TimingsMS[spec.id] = elapsed
			for k, v := range c.timings {
				pr.TimingsMS[spec.id+"_"+k] = v
				rep.TimingsMS[tg.name+"_"+spec.id+"_"+k] = v
			}
			for k, v := range c.samples {
				samples[k] = v
			}
			fmt.Printf("[verify][%s] %s -> %s (%d ms)\n", tg.name, spec.id, status, elapsed)
		}

		pr.TimingsMS["platform_total_ms"] = time.Since(platStart).Milliseconds()
		failedIDs := []string{}
		for _, cr := range pr.Cases {
			if cr.Status == statusFailed {
				failedIDs = append(failedIDs, cr.ID)
			}
		}
		if len(failedIDs) > 0 {
			pr.Status = statusFailed
			pr.Reason = "失败用例: " + strings.Join(failedIDs, ", ")
		} else if len(pr.Cases) == 0 && filter != "" {
			pr.Status = statusNotRun
			pr.Reason = "AIGENTUM_VERIFY_CASES 过滤后无匹配用例"
		} else {
			pr.Status = statusPassed
			pr.Reason = fmt.Sprintf("%d 项宿主 GUI 用例通过", len(pr.Cases))
		}
		rep.Platforms = append(rep.Platforms, pr)
	}

	// 同步保证平台级失败反映到顶层 Cases（computeExitCode 同时检查两者）。
	if rep.TimingsMS != nil && len(rep.TimingsMS) == 0 {
		rep.TimingsMS = nil
	}
	rep.ExitCode = computeExitCode(&rep, unrunBlocks(opts))
	// 当存在 env_missing 平台且当前平台范围已运行时，computeExitCode 已通过 MissingDeps/NoGraphics 返回 77。
	rep.OK = rep.ExitCode == exitPass
	rep.ExitMeaning = exitMeaning(rep.ExitCode)
	rep.FinishedAt = time.Now().UTC().Format(time.RFC3339Nano)
	return modeOutcome{report: rep, samples: samples}
}

func appendUniqueStr(list []string, s string) []string {
	for _, x := range list {
		if x == s {
			return list
		}
	}
	return append(list, s)
}

func appendPlatformSkippedCases(specs []caseSpec, status, reason string) []CaseResult {
	out := make([]CaseResult, 0, len(specs))
	for _, s := range specs {
		out = append(out, CaseResult{ID: s.id, Name: s.name, Status: status, Detail: reason})
	}
	return out
}

func caseFilterMatch(filter, id string) bool {
	for _, part := range strings.Split(filter, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		if id == part || strings.Contains(id, part) {
			return true
		}
	}
	return false
}

func hostCaseList() []caseSpec {
	return []caseSpec{
		{"A01", "无配置无密钥启动、中文空格目录、标签分栏、原 rc 与默认终端不改、不支持 Shell 回退", runHostA01},
		{"A02", "历史、补全、管道、Ctrl+C、复制搜索滚动、缩放调整、全屏 Vim 与交互读入不唤起 AI", runHostA02},
		{"A03", "深浅色/自定义配色/字号/无效主题热更新、Shell 不中断、混排与组合 Emoji", runHostA03},
		{"A04", "普通行逐字与快速输入 ：问题 未回车不触发、回车提交一次、？ 诊断与 Readline 编辑取消", runHostA04},
		{"A05", "半角/行中/前导空格/续行/heredoc/历史搜索不拦截、多行前缀粘贴回车拦截不执行不进历史", runHostA05},
		{"A06", "？ 诊断真实报错、三行末尾哨兵、无尾换行、成功空输出不回退旧错误", runHostA06},
		{"A07", "双窗格隔离、重复求助、清屏/内部操作不覆盖、未执行命令不取整屏、伪造事件与迟到回复", runHostA07},
		{"A08", "脱敏预览确认 y/d/Esc、超长输出限长、控制序列不上传、超时不自动整屏上传", runHostA08},
		{"A09", "建议自动填回下一条命令行与用户清行放弃、杂散按键不污染回填、非法建议拒绝、伪造正文指令不执行", runHostA09},
		{"A12", "只问写法、批准/拒绝/Tab 替代、实际启动次数与退出码准确、3 条命令与 6 轮预算边界", runHostA12},
		{"A13", "子进程 cwd/导出变量/引号参数/密钥剥离与父 Shell 状态隔离", runHostA13},
		{"A14", "流中取消、孙进程取消清理、命令超时、海量输出与关窗后子树无残留", runHostA14},
		{"A15", "离线一次性 ：/ 与 /skill- 候选回填/取消、窄窗口、/model 回车表单与 URL 归一化、显式与自动 Skill", runHostA15},
		{"A20", "完整演示路径、至少 3 次冷暖启动与取消计时、候选过滤、普通输入不拉起助手或扫描 Skill", runHostA20},
	}
}
