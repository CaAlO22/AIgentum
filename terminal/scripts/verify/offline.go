package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"aigentum/terminal/internal/agent"
	"aigentum/terminal/internal/bridge"
	"aigentum/terminal/internal/config"
	"aigentum/terminal/internal/provider"
	"aigentum/terminal/internal/skills"
	"aigentum/terminal/internal/testfake"
)

type captureFixture struct {
	ID       string   `json:"id"`
	Zone     string   `json:"zone"`
	Lines    []string `json:"lines"`
	Expected string   `json:"expected"`
	ExitCode int      `json:"exit_code"`
}

type casesFixture struct {
	Version  int                `json:"version"`
	Inputs   []bridge.CaseInput `json:"inputs"`
	Captures []captureFixture   `json:"captures"`
	Turns    []testfake.Turn    `json:"turns"`
}

type offlineState struct {
	ctx         context.Context
	termDir     string
	examplesDir string
	root        string
	guard       *envGuard
	lrt         *loopbackRT
	client      *provider.Client
	bash        string
	workDir     string
	skillRoot   string
	ix          *skills.Index
	countShell  string
	countFile   string
	baseCfg     config.Config
	agBin       string
	fixture     casesFixture
	cfgCounter  int64
}

func (es *offlineState) writeConfig(mutate func(*config.Config)) string {
	cfg := es.baseCfg
	if mutate != nil {
		mutate(&cfg)
	}
	n := atomic.AddInt64(&es.cfgCounter, 1)
	p := filepath.Join(es.root, "configs", fmt.Sprintf("cfg_%d.json", n))
	if err := writeJSONFile(p, cfg); err != nil {
		panic(err)
	}
	return p
}

func (es *offlineState) runsCount() int { return countLogLines(es.countFile) }

func runOffline(ctx context.Context, opts options, termDir, scratchRoot string) modeOutcome {
	start := time.Now()
	rep := baseReport("offline", "offline simulated-host bridge + production HTTP/UI/shell contract verification (NOT GUI pass)")
	rep.Notes = append(rep.Notes,
		"本结果使用可控宿主适配器（bridge.ServeSimulated / ExtractSimulatedZone）验证桥接契约，真实 HTTP 解析、UI 输入器、子进程执行与 Skill 加载均走生产代码，但不报告为 GUI 通过。",
		"所有模型请求仅发往本机 127.0.0.1 临时假服务，凭据为虚构值 fake-key-123；外部地址由 loopbackRT 立即拒绝。",
	)

	exDir := examplesDirFor(termDir)
	es := &offlineState{
		ctx: ctx, termDir: termDir, examplesDir: exDir, root: scratchRoot,
	}
	os.MkdirAll(scratchRoot, 0700)
	if opts.baseConfig != "" {
		es.baseCfg = loadTemplateConfig(opts.baseConfig)
	} else {
		es.baseCfg = loadTemplateConfig(filepath.Join(exDir, "config.json"))
	}

	rawCases, err := os.ReadFile(filepath.Join(exDir, "cases.json"))
	if err != nil {
		rep.addCase("OFF-SETUP", "读取离线验收样例", statusFailed, err.Error(), start)
		rep.ExitCode = exitFail
		rep.ExitMeaning = exitMeaning(rep.ExitCode)
		return modeOutcome{report: rep}
	}
	if err := json.Unmarshal(rawCases, &es.fixture); err != nil {
		rep.addCase("OFF-SETUP", "解析离线验收样例", statusFailed, err.Error(), start)
		rep.ExitCode = exitFail
		rep.ExitMeaning = exitMeaning(rep.ExitCode)
		return modeOutcome{report: rep}
	}

	// 隔离 HOME、XDG、应用私有目录与代理设置。
	sets, unsets := isolateHomeEnv(filepath.Join(scratchRoot, "isolated_home"))
	sets["HTTP_PROXY"] = ""
	sets["HTTPS_PROXY"] = ""
	sets["ALL_PROXY"] = ""
	sets["http_proxy"] = ""
	sets["https_proxy"] = ""
	sets["no_proxy"] = "127.0.0.1,localhost"
	sets["NO_PROXY"] = "127.0.0.1,localhost"
	es.guard = pushEnv(sets, unsets...)
	defer es.guard.restore()

	es.lrt = &loopbackRT{base: &http.Transport{Proxy: nil}}
	es.client = &provider.Client{HTTPClient: &http.Client{Transport: es.lrt, Timeout: 10 * time.Second}}
	origDefaultRT := http.DefaultTransport
	http.DefaultTransport = es.lrt
	defer func() {
		http.DefaultTransport = origDefaultRT
		es.lrt.closeIdle()
	}()

	es.bash = locateBashExecutable()
	if opts.bash != "" {
		es.bash = opts.bash
	}
	if es.bash == "" {
		rep.MissingDeps = append(rep.MissingDeps, "bash（离线固定命令子进程验证需要 bash）")
	} else {
		es.countShell, err = buildCountingShell(ctx, scratchRoot)
		if err != nil {
			rep.addCase("OFF-SETUP", "构建子进程计数包装器", statusFailed, err.Error(), start)
			rep.ExitCode = exitFail
			rep.ExitMeaning = exitMeaning(rep.ExitCode)
			return modeOutcome{report: rep}
		}
		es.countFile = filepath.Join(scratchRoot, "child_launches.log")
	}

	es.workDir = filepath.Join(scratchRoot, "工作目录 with spaces")
	os.MkdirAll(es.workDir, 0700)
	es.skillRoot = filepath.Join(scratchRoot, "isolated_skills")
	if err := copyDirTree(filepath.Join(exDir, "skills"), es.skillRoot); err != nil {
		rep.addCase("OFF-SETUP", "复制示例 Skill 到隔离目录", statusFailed, err.Error(), start)
		rep.ExitCode = exitFail
		rep.ExitMeaning = exitMeaning(rep.ExitCode)
		return modeOutcome{report: rep}
	}
	es.ix = skills.NewIndex([]string{es.skillRoot})

	setupStart := time.Now()
	es.baseCfg.Provider.URL = ""
	es.baseCfg.Provider.Model = ""
	es.baseCfg.Provider.APIKeyEnv = "AIGENTUM_TERMINAL_KEY"
	es.baseCfg.Skills.Roots = []string{es.skillRoot}
	es.baseCfg.Skills.Auto = true
	es.baseCfg.Host.Shell = es.bash

	cr := config.Load(es.writeConfig(func(c *config.Config) {
		c.Provider.URL = "http://127.0.0.1:1/v1/chat/completions"
		c.Provider.Model = "test-model"
	}))
	var setupErr error
	if len(es.fixture.Inputs) != 13 || len(es.fixture.Captures) != 3 || len(es.fixture.Turns) != 7 {
		setupErr = fmt.Errorf("样例规模不符：inputs=%d(想13) captures=%d(想3) turns=%d(想7)",
			len(es.fixture.Inputs), len(es.fixture.Captures), len(es.fixture.Turns))
	}
	sk, issues := es.ix.Refresh()
	if len(sk) != 2 || len(issues) != 0 {
		setupErr = errorsJoin(setupErr, fmt.Errorf("示例 Skill 应正好 2 个且无告警，实得 %d 个、issues=%+v", len(sk), issues))
	}
	for _, s := range sk {
		fiWant, e1 := os.Stat(es.skillRoot)
		fiGot, e2 := os.Stat(s.Root)
		rel, rerr := filepath.Rel(s.Root, s.Dir)
		sameRoot := e1 == nil && e2 == nil && os.SameFile(fiWant, fiGot)
		if !sameRoot || rerr != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			setupErr = errorsJoin(setupErr, fmt.Errorf("Skill 不在隔离目录内: skillRoot=%s root=%s dir=%s rel=%s", es.skillRoot, s.Root, s.Dir, rel))
		}
	}
	if len(cr.Errors) != 0 || !cr.Enabled() {
		setupErr = errorsJoin(setupErr, fmt.Errorf("改写后的示例配置应合法且启用模型: errors=%+v enabled=%v", cr.Errors, cr.Enabled()))
	}
	d := config.Default()
	if d.Limits.MaxCommands != 3 || d.Limits.MaxRequests != 6 || d.Limits.CommandTimeoutSeconds != 30 ||
		d.Limits.RequestTimeoutSeconds != 60 || d.Limits.ContextBytes != 16384 || !d.Skills.Auto || d.Provider.APIKeyEnv != "AIGENTUM_TERMINAL_KEY" {
		setupErr = errorsJoin(setupErr, fmt.Errorf("config.Default() 默认预算/超时/密钥变量不符合约定: %+v", d.Limits))
	}
	realHome, herr := os.UserHomeDir()
	wantHome := filepath.Join(scratchRoot, "isolated_home", "home")
	if herr != nil || filepath.Clean(realHome) != filepath.Clean(wantHome) {
		setupErr = errorsJoin(setupErr, fmt.Errorf("os.UserHomeDir 未隔离: %s (%v)，期望 %s", realHome, herr, wantHome))
	}
	if es.bash != "" {
		es.agBin, err = buildAgBinary(ctx, termDir, filepath.Join(scratchRoot, "bin"))
		if err != nil {
			setupErr = errorsJoin(setupErr, err)
		}
	}
	if setupErr != nil {
		rep.addCase("OFF-SETUP", "构建真实 ag、隔离 HOME/目录、导入示例配置与恰好 2 个 Skill", statusFailed, setupErr.Error(), setupStart)
	} else {
		rep.addCase("OFF-SETUP", "构建真实 ag、隔离 HOME/目录、导入示例配置与恰好 2 个 Skill", statusPassed, "skills=2 roots=仅隔离临时目录 defaults(3命令/6请求/30s/60s/16KiB) OK", setupStart)
	}

	if es.bash == "" || es.agBin == "" {
		for _, item := range []struct{ id, name string }{
			{"OFF-DOCTOR", "doctor 契约"}, {"OFF-INPUTS", "输入样例"}, {"OFF-CAPTURES", "captures 边界与桥接拒绝"},
			{"OFF-TURNS", "7 条 turns"}, {"OFF-A10", "A10 协议"}, {"OFF-A11", "A11 错误处理"}, {"OFF-A12-A14", "A13/A14 子进程"},
			{"OFF-A16-A18", "A16-A18 Skill"},
		} {
			rep.addCase(item.id, item.name, statusEnvMiss, "缺少 bash 或 ag 构建失败", time.Now())
		}
		finishReport(&rep)
		return modeOutcome{report: rep}
	}

	// 子进程计数环境（runner.StripEnv 不会剥离 VERIFY_*）。
	cg := pushEnv(map[string]string{
		"VERIFY_COUNT_FILE":     es.countFile,
		"VERIFY_REAL_SHELL":     es.bash,
		"AIGENTUM_TERMINAL_KEY": "fake-key-123",
	})
	defer cg.restore()

	runOfflineDoctor(es, &rep)
	runOfflineInputs(es, &rep)
	runOfflineCapturesAndBridge(es, &rep)
	runOfflineTurns(es, &rep)
	runOfflineUI(es, &rep)
	runOfflineA10(es, &rep)
	runOfflineA11(es, &rep)
	runOfflineRunner(es, &rep)
	runOfflineSkills(es, &rep)

	rep.ManualReview = append(rep.ManualReview,
		"真实输入法（IME）预编辑串与候选框定位（离线模拟输入不覆盖）",
		"字体字重、彩色 Emoji 视觉回退主观效果",
	)
	if blocked := es.lrt.blockedList(); len(blocked) > 0 {
		rep.Notes = append(rep.Notes, fmt.Sprintf("loopbackRT 主动拦截的外部请求（已计入预期拦截）: %d 次", len(blocked)))
	}
	finishReport(&rep)
	rep.TimingsMS = map[string]int64{"total_offline_ms": time.Since(start).Milliseconds()}
	samples := map[string][]byte{}
	if rep.ExitCode != exitPass {
		samples["cases_failed.txt"] = []byte(failedCasesSummary(rep.Cases))
	}
	return modeOutcome{report: rep, samples: samples}
}

func finishReport(rep *Report) {
	rep.ExitCode = computeExitCode(rep, false)
	rep.OK = rep.ExitCode == exitPass
	rep.ExitMeaning = exitMeaning(rep.ExitCode)
}

func errorsJoin(a, b error) error {
	if a == nil {
		return b
	}
	if b == nil {
		return a
	}
	return fmt.Errorf("%v; %w", a, b)
}

func loadTemplateConfig(path string) config.Config {
	b, err := os.ReadFile(path)
	if err != nil {
		panic(fmt.Sprintf("读取配置模板失败: %v", err))
	}
	cfg := config.Default()
	if err := json.Unmarshal(b, &cfg); err != nil {
		panic(fmt.Sprintf("解析配置模板失败: %v", err))
	}
	return cfg
}

func failedCasesSummary(cases []CaseResult) string {
	var b strings.Builder
	for _, c := range cases {
		if c.Status == statusFailed || c.Status == statusEnvMiss {
			fmt.Fprintf(&b, "[%s] %s (%s): %s\n", c.Status, c.ID, c.Name, c.Detail)
		}
	}
	return b.String()
}

func (es *offlineState) lpURL(srv *testfake.Server) string { return srv.URLValue() }

func (es *offlineState) agentCfg(url string) config.Config {
	cfg := es.baseCfg
	cfg.Provider.URL = url
	cfg.Provider.Model = "test-model"
	cfg.Provider.APIKeyEnv = "AIGENTUM_TERMINAL_KEY"
	cfg.Skills.Roots = []string{es.skillRoot}
	cfg.Skills.Auto = true
	return cfg
}

func runOfflineDoctor(es *offlineState, rep *Report) {
	start := time.Now()
	var problems []string

	stubDir := filepath.Join(es.root, "stub_wezterm")
	guiName, cliName := "wezterm-gui", "wezterm"
	if runtime.GOOS == "windows" {
		guiName += ".exe"
		cliName += ".exe"
	}
	stubSrc := filepath.Join(es.root, "stubwez-src")
	os.MkdirAll(stubSrc, 0700)
	os.WriteFile(filepath.Join(stubSrc, "main.go"), []byte("package main\nimport \"fmt\"\nfunc main(){ fmt.Println(\"wezterm 20240203-110809-5046fc22\") }\n"), 0600)
	os.WriteFile(filepath.Join(stubSrc, "go.mod"), []byte("module verifytmp\n\ngo 1.26\n"), 0600)
	stubBin := filepath.Join(stubSrc, "stub")
	if runtime.GOOS == "windows" {
		stubBin += ".exe"
	}
	buildCmd := exec.CommandContext(es.ctx, "go", "build", "-o", stubBin, ".")
	buildCmd.Dir = stubSrc
	buildCmd.Env = setEnvList(setEnvList(os.Environ(), "GOTOOLCHAIN", "local"), "GOPROXY", "off")
	if b, err := buildCmd.CombinedOutput(); err != nil {
		problems = append(problems, fmt.Sprintf("构建 WezTerm 版本桩失败: %v %s", err, tailStr(string(b), 400)))
	} else {
		os.MkdirAll(stubDir, 0700)
		b, _ := os.ReadFile(stubBin)
		os.WriteFile(filepath.Join(stubDir, guiName), b, 0755)
		os.WriteFile(filepath.Join(stubDir, cliName), b, 0755)
	}

	runDoctor := func(name string, cfgPath string, extraEnv map[string]string, wantRC int, check func(map[string]any, string)) {
		cmd := exec.CommandContext(es.ctx, es.agBin, "doctor", "--json", "--config", cfgPath)
		env := append([]string{}, os.Environ()...)
		for k, v := range extraEnv {
			env = setEnvList(env, k, v)
		}
		// 保证外部 PATH 查找不会误撞真实安装的 WezTerm。
		env = setEnvList(env, "PATH", filepath.Join(es.root, "empty_path"))
		env = setEnvList(env, "AIGENTUM_WEZTERM", "")
		cmd.Env = env
		cmd.Dir = es.workDir
		var outBuf, errBuf strings.Builder
		cmd.Stdout = &outBuf
		cmd.Stderr = &errBuf
		err := cmd.Run()
		rc := 0
		if err != nil {
			var ee *exec.ExitError
			if errors.As(err, &ee) {
				rc = ee.ExitCode()
			} else {
				problems = append(problems, name+": 进程运行错误 "+err.Error())
				return
			}
		}
		raw := outBuf.String()
		if rc != wantRC {
			problems = append(problems, fmt.Sprintf("%s: doctor 退出码=%d 期望 %d stderr=%s", name, rc, wantRC, tailStr(errBuf.String(), 300)))
		}
		var m map[string]any
		if uerr := json.Unmarshal([]byte(raw), &m); uerr != nil {
			problems = append(problems, fmt.Sprintf("%s: doctor --json 非合法 JSON: %v", name, uerr))
			return
		}
		for _, k := range []string{"ok", "version", "os", "arch", "host", "shell", "config", "theme", "skills", "provider", "capture", "checks"} {
			if _, ok := m[k]; !ok {
				problems = append(problems, name+": doctor JSON 缺少字段 "+k)
			}
		}
		if strings.Contains(raw, "fake-key-123") || strings.Contains(errBuf.String(), "fake-key-123") {
			problems = append(problems, name+": doctor 输出泄漏了模型密钥")
		}
		if check != nil {
			check(m, raw)
		}
	}

	// 1. 无模型 + stub 宿主 + 明确 bash：doctor 退出 0。
	cfgNoModel := es.writeConfig(func(c *config.Config) {
		c.Provider.URL = ""
		c.Provider.Model = ""
		c.Host.WezTerm = filepath.Join(stubDir, guiName)
		c.Host.Shell = es.bash
	})
	runDoctor("无模型可用", cfgNoModel, map[string]string{"AIGENTUM_TERMINAL_KEY": ""}, 0, func(m map[string]any, _ string) {
		if m["ok"] != true {
			problems = append(problems, "无模型但宿主与配置正常时 doctor.ok 应为 true")
		}
		p, _ := m["provider"].(map[string]any)
		if p["enabled"] != false {
			problems = append(problems, "未配置模型时 provider.enabled 应为 false")
		}
		sk, _ := m["skills"].(map[string]any)
		if sk["count"] != float64(2) {
			problems = append(problems, fmt.Sprintf("doctor skills.count=%v 期望 2", sk["count"]))
		}
	})

	// 2. 有密钥时只显示 api_key_set=true，不回显密钥原文。
	cfgWithKey := es.writeConfig(func(c *config.Config) {
		c.Provider.URL = "http://127.0.0.1:9/v1/chat/completions"
		c.Provider.Model = "test-model"
		c.Provider.APIKeyEnv = "AIGENTUM_TERMINAL_KEY"
		c.Host.WezTerm = filepath.Join(stubDir, guiName)
		c.Host.Shell = es.bash
	})
	runDoctor("密钥只报存在性", cfgWithKey, map[string]string{"AIGENTUM_TERMINAL_KEY": "fake-key-123"}, 0, func(m map[string]any, _ string) {
		p, _ := m["provider"].(map[string]any)
		if p["api_key_set"] != true {
			problems = append(problems, "已设置环境变量时 provider.api_key_set 应为 true")
		}
	})

	// 3. 宿主路径不存在 -> rc 1 且 ok=false。
	cfgBadHost := es.writeConfig(func(c *config.Config) {
		c.Host.WezTerm = filepath.Join(es.root, "不存在的目录", "no-wezterm")
		c.Host.Shell = es.bash
	})
	runDoctor("缺宿主", cfgBadHost, nil, 1, func(m map[string]any, _ string) {
		if m["ok"] != false {
			problems = append(problems, "缺宿主时 doctor.ok 应为 false")
		}
	})

	// 4. 显式配置损坏 -> rc 1 且 config.valid=false。
	badJSON := filepath.Join(es.root, "broken_config.json")
	os.WriteFile(badJSON, []byte("{ 这不是合法 JSON \n"), 0600)
	cmd := exec.CommandContext(es.ctx, es.agBin, "doctor", "--json", "--config", badJSON)
	cmd.Dir = es.workDir
	b, _ := cmd.CombinedOutput()
	var cm map[string]any
	json.Unmarshal(b, &cm)
	cfgRep, _ := cm["config"].(map[string]any)
	if cm["ok"] != false || cfgRep["valid"] != false {
		problems = append(problems, fmt.Sprintf("损坏配置 doctor 应报 ok=false config.valid=false，实得 %s", tailStr(string(b), 400)))
	}

	if len(problems) > 0 {
		rep.addCase("OFF-DOCTOR", "doctor --json 字段、退出码、无模型可用、密钥不泄漏与配置损坏指引", statusFailed, strings.Join(problems, "; "), start)
	} else {
		rep.addCase("OFF-DOCTOR", "doctor --json 字段、退出码、无模型可用、密钥不泄漏与配置损坏指引", statusPassed, "4 组 doctor 子检查全部符合契约", start)
	}
}

func runOfflineInputs(es *offlineState, rep *Report) {
	start := time.Now()
	srv := testfake.NewStatic([]testfake.Event{{Answer: "不应被调用"}})
	defer srv.Close()
	runs0 := es.runsCount()
	var problems []string

	for i, c := range es.fixture.Inputs {
		s := bridge.SimulateCase(c, es.ix)
		if s.Mode != c.Mode {
			problems = append(problems, fmt.Sprintf("inputs[%d] mode=%s 期望 %s", i, s.Mode, c.Mode))
		}
		if c.Mode != "shell" && c.Body != "" && s.Body != c.Body {
			problems = append(problems, fmt.Sprintf("inputs[%d] body=%q 期望 %q", i, s.Body, c.Body))
		}
		if c.Mode == "shell" && s.Buffer == "" && c.Text != "" {
			problems = append(problems, fmt.Sprintf("inputs[%d] shell Buffer 为空", i))
		}
		if c.Query != "" && s.Query != c.Query {
			problems = append(problems, fmt.Sprintf("inputs[%d] query=%q 期望 %q", i, s.Query, c.Query))
		}
		if c.Matches != nil && !reflect.DeepEqual(s.Matches(es.ix), c.Matches) {
			problems = append(problems, fmt.Sprintf("inputs[%d] matches=%v 期望 %v", i, s.Matches(es.ix), c.Matches))
		}
		if c.Matches != nil && len(s.MatchIDs) != len(c.Matches) {
			problems = append(problems, fmt.Sprintf("inputs[%d] MatchIDs=%v 与候选数不符", i, s.MatchIDs))
		}
		if s.Submitted {
			problems = append(problems, fmt.Sprintf("inputs[%d] 未按 Enter 却已 Submitted", i))
		}
	}

	// 状态机补充边界。
	s := bridge.NewInputState("")
	s.TypeText("：", es.ix)
	if s.Enter(es.ix) || s.Submitted {
		problems = append(problems, "空：按 Enter 不应提交")
	}
	s.TypeText("查一下", es.ix)
	s.Escape() // ask 模式 Esc -> CtrlC 回 shell
	if s.Mode != "shell" || s.Body != "" || s.Buffer != "" {
		problems = append(problems, "ask 模式 Esc 应清空并回到普通 shell 编辑")
	}

	p := bridge.NewInputState("")
	p.TypeText("：/skill-摘要", es.ix)
	if p.Enter(es.ix) || p.Submitted {
		problems = append(problems, "候选弹窗按 Enter 只应补全不应提交")
	}
	if p.ChosenSkillID == "" || p.Mode != "ask" || !strings.HasPrefix(p.Body, "/skill-") || strings.HasSuffix(p.Body, "\n") {
		problems = append(problems, fmt.Sprintf("候选补全后应绑定 Skill ID 并保留可编辑参数位: mode=%s body=%q id=%q", p.Mode, p.Body, p.ChosenSkillID))
	}
	chosenID := p.ChosenSkillID
	p.TypeText("补充参数", es.ix)
	if !p.Enter(es.ix) || !p.Submitted || p.ChosenSkillID != chosenID || !strings.Contains(p.Body, "补充参数") {
		problems = append(problems, "补全后编辑参数再 Enter 应提交一次且保留所选 Skill")
	}
	if p.Enter(es.ix) {
		problems = append(problems, "已提交草稿重复 Enter 不应再次提交")
	}

	pop := bridge.NewInputState("")
	pop.TypeText("：/", es.ix)
	if pop.Mode != "ext" || len(pop.ExtMatches()) != 2 {
		problems = append(problems, fmt.Sprintf("：/ 只应进入扩展模式（2 个扩展项）: mode=%s ext=%d", pop.Mode, len(pop.ExtMatches())))
	}
	pop.Escape()
	if pop.PopupOpen || pop.Mode == "shell" {
		problems = append(problems, "候选打开时第一次 Esc 应只关闭候选弹窗而不丢弃草稿")
	}
	pop.Escape()
	if pop.Mode != "shell" || pop.Buffer != "" {
		problems = append(problems, "弹窗关闭后再次 Esc 应退出助手草稿回普通行")
	}

	mcState := bridge.NewInputState("")
	mcState.TypeText("：/model", es.ix)
	if mcState.Mode != "ext" || !mcState.Enter(es.ix) || !mcState.ModelConfig || mcState.ModelConfigArgs != "" {
		problems = append(problems, fmt.Sprintf("：/model 应请求模型配置而不提交聊天: %+v", mcState))
	}
	onlyExt := bridge.NewInputState("")
	onlyExt.TypeText("：/zzz_unknown", es.ix)
	if onlyExt.Enter(es.ix) || onlyExt.Submitted {
		problems = append(problems, "未知扩展子命令不应作为问题提交")
	}

	pend := bridge.NewInputState("")
	pend.Paste("：/skill-brief-output 不自动提交\n第二行", es.ix)
	if pend.Mode != "pending" || !pend.PendingPaste || pend.PendingMode != "ask" {
		problems = append(problems, fmt.Sprintf("多行粘贴应以 pending 等待确认: mode=%s pending=%v", pend.Mode, pend.PendingPaste))
	}
	if srv.Count() != 0 || es.runsCount() != runs0 {
		problems = append(problems, fmt.Sprintf("所有未确认输入产生了网络(%d)或子进程(%d)行为", srv.Count(), es.runsCount()-runs0))
	}

	if len(problems) > 0 {
		rep.addCase("OFF-INPUTS", fmt.Sprintf("%d 条 inputs 样例与输入状态机边界（0 请求 0 执行）", len(es.fixture.Inputs)), statusFailed, strings.Join(problems, "; "), start)
	} else {
		n := len(es.fixture.Inputs)
		rep.addCase("OFF-INPUTS", fmt.Sprintf("%d 条 inputs 样例与输入状态机边界（0 请求 0 执行）", n), statusPassed, fmt.Sprintf("%d/%d fixture 匹配，扩展/skill-/model/Esc/Tab/粘贴/二次提交边界通过，HTTP=0 子进程=0", n, n), start)
	}
}

// bridgeCapture 通过真实 Bridge.Submit + ServeSimulated + ExtractSimulatedZone 完成一次桥接采集。
func bridgeCapture(b *bridge.Bridge, base bridge.Record, lines []string, startY, endY, nextPromptY int, buggy bool, buggyCompensate bool, nextPromptText string) (bridge.Record, error) {
	zoneEnd := endY
	if buggyCompensate {
		zoneEnd = endY + 1
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	return b.Submit(ctx, base, func(reqID string) error {
		ok := b.ServeSimulated(reqID, base.PaneID, base.SessionID, base.Seq, time.Now().UnixMilli(), func() (string, string) {
			return bridge.ExtractSimulatedZone(lines, startY, zoneEnd, nextPromptY, buggy, nextPromptText)
		})
		if !ok {
			return errors.New("ServeSimulated 拒绝服务")
		}
		return nil
	})
}

func extractMessagesText(raw []byte) string {
	var body struct {
		Messages []struct {
			Role    string `json:"role"`
			Content string `json:"content"`
		} `json:"messages"`
	}
	json.Unmarshal(raw, &body)
	var sb strings.Builder
	for _, m := range body.Messages {
		sb.WriteString(m.Content)
		sb.WriteByte('\n')
	}
	return sb.String()
}

func runOfflineCapturesAndBridge(es *offlineState, rep *Report) {
	start := time.Now()
	var problems []string

	for idx, c := range es.fixture.Captures {
		prevSent1 := "PREV_OUTPUT_SENTINEL_DO_NOT_SEND"
		prevSent2 := "PREV_CMD_SENTINEL_DO_NOT_SEND"
		nextSent := "NEXT_PROMPT_SENTINEL"
		nextCmdSent := "NEXT_PROMPT_TYPED_SENTINEL"
		lines := append([]string{prevSent1, prevSent2}, c.Lines...)
		lines = append(lines, nextSent, nextCmdSent)
		startY := 2
		endY := startY + len(c.Lines) - 1 // 含最后一行（语义区 end_y 约定按 ExtractSimulatedZone 切片）
		nextPromptY := startY + len(c.Lines)

		fixedOut, fixedCap := bridge.ExtractSimulatedZone(lines, startY, endY, nextPromptY, false, nextSent)
		if fixedCap != bridge.CaptureComplete || fixedOut != c.Expected {
			problems = append(problems, fmt.Sprintf("%s 正确宿主提取 out=%q 期望 %q cap=%s", c.ID, fixedOut, c.Expected, fixedCap))
		}
		buggyOut, _ := bridge.ExtractSimulatedZone(lines, startY, endY, nextPromptY, true, nextSent)
		if len(c.Lines) > 0 && buggyOut == c.Expected {
			problems = append(problems, c.ID+": 漏末行宿主模拟未表现出漏末行")
		}
		compOut, compCap := bridge.ExtractSimulatedZone(lines, startY, endY+1, nextPromptY, true, nextSent)
		if compCap != bridge.CaptureComplete || compOut != c.Expected {
			problems = append(problems, fmt.Sprintf("%s 补偿 endY+1 后结果不符: %q vs %q", c.ID, compOut, c.Expected))
		}
		// 无上界提示符区域时若越界把提示符文本读进来，必须判 unavailable 而非上传。
		corruptLines := append(append([]string{}, c.Lines...), nextSent)
		_, badCap := bridge.ExtractSimulatedZone(corruptLines, 0, len(c.Lines), -1, false, nextSent)
		if len(c.Lines) > 0 && badCap != bridge.CaptureUnavailable {
			problems = append(problems, c.ID+": 损坏区域含下一提示符时应判 unavailable")
		}

		// 三种退出状态：fixture 自身、0（若非0则额外测）、nil（unknown）。
		exitVals := []*int{}
		ec := c.ExitCode
		exitVals = append(exitVals, &ec)
		if c.ExitCode != 0 {
			zero := 0
			exitVals = append(exitVals, &zero)
		}
		exitVals = append(exitVals, nil)

		for _, ex := range exitVals {
			// 同步受控桥接采集。
			bridgeDir := filepath.Join(es.root, "bridge_cap", fmt.Sprintf("%s_%d", c.ID, idx))
			b, berr := bridge.New(bridgeDir, "instverify01")
			if berr != nil {
				problems = append(problems, berr.Error())
				continue
			}
			base := bridge.Record{
				V: 1, SessionID: "sess_cap_01", PaneID: "7", Seq: 42,
				Shell: "bash", CWD: es.workDir, Command: "ls ./missing", ExitCode: ex,
			}
			if c.Zone == "single" {
				base.Command = "cat ./missing"
			} else if c.Zone == "empty" {
				base.Command = "true"
			}
			// 同桥接目录写入另一会话/窗格的记录（含 OTHER_PANE_SENTINEL），不得被本窗格读到。
			otherEC := 9
			b.WriteShellRecord(bridge.Record{
				V: 1, SessionID: "other_session_99", PaneID: "99", Seq: 99,
				Shell: "bash", CWD: es.workDir, Command: "echo other", ExitCode: &otherEC, Capture: bridge.CaptureComplete,
			})
			os.WriteFile(filepath.Join(bridgeDir, "decoy.txt"), []byte("OTHER_PANE_SENTINEL"), 0600)

			capRec, capErr := bridgeCapture(b, base, lines, startY, endY, nextPromptY, false, false, nextSent)
			if capErr != nil || capRec.Output != c.Expected || capRec.Command != base.Command || capRec.ExitCode == nil && ex != nil || (ex != nil && capRec.ExitCode != nil && *ex != *capRec.ExitCode) {
				problems = append(problems, fmt.Sprintf("%s(ex=%v) 桥接采集结果异常: out=%q err=%v", c.ID, derefInt(ex, -1), capRec.Output, capErr))
				continue
			}
			if strings.Contains(capRec.Output, prevSent1) || strings.Contains(capRec.Output, nextSent) {
				problems = append(problems, c.ID+": 哨兵混入采集输出")
			}

			// 把采集到的记录送入生产 agent.Run 诊断，核对模型实际收到的消息。
			srv := testfake.NewRaw(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				fmt.Fprint(w, "data: {\"id\":\"chatcmpl-v\",\"object\":\"chat.completion.chunk\",\"created\":1,\"model\":\"test-model\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"已看到诊断材料\"},\"finish_reason\":null}]}\n\n")
				fmt.Fprint(w, "data: {\"id\":\"chatcmpl-v\",\"object\":\"chat.completion.chunk\",\"created\":1,\"model\":\"test-model\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n")
				fmt.Fprint(w, "data: [DONE]\n\n")
			})
			cfg := es.agentCfg(srv.URLValue())
			recCopy := capRec
			res := agent.Run(es.ctx, cfg, es.ix, es.client, agent.Callbacks{}, agent.Request{
				Mode: "diagnose", Body: "请解释", Shell: es.bash, ShellKind: "bash",
				PaneID: "7", SessionID: "sess_cap_01", CWD: es.workDir, Record: &recCopy, CurrentCWD: es.workDir,
			})
			srv.Close()
			if res.Kind != "answer" || res.CommandsRun != 0 || srv.Count() != 1 {
				problems = append(problems, fmt.Sprintf("%s 诊断运行异常 kind=%s runs=%d http=%d", c.ID, res.Kind, res.CommandsRun, srv.Count()))
			}
			msgText := extractMessagesText(srv.Requests()[0])
			for _, banned := range []string{prevSent1, prevSent2, nextSent, nextCmdSent, "OTHER_PANE_SENTINEL", "fake-key-123"} {
				if strings.Contains(msgText, banned) {
					problems = append(problems, fmt.Sprintf("%s(ex=%v) 模型请求混入哨兵/密钥 %s", c.ID, derefInt(ex, -1), banned))
				}
			}
			wantExit := "退出状态: unknown"
			if ex != nil {
				wantExit = fmt.Sprintf("退出状态: %d", *ex)
			}
			if !strings.Contains(msgText, wantExit) || !strings.Contains(msgText, base.Command) {
				problems = append(problems, fmt.Sprintf("%s(ex=%v) 请求缺少正确命令或退出状态: 期望 %s", c.ID, derefInt(ex, -1), wantExit))
			}
			if c.Expected != "" && !strings.Contains(msgText, c.Expected) {
				problems = append(problems, fmt.Sprintf("%s(ex=%v) 请求缺少期望末行/输出 %q", c.ID, derefInt(ex, -1), c.Expected))
			}
			if c.ID == "empty" && strings.Contains(msgText, "LAST_SENTINEL") {
				problems = append(problems, "空输出诊断串入了旧命令输出")
			}
		}
	}

	// A08 桥接拒绝伪造、重放、跨窗格、错配响应与超时。
	bdir := filepath.Join(es.root, "bridge_negative")
	nb, _ := bridge.New(bdir, "instverify02")
	mkBase := func() bridge.Record {
		one := 1
		return bridge.Record{V: 1, SessionID: "sess_neg_001", PaneID: "3", Seq: 8, Shell: "bash", CWD: es.workDir, Command: "false", ExitCode: &one}
	}
	// 1) ServeSimulated 拒绝 seq=0 / 错会话 / 错窗格，且不调用 extractor。
	for _, bad := range []struct {
		name       string
		pane, sess string
		seq        int64
	}{
		{"错窗格", "4", "sess_neg_001", 8},
		{"错会话", "3", "sess_other_9", 8},
		{"零序号", "3", "sess_neg_001", 0},
	} {
		base := mkBase()
		ctx, cancel := context.WithTimeout(es.ctx, 150*time.Millisecond)
		_, err := nb.Submit(ctx, base, func(reqID string) error {
			// 先放一份正常 req 供后续重放测试的场景另行做；此处直接调 ServeSimulated 应返回 false。
			ok := nb.ServeSimulated(reqID, bad.pane, bad.sess, bad.seq, time.Now().UnixMilli(), func() (string, string) {
				return "ATTACKER_OTHER_PANE_OUTPUT", bridge.CaptureComplete
			})
			if ok {
				problems = append(problems, bad.name+": ServeSimulated 不应接受非法目标")
			}
			return nil
		})
		cancel()
		if err == nil {
			problems = append(problems, bad.name+": 被拒绝后 Submit 应返回超时错误而非伪造内容")
		}
	}

	// 2) 重放同一 reqID：第一次成功，第二次必须 false。
	base := mkBase()
	firstErr := error(nil)
	replayOK := false
	_, subErr := nb.Submit(es.ctx, base, func(reqID string) error {
		firstErr = func() error {
			if !nb.ServeSimulated(reqID, base.PaneID, base.SessionID, base.Seq, time.Now().UnixMilli(), func() (string, string) {
				return "REAL_FIRST_OUTPUT", bridge.CaptureComplete
			}) {
				return errors.New("首次服务失败")
			}
			if nb.ServeSimulated(reqID, base.PaneID, base.SessionID, base.Seq, time.Now().UnixMilli(), func() (string, string) {
				return "REPLAY_OUTPUT", bridge.CaptureComplete
			}) {
				replayOK = true
			}
			return nil
		}()
		return firstErr
	})
	if firstErr != nil || subErr != nil || replayOK {
		problems = append(problems, fmt.Sprintf("重放/首次服务结果异常 first=%v sub=%v replayOK=%v", firstErr, subErr, replayOK))
	}

	// 3) 伪造 res 文件但 pane_id 不匹配 -> Submit 报错且不返回输出。
	base3 := mkBase()
	base3.Seq = 10
	forgeDone := make(chan error, 1)
	go func() {
		_, err := nb.Submit(es.ctx, base3, nil)
		forgeDone <- err
	}()
	var rid string
	for i := 0; i < 50; i++ {
		fs, _ := filepath.Glob(filepath.Join(bdir, "req_*.json"))
		if len(fs) > 0 {
			rid = strings.TrimSuffix(strings.TrimPrefix(filepath.Base(fs[0]), "req_"), ".json")
			break
		}
		time.Sleep(3 * time.Millisecond)
	}
	if rid == "" {
		problems = append(problems, "未找到用于错配响应测试的 req 文件")
	} else {
		badResp, _ := json.Marshal(bridge.CaptureResponse{
			RequestID: rid, InstanceID: "instverify02", PaneID: "999", SessionID: "sess_neg_001",
			Seq: 10, Output: "FORGED_PANE_OUTPUT", Capture: bridge.CaptureComplete,
		})
		os.WriteFile(filepath.Join(bdir, "res_"+rid+".json"), badResp, 0600)
		err := <-forgeDone
		if err == nil || !strings.Contains(err.Error(), "不匹配") {
			problems = append(problems, fmt.Sprintf("错配 pane_id 的响应未被拒绝: err=%v", err))
		}
	}

	// 4) 超时返回 CaptureUnavailable 且 Output 为空。
	nb.Timeout = 120 * time.Millisecond
	toutRec, toutErr := nb.Submit(es.ctx, mkBase(), func(string) error { return nil })
	if toutErr == nil || toutRec.Capture != bridge.CaptureUnavailable || toutRec.Output != "" {
		problems = append(problems, fmt.Sprintf("桥接超时未返回 unavailable+空输出: cap=%s out=%q err=%v", toutRec.Capture, toutRec.Output, toutErr))
	}

	// 5) SanitizeRecord 脱敏、去 ANSI/双向控制、UTF-8 安全截断、FormatContext 限长。
	big := strings.Repeat("中文ABC🙂", 9000) + "\x1b[31mRED\x1b[0m token=" + "fake-key-123" + " \u202egnp.exe"
	secretR := bridge.Record{
		V: 1, SessionID: "sess_sec_01", PaneID: "1", Seq: 2, Shell: "bash", CWD: es.workDir,
		Command: "echo \x1b[32mok\x1b[0m", ExitCode: nil, Output: big, Capture: bridge.CaptureComplete,
	}
	clean, redacted := bridge.SanitizeRecord(secretR, 16384, "fake-key-123")
	if !redacted || strings.Contains(clean.Output, "fake-key-123") || strings.Contains(clean.Command, "\x1b") || strings.Contains(clean.Output, "\x1b[31m") {
		problems = append(problems, "SanitizeRecord 未脱敏密钥或未清理 ANSI")
	}
	if !clean.Truncated || clean.Capture != bridge.CapturePartial || !utf8.ValidString(clean.Output) || len(clean.Output) > 16384+32 {
		problems = append(problems, fmt.Sprintf("超长 UTF-8 截断异常 truncated=%v cap=%s valid=%v len=%d", clean.Truncated, clean.Capture, utf8.ValidString(clean.Output), len(clean.Output)))
	}
	fctx := bridge.FormatContext(clean, filepath.Join(es.workDir, "子目录已变化"), 2048)
	if len(fctx) > 2048+32 || !strings.Contains(fctx, "当前目录已变为") || !strings.Contains(fctx, "退出状态: unknown") {
		problems = append(problems, "FormatContext 未标注目录变化或未限长")
	}
	cleanTwo, redTwo := bridge.SanitizeRecord(bridge.Record{Command: "echo api_key=supersecret123456"}, 1000)
	if !redTwo || strings.Contains(cleanTwo.Command, "supersecret123456") {
		problems = append(problems, "命令中的 KEY=VALUE 凭据未脱敏")
	}

	if len(problems) > 0 {
		rep.addCase("OFF-CAPTURES", "captures 正确/漏末行宿主、哨兵、三种退出码与 A08 桥接伪造/超时/脱敏", statusFailed, strings.Join(problems, "; "), start)
	} else {
		rep.addCase("OFF-CAPTURES", "captures 正确/漏末行宿主、哨兵、三种退出码与 A08 桥接伪造/超时/脱敏", statusPassed, "3 组 capture × 多退出码经真实 Bridge.Submit+生产 agent 验证；伪造/重放/跨窗格/超时拒绝与脱敏限长全部通过", start)
	}
}

func stripFirstPrefixRune(s string) string {
	s = strings.TrimLeft(s, " \t\r\n")
	if s == "" {
		return ""
	}
	r := []rune(s)
	switch r[0] {
	case '：', '？', ':', '?':
		return string(r[1:])
	}
	return s
}

func runOfflineTurns(es *offlineState, rep *Report) {
	start := time.Now()
	captures := map[string]captureFixture{}
	for _, c := range es.fixture.Captures {
		captures[c.ID] = c
	}
	srv := testfake.NewTurns(es.fixture.Turns)
	defer srv.Close()

	cfg := es.agentCfg(srv.URLValue())
	cfg.Provider.APIKeyEnv = "AIGENTUM_TERMINAL_KEY" // 带虚构 Bearer 头验证 header 注入与不外泄
	beforeTotalRuns := es.runsCount()
	var problems []string
	totalWantReq := 0

	for _, turn := range es.fixture.Turns {
		turn := turn
		totalWantReq += len(turn.Events)
		beforeCount := srv.Count()
		beforeRuns := es.runsCount()
		req := agent.Request{
			Mode: "ask", Body: stripFirstPrefixRune(turn.Input),
			Shell: es.countShell, ShellKind: "bash", CWD: es.workDir,
			PaneID: "7", SessionID: "turns_session_01",
		}
		if strings.HasPrefix(turn.Input, "？") {
			req.Mode = "diagnose"
		}
		if turn.CaptureID != "" {
			cf := captures[turn.CaptureID]
			ex := cf.ExitCode
			cmd := "ls ./missing"
			if turn.CaptureID == "single" {
				cmd = "cat ./missing"
			} else if turn.CaptureID == "empty" {
				cmd = "true"
			}
			lines := append([]string{"OTHER_PANE_SENTINEL", "PREV_PANE_LINE_SENTINEL"}, cf.Lines...)
			lines = append(lines, "NEXT_PROMPT_SENTINEL", "NEXT_PROMPT_TEXT_SENTINEL")
			bdir := filepath.Join(es.root, "turn_bridge", turn.ID)
			b, _ := bridge.New(bdir, "instturns01")
			base := bridge.Record{V: 1, SessionID: "turns_session_01", PaneID: "7", Seq: 7, Shell: "bash", CWD: es.workDir, Command: cmd, ExitCode: &ex}
			capRec, err := bridgeCapture(b, base, lines, 2, 2+len(cf.Lines)-1, 2+len(cf.Lines), false, false, "NEXT_PROMPT_SENTINEL")
			if err != nil {
				problems = append(problems, turn.ID+": 桥接采集失败 "+err.Error())
				continue
			}
			req.Record = &capRec
			req.CurrentCWD = es.workDir
		}

		decIdx := 0
		var textOut, streamOut strings.Builder
		cb := agent.Callbacks{
			Text:   func(s string) { textOut.WriteString(s) },
			Output: func(s string) { streamOut.WriteString(s) },
			Decide: func(_ context.Context, dr agent.DecisionRequest) agent.Decision {
				if dr.Kind == "" {
					problems = append(problems, turn.ID+": 空 DecisionRequest.Kind")
				}
				if decIdx >= len(turn.Decisions) {
					return agent.Decision{Action: "deny"}
				}
				a := turn.Decisions[decIdx]
				decIdx++
				return agent.Decision{Action: a}
			},
		}
		res := agent.Run(es.ctx, cfg, es.ix, es.client, cb, req)

		// 独立核对接口契约断言（不依赖 testfake 单方自报）。
		afterReqs := srv.Requests()
		gotDelta := srv.Count() - beforeCount
		if gotDelta > 0 && beforeCount < len(afterReqs) {
			firstRaw := string(afterReqs[beforeCount])
			for _, want := range turn.ExpectContains {
				if !strings.Contains(firstRaw, want) {
					problems = append(problems, fmt.Sprintf("turn %s 首轮请求缺少 %q", turn.ID, want))
				}
			}
			for _, excl := range turn.ExpectExcludes {
				if strings.Contains(firstRaw, excl) {
					problems = append(problems, fmt.Sprintf("turn %s 首轮请求混入 %q", turn.ID, excl))
				}
			}
		}
		if v := srv.Violations(); len(v) > 0 {
			problems = append(problems, fmt.Sprintf("turn %s testfake 违约: %v", turn.ID, v))
		}
		realRuns := es.runsCount() - beforeRuns
		if res.CommandsRun != turn.Runs || realRuns != turn.Runs {
			problems = append(problems, fmt.Sprintf("turn %s runs=%d 真实子进程=%d 期望 %d", turn.ID, res.CommandsRun, realRuns, turn.Runs))
		}
		if decIdx != len(turn.Decisions) {
			problems = append(problems, fmt.Sprintf("turn %s 消费决策数 %d != %d", turn.ID, decIdx, len(turn.Decisions)))
		}
		if turn.ExpectBuffer != "" && res.FillText != turn.ExpectBuffer {
			problems = append(problems, fmt.Sprintf("turn %s FillText=%q 期望 %q", turn.ID, res.FillText, turn.ExpectBuffer))
		}
		if gotDelta != len(turn.Events) {
			problems = append(problems, fmt.Sprintf("turn %s HTTP 轮数 %d != 脚本事件 %d", turn.ID, gotDelta, len(turn.Events)))
		}

		switch turn.ID {
		case "diagnose":
			if res.Kind != "answer" || !strings.Contains(res.Answer, "LAST_SENTINEL") || textOut.String() != res.Answer {
				problems = append(problems, fmt.Sprintf("diagnose 结果不符: %+v", res))
			}
		case "auto-skill":
			if res.Kind != "answer" || res.LoadedSkill != "brief-output" || res.Answer != "简报 今天跑通测试。" {
				problems = append(problems, fmt.Sprintf("auto-skill 结果不符: %+v", res))
			}
		case "answer":
			if res.Kind != "answer" || res.Answer != "你好。" {
				problems = append(problems, fmt.Sprintf("answer 结果不符: %+v", res))
			}
		case "fill":
			if res.Kind != "suggest" || res.FillText != "pwd" {
				problems = append(problems, fmt.Sprintf("fill 结果不符: %+v", res))
			} else {
				// 走真实动作文件写读与绑定校验（且不执行回填命令）。
				actFile := filepath.Join(es.root, "turn_fill_action.kv")
				if werr := bridge.WriteAction(actFile, bridge.Action{Kind: "fill", Text: res.FillText, PaneID: "7", SessionID: "turns_session_01", Nonce: "nonce_turns_1"}); werr != nil {
					problems = append(problems, "WriteAction 失败: "+werr.Error())
				} else if _, rerr := bridge.ReadAction(actFile, "7", "turns_session_01", "wrong_nonce"); rerr == nil {
					problems = append(problems, "错误 nonce 读取动作文件未被拒绝")
				} else if werr := bridge.WriteAction(actFile, bridge.Action{Kind: "fill", Text: res.FillText, PaneID: "7", SessionID: "turns_session_01", Nonce: "nonce_turns_1"}); werr != nil {
					problems = append(problems, "重写动作文件失败: "+werr.Error())
				} else if a, rerr := bridge.ReadAction(actFile, "7", "turns_session_01", "nonce_turns_1"); rerr != nil || a.Kind != "fill" || a.Text != "pwd" {
					problems = append(problems, fmt.Sprintf("ReadAction 回填内容错误: %+v err=%v", a, rerr))
				}
				if es.runsCount() != beforeRuns {
					problems = append(problems, "fill 回填动作触发了真实子进程执行")
				}
			}
		case "run":
			if res.Kind != "answer" || !strings.Contains(streamOut.String(), "FIRST_OK") || !strings.Contains(streamOut.String(), "SECOND_OK") {
				problems = append(problems, fmt.Sprintf("run 输出不符: out=%q res=%+v", streamOut.String(), res))
			}
		case "deny":
			if res.Kind != "done" || strings.Contains(streamOut.String(), "SHOULD_NOT_RUN") {
				problems = append(problems, fmt.Sprintf("deny 不应执行命令: kind=%s out=%q", res.Kind, streamOut.String()))
			}
		case "skill":
			if res.Kind != "answer" || res.LoadedSkill != "brief-output" || res.Answer != "简报 今天跑通测试。" {
				problems = append(problems, fmt.Sprintf("skill 结果不符: %+v", res))
			}
		}
	}

	if srv.Count() != totalWantReq {
		problems = append(problems, fmt.Sprintf("总请求数 %d != 预期 %d", srv.Count(), totalWantReq))
	}
	for _, ah := range srv.AuthHeaders() {
		if ah != "" && ah != "Bearer fake-key-123" {
			problems = append(problems, "Authorization 头不是配置的虚构密钥")
		}
	}
	_ = beforeTotalRuns
	if len(problems) > 0 {
		rep.addCase("OFF-TURNS", "7 条 cases.json turns 端到端（HTTP 解析、决策、真实子进程计数）", statusFailed, strings.Join(problems, "; "), start)
	} else {
		rep.addCase("OFF-TURNS", "7 条 cases.json turns 端到端（HTTP 解析、决策、真实子进程计数）", statusPassed, "7/7 turns 通过；runs 与真实子进程计数完全一致；fill 动作文件绑定校验通过；请求包含/排除断言与工具调用配对全部通过", start)
	}
}

func derefInt(p *int, def int) int {
	if p == nil {
		return def
	}
	return *p
}
