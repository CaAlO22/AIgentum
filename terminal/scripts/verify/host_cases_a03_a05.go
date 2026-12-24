package main

import (
	"fmt"
	"image"
	"image/color"
	"image/gif"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

func runHostA03(c *caseCtx) {
	hp, err := writeGUIHarness(c.newHome("harness"))
	if err != nil {
		c.failf("写 harness 失败: %v", err)
		return
	}
	cwdDir := c.cwdDir("a03")
	cfg := c.pe.baseCfg("")
	cfg.Appearance.Scheme = "light"
	cfg.Appearance.FontSize = 13
	g, p, err := launchReadyOpts(c, "a03main", guiLaunchOpts{
		cfg: cfg, homeRoot: c.newHome("home"), cwd: cwdDir, harnessPath: hp, harnessConfig: `{"move":true}`,
	})
	if err != nil {
		c.failf("A03 启动失败: %v", err)
		return
	}

	waitTheme := func(pred func(effectiveTheme) bool, wantAccent string, timeout time.Duration) (effectiveTheme, bool, int64) {
		start := time.Now()
		deadline := start.Add(timeout)
		var last effectiveTheme
		for time.Now().Before(deadline) {
			th, terr := readEffectiveTheme(g.bridgeDir)
			if terr == nil {
				last = th
				ac := readAccentFile(g.bridgeDir)
				if pred(th) && (wantAccent == "" || ac == wantAccent) {
					return th, true, time.Since(start).Milliseconds()
				}
			}
			time.Sleep(150 * time.Millisecond)
		}
		return last, false, time.Since(start).Milliseconds()
	}

	th, ok, _ := waitTheme(func(t effectiveTheme) bool {
		return t.ColorScheme == "Builtin Solarized Light" && t.FontSize == 13
	}, "#1f6feb", 10*time.Second)
	c.check(ok, "浅色预设主题未生效: %+v accent=%s", th, readAccentFile(g.bridgeDir))

	c.check(th.InitialCols == 120 && th.Fancy && th.CloseTabs && strings.Join(th.Buttons, ",") == "Hide,Maximize,Close", "窗口默认配置不符: %+v", th)
	c.notef("图形后端 %s %s，Windows 背景合成 %s", th.Renderer, th.Adapter, th.Backdrop)
	c.check(th.Clipboard, "右键复制、清除选区、粘贴动作未生效: %+v", th)
	if runtime.GOOS == "windows" {
		c.check(th.Backdrop == "Disable" && (th.Renderer == "OpenGL" || th.Renderer == "WebGpu"), "Windows 窗口合成配置异常: %+v", th)
		move, done, _ := waitTheme(func(t effectiveTheme) bool { return t.Moves == 24 }, "", 6*time.Second)
		c.notef("窗口移动 %d 次，内容区尺寸稳定 %t", move.Moves, move.Stable)
		c.check(done && move.Stable, "移动窗口时内部尺寸变化或移动未完成: %+v", move)
		c.check(th.RenderTarget == "HorizontalLcd", "未启用子像素渲染: %+v", th)
	}
	_, _ = p.runShell("export A03_KEEP_VAR=alive_99", 15*time.Second)
	// Exercise the real shell entry, config write, and Lua background reload.
	f, err := os.Create(filepath.Join(cwdDir, "背景 test.gif"))
	if err != nil {
		c.failf("GIF fixture: %v", err)
		return
	}
	pal := color.Palette{color.Black, color.White}
	a, b := image.NewPaletted(image.Rect(0, 0, 2, 2), pal), image.NewPaletted(image.Rect(0, 0, 2, 2), pal)
	b.Pix[0] = 1
	err = gif.EncodeAll(f, &gif.GIF{Image: []*image.Paletted{a, b}, Delay: []int{30, 30}})
	f.Close()
	c.check(err == nil, "GIF fixture: %v", err)
	for _, test := range []struct {
		arg, notice string
		layers      int
	}{{"背景 test.gif", "已设置本地背景", 2}, {"clear", "已恢复默认背景", 0}} {
		c.check(p.sendRaw("：/theme "+test.arg+"\r") == nil && p.waitFor(test.notice, 12*time.Second) == nil, "/theme 未成功: %q", tailStr(mustText(p, false), 350))
		th, ok, _ = waitTheme(func(t effectiveTheme) bool { return t.Layers == test.layers && t.FontSize == 13 }, "#1f6feb", 7*time.Second)
		c.check(ok, "/theme %s 热更新失败: %+v", test.arg, th)
		c.check(p.waitShellIdle(12*time.Second) == nil, "/theme 未回 Shell")
	}

	if ffmpeg, err := exec.LookPath("ffmpeg"); err == nil {
		video := filepath.Join(cwdDir, "片段 A03.mp4")
		cmd := exec.Command(ffmpeg, "-nostdin", "-loglevel", "error", "-f", "lavfi", "-i", "testsrc2=size=640x360:rate=24:duration=6", "-c:v", "libx264", "-pix_fmt", "yuv420p", video)
		if data, err := cmd.CombinedOutput(); c.check(err == nil, "视频样本生成失败: %v %s", err, data) {
			_ = p.sendRaw("：/theme \"片段 A03.mp4\"\r")
			_, err := p.waitForText(func(s string) bool { return strings.Contains(s, "已设置视频背景") }, 15*time.Second)
			c.check(err == nil, "未启用视频背景: %s", tailStr(mustText(p, false), 450))
			th, ok, _ = waitTheme(func(t effectiveTheme) bool { return t.Layers == 2 }, "#1f6feb", 7*time.Second)
			c.check(ok, "视频背景未热更新: %+v", th)
			c.check(p.waitShellIdle(12*time.Second) == nil, "视频背景未回 Shell")
			configData, _ := os.ReadFile(g.cfgPath)
			c.check(strings.Contains(string(configData), "background_video") && strings.Contains(string(configData), "片段 A03.mp4") && !strings.Contains(string(configData), ".gif"), "未保存原始视频路径")
			logPath := filepath.Join(filepath.Dir(g.sock), fmt.Sprintf("%s-log-%d.txt", filepath.Base(g.lr.Host.GUI), g.lr.PID))
			waitVideo := func(marker string, timeout time.Duration) string {
				var report string
				deadline := time.Now().Add(timeout)
				for time.Now().Before(deadline) {
					raw, _ := os.ReadFile(logPath)
					report = string(raw)
					if strings.Contains(report, marker) {
						break
					}
					time.Sleep(150 * time.Millisecond)
				}
				return report
			}
			// Only read the log of the GUI instance created by this test.
			loop := "Video background looped at "
			if runtime.GOOS != "windows" || os.Getenv("AIGENTUM_VIDEO_BACKEND") == "ffmpeg" {
				loop = "Video background first frame uploaded"
			}
			report := waitVideo(loop, 15*time.Second)
			var notes []string
			for _, line := range strings.Split(report, "\n") {
				if i := strings.Index(line, "Video background"); i >= 0 {
					notes = append(notes, line[i:])
				}
			}
			c.notef("视频背景实测 %s", strings.Join(notes, ", "))
			c.check(strings.Contains(report, "Video background first frame uploaded"), "未上传视频帧: %s", strings.Join(notes, ", "))
			if runtime.GOOS == "windows" && os.Getenv("AIGENTUM_VIDEO_BACKEND") != "ffmpeg" {
				var seconds float64
				if _, tail, ok := strings.Cut(report, loop); ok {
					fmt.Sscanf(tail, "%f", &seconds)
				}
				c.check(seconds > 5 && seconds < 7, "原生播放未越过 4 秒并在片尾循环: %.3f", seconds)
			}
			_ = p.sendRaw("：/theme clear\r")
			report = waitVideo("Video background released", 8*time.Second)
			c.check(strings.Contains(report, "Video background released"), "清除背景未释放播放器")
			c.check(p.waitShellIdle(10*time.Second) == nil, "移除视频背景未回 Shell")
		}
	} else {
		c.notef("未找到 FFmpeg，跳过视频样本生成及播放检查")
	}
	cfg.Appearance.Scheme = "dark"
	cfg.Appearance.Colors.Background = "#112233"
	cfg.Appearance.Colors.Foreground = "#abcdef"
	cfg.Appearance.Colors.Accent = "#ffaa00"
	cfg.Appearance.FontSize = 15
	c.check(writeConfigJSON(g.cfgPath, cfg) == nil, "写自定义主题配置失败")
	th, ok, hotMs := waitTheme(func(t effectiveTheme) bool {
		return strings.EqualFold(t.Background, "#112233") && strings.EqualFold(t.Foreground, "#abcdef") && t.FontSize == 15
	}, "#ffaa00", 10*time.Second)
	c.check(ok, "自定义配色/字号热更新未生效: %+v accent=%s", th, readAccentFile(g.bridgeDir))
	c.timings["theme_hot_reload_ms"] = hotMs

	keepOut := filepath.Join(cwdDir, "keep_var.txt")
	_, _ = p.runShell("printf '%s' \"$A03_KEEP_VAR\" > "+shq(filepath.ToSlash(keepOut)), 15*time.Second)
	if kb, err := os.ReadFile(keepOut); c.check(err == nil, "热更新后读取 shell 变量失败: %v", err) {
		c.check(string(kb) == "alive_99", "主题热更新重启或重置了 Shell 会话: %q", string(kb))
	}
	if c.check(p.sendRaw("：ACCENT_FRAME_Q\r") == nil, "发送 ：ACCENT_FRAME_Q 回车失败") {
		_, aerr := p.waitForEsc(func(s string) bool {
			ac := accentSGRForBridge(g.bridgeDir)
			for _, ln := range strings.Split(s, "\n") {
				if lineHasAccentPrefixFrame(ln, ac, "：") {
					return true
				}
			}
			return false
		}, 12*time.Second)
		c.check(aerr == nil, "热更新强调色后助手回显行未按新 accent 渲染: %q", tailStr(mustText(p, true), 500))
		c.check(p.waitShellIdle(12*time.Second) == nil, "A03 accent 回显后未回 shell")
	}

	cfg.Appearance.Scheme = "NoSuchThemeXYZ"
	cfg.Appearance.Colors.Background = ""
	cfg.Appearance.Colors.Foreground = ""
	cfg.Appearance.Colors.Accent = ""
	cfg.Appearance.FontSize = 12
	_ = writeConfigJSON(g.cfgPath, cfg)
	th, ok, _ = waitTheme(func(t effectiveTheme) bool {
		return t.ColorScheme == "Builtin Solarized Dark" && strings.EqualFold(t.Background, "#000000")
	}, "#7dcfff", 10*time.Second)
	c.check(ok, "未知主题未回退深色预设: %+v accent=%s", th, readAccentFile(g.bridgeDir))

	prevAccent := readAccentFile(g.bridgeDir)
	c.check(os.WriteFile(g.cfgPath, []byte("{broken json !!!"), 0600) == nil, "写坏配置失败")
	time.Sleep(2500 * time.Millisecond)
	thAfterBad, _ := readEffectiveTheme(g.bridgeDir)
	c.check(readAccentFile(g.bridgeDir) == prevAccent && thAfterBad.ColorScheme == "Builtin Solarized Dark",
		"非法 JSON 修改了已生效主题: accent=%s theme=%+v", readAccentFile(g.bridgeDir), thAfterBad)
	_, err = p.runShell("echo A03_AFTER_BAD_JSON", 15*time.Second)
	c.check(err == nil, "非法 JSON 后 shell 不可用: %v", err)

	cfg.Appearance.Scheme = "dark"
	c.check(writeConfigJSON(g.cfgPath, cfg) == nil, "恢复合法配置失败")
	time.Sleep(1500 * time.Millisecond)

	expectedLines := []string{
		"A中文：？",
		string([]rune{'A', 'e', 0x0301}),
		"A🙂",
		"👨‍👩‍👧",
		"🇨🇳",
		"👍🏽",
	}
	uniOut := filepath.Join(cwdDir, "uni_out.txt")
	scriptPath := filepath.Join(cwdDir, "emit_uni.sh")
	var script strings.Builder
	script.WriteString("printf '%s\\n'")
	for _, line := range expectedLines {
		script.WriteString(" " + shq(line))
	}
	script.WriteString(" > " + shq(filepath.ToSlash(uniOut)) + "\n")
	c.check(os.WriteFile(scriptPath, []byte(script.String()), 0600) == nil, "写 unicode 脚本失败")
	_, err = p.runShell(". "+shq(filepath.ToSlash(scriptPath)), 15*time.Second)
	c.check(err == nil, "执行 unicode 输出脚本失败: %v", err)
	if ub, err := os.ReadFile(uniOut); err == nil {
		gotLines := strings.Split(strings.TrimSuffix(string(ub), "\n"), "\n")
		c.check(len(gotLines) == len(expectedLines), "混排输出行数不符: got %d want %d", len(gotLines), len(expectedLines))
		for i := 0; i < len(expectedLines) && i < len(gotLines); i++ {
			c.check(gotLines[i] == expectedLines[i], "第 %d 行混排字符串字节不一致: got %q want %q", i, gotLines[i], expectedLines[i])
		}
	} else {
		c.failf("读取混排输出文件失败: %v", err)
	}
	_, _ = p.runShell("cat "+shq(filepath.ToSlash(uniOut)), 15*time.Second)
	scr, _ := p.textRange(-200, false)
	c.check(strings.Contains(scr, "A中文：？") && strings.Contains(scr, "A🙂"), "屏幕文本读取混排字符串缺失: 尾部=%q", tailStr(scr, 600))

	_ = p.sendRaw("echo A中文")
	time.Sleep(200 * time.Millisecond)
	_ = p.sendRaw("\x1b[D")
	time.Sleep(150 * time.Millisecond)
	_ = p.sendRaw("X")
	_, werr := p.waitForText(func(s string) bool { return strings.Contains(s, "A中X文") }, 5*time.Second)
	c.check(werr == nil, "宽字符间光标左移插入位置异常")
	_ = p.sendRaw("\x03")
	c.check(p.waitShellIdle(8*time.Second) == nil, "混排编辑 Ctrl+C 未清行")

	// 默认深色预设纯黑背景 #000000 + 中文 Windows 主机名提示符 UTF-8 修正（PS1 含 \h 时输出干净主机名、无 GBK 乱码码点）。
	hostName, hostErr := os.Hostname()
	c.check(hostErr == nil && hostName != "", "获取 os.Hostname 失败: %v", hostErr)
	defCfg := c.pe.baseCfg("")
	defCfg.Appearance.Scheme = "dark"
	defCfg.Appearance.Colors.Background = ""
	gDef, defErr := c.launch(guiLaunchOpts{
		cfg: defCfg, homeRoot: c.newHome("a03defhome"), cwd: c.cwdDir("a03def"), ps1: `\u@\h \$`,
		harnessPath: hp, harnessConfig: "{}",
	})
	if c.check(defErr == nil, "默认外观/主机名测试实例启动失败: %v", defErr) {
		var pDef *guiPane
		for i := 0; i < 30; i++ {
			if pDef, err = gDef.firstPane(); err == nil && pDef != nil {
				break
			}
			time.Sleep(200 * time.Millisecond)
		}
		if c.check(pDef != nil, "默认外观实例无窗格") {
			perr := pDef.waitFor("@"+hostName, 25*time.Second)
			c.check(perr == nil, "提示符未显示 UTF-8 主机名 @%s: %v 屏幕=%q", hostName, perr, tailStr(mustText(pDef, false), 600))
			scrDef, _ := pDef.text(false)
			c.check(strings.Contains(scrDef, "@"+hostName) && !strings.Contains(scrDef, "̨") && !strings.Contains(scrDef, "\ufffd"),
				"提示符主机名仍含乱码或替换符: %q", scrDef)
			defBgOK := false
			var lastDefTh effectiveTheme
			for i := 0; i < 40; i++ {
				if thDef, terr := readEffectiveTheme(gDef.bridgeDir); terr == nil {
					lastDefTh = thDef
					if thDef.ColorScheme == "Builtin Solarized Dark" && strings.EqualFold(thDef.Background, "#000000") {
						defBgOK = true
						break
					}
				}
				time.Sleep(200 * time.Millisecond)
			}
			c.check(defBgOK, "默认 dark 预设背景未为纯黑 #000000: %+v", lastDefTh)
		}
	}
	c.notef("混排/组合字符/emoji 字节级断言通过；IME 预编辑窗、标点切换与彩色 Emoji 视觉列入人工复核")
}

func runHostA04(c *caseCtx) {
	srv := newFixedFake("FAKE_A4_OK")
	defer srv.Close()

	cfg := c.pe.providerCfg("", srv.URL)
	extra := providerExtraEnv(c.pe, nil)
	if runtime.GOOS == "windows" {
		// Win+R 通常没有 POSIX locale，不能让测试进程预设的 UTF-8 掩盖退格错误。
		keys := []string{"LANG", "LC_CTYPE", "LC_ALL"}
		for _, k := range keys {
			delete(extra, k)
		}
		defer pushEnv(nil, keys...).restore()
	}
	_, p, err := launchReadyOpts(c, "a04main", guiLaunchOpts{
		cfg: cfg, cwd: c.cwdDir("a04"), extraEnv: extra, ps1: "AG04$",
	})
	if err != nil {
		c.failf("A04 启动失败: %v", err)
		return
	}

	// 在删除位置补入 ASCII，残留的空格、错位的光标和被覆盖的提示符都必须可见。
	edit := func(keys, want string) bool {
		if err := p.sendRaw(keys); err != nil {
			c.failf("发送编辑按键失败: %v", err)
			return false
		}
		screen, err := p.waitForText(func(s string) bool {
			return lastNonEmptyLine(s) == p.g.ps1+want
		}, 4*time.Second)
		return c.check(err == nil, "中文退格后期望 %q，实得 %q", p.g.ps1+want, lastNonEmptyLine(screen))
	}
	if !edit("：中文，", "：中文，") || !edit("\x7fX", "：中文X") ||
		!edit("\x7f\x7fY", "：中Y") || !edit("\x7f\x7f\x7f\x7fZ", "Z") || !edit("\x7f", "") {
		return
	}
	if !edit("echo 甲错乙", "echo 甲错乙") || !edit("\x1b[D\x7f，", "echo 甲，乙") {
		return
	}
	_ = p.sendRaw("\r")
	_, err = waitLineExact(p, "甲，乙", 8*time.Second)
	c.check(err == nil && p.waitShellIdle(8*time.Second) == nil, "行中退格后普通命令输出错误或未回提示符: %v", err)

	// 1. 逐字键入 ：问题 只进普通 Readline 行缓冲（0 HTTP、无助手帧），回车后才一次性提交。
	base := srv.Count()
	c.check(p.sendRaw("：") == nil, "输入 ： 失败")
	firstText := "逐字键入首字ABC"
	for _, r := range firstText {
		_ = p.sendRaw(string(r))
		time.Sleep(45 * time.Millisecond)
	}
	if !edit("错？", "："+firstText+"错？") || !edit("\x7f\x7f", "："+firstText) {
		return
	}
	_, err = p.waitForText(func(s string) bool { return strings.Contains(s, "："+firstText) }, 5*time.Second)
	c.check(err == nil, "逐字草稿未完整显示在提示行: %v 尾部=%q", err, tailStr(mustText(p, false), 400))
	time.Sleep(250 * time.Millisecond)
	c.check(srv.Count() == base && !p.assistantOpenOnScreen("："), "仅输入 ：问题 未回车不应发 HTTP 或进入助手")
	_ = p.sendRaw("\r")
	c.check(p.waitFor("FAKE_A4_OK", 20*time.Second) == nil, "逐字提问未收到假模型回答")
	c.check(p.waitShellIdle(20*time.Second) == nil, "逐字提问后未回 shell")
	c.check(srv.Count()-base == 1, "逐字提问 HTTP 次数 != 1: %d", srv.Count()-base)
	if lastRaw := lastRequest(srv); len(lastRaw) > 0 {
		cr, perr := parseChatRequest(lastRaw)
		c.check(perr == nil && lastUserMessage(cr) == firstText, "逐字提问正文丢失首字或多余字符: %q", lastUserMessage(cr))
	} else {
		c.failf("无逐字提问请求体")
	}

	// 2. 突发连发 ：问题 同样不触发（无 burst 吞字、无待提交草稿），显式 Enter 一次即提交。
	base = srv.Count()
	burstQ := "快速首字ABC9"
	_ = p.sendRaw("：" + burstQ)
	_, err = p.waitForText(func(s string) bool { return strings.Contains(s, "："+burstQ) }, 8*time.Second)
	c.check(err == nil, "突发连发 ：问题 未进入普通编辑行: %v", err)
	time.Sleep(200 * time.Millisecond)
	c.check(srv.Count() == base && !strings.Contains(mustText(p, false), "尚未提交"), "突发连发未按 Enter 已发 HTTP 或进入模态草稿")
	_ = p.sendRaw("\r")
	c.check(p.waitShellIdle(20*time.Second) == nil && p.waitFor("FAKE_A4_OK", 15*time.Second) == nil, "突发问题回车后未返回并回 shell")
	c.check(srv.Count()-base == 1, "突发提问 HTTP 次数 != 1: %d", srv.Count()-base)
	if len(lastRequest(srv)) > 0 {
		cr, _ := parseChatRequest(lastRequest(srv))
		c.check(lastUserMessage(cr) == burstQ, "突发提问正文不一致（疑似吞字）: %q", lastUserMessage(cr))
	}

	// 3. 裸 ？ 与 ？补充 回车一次性诊断。
	_, err = p.runShell("echo DIAG_READY_A4_X7", 15*time.Second)
	c.check(err == nil, "A04 诊断预置命令失败: %v", err)
	base = srv.Count()
	do := runDiagnoseFlow(p, srv, "", nil, 30*time.Second)
	c.check(do.err == nil && do.kind == "shell", "裸 ？ 流程未直接完成（不应弹预览）: kind=%s err=%v", do.kind, do.err)
	c.check(srv.Count()-base == 1, "裸 ？ HTTP 次数 != 1: %d", srv.Count()-base)
	if len(do.lastReq) > 0 && do.kind == "shell" {
		cr, _ := parseChatRequest(do.lastReq)
		ctxMsg := diagContextMessage(cr)
		c.check(strings.Contains(ctxMsg, "DIAG_READY_A4_X7") && strings.Contains(ctxMsg, "退出状态: 0") && strings.Contains(ctxMsg, "输出采集状态: complete"),
			"裸 ？ 诊断上下文不符: %q", tailStr(ctxMsg, 600))
	}
	if do.kind != "shell" {
		p.escapeToShell()
	}

	base = srv.Count()
	do = runDiagnoseFlow(p, srv, "补充说明XYZ", nil, 30*time.Second)
	c.check(do.err == nil && do.kind == "shell", "？补充 流程未完成: kind=%s err=%v", do.kind, do.err)
	c.check(srv.Count()-base == 1, "？补充 HTTP 次数 != 1: %d", srv.Count()-base)
	if len(do.lastReq) > 0 && do.kind == "shell" {
		cr, _ := parseChatRequest(do.lastReq)
		c.check(lastUserMessage(cr) == "补充说明XYZ" && strings.Contains(diagContextMessage(cr), "DIAG_READY_A4_X7"),
			"？补充 正文或上下文缺失: lastUser=%q", lastUserMessage(cr))
	}
	if do.kind != "shell" {
		p.escapeToShell()
	}

	// 4. 前缀行的 Readline 编辑与取消：Ctrl+C 清行、退格删字、仅 ： 回车打印用法提示；均零 HTTP、不改 last 记录。
	recBefore, _, _ := p.lastRecord()
	_ = p.sendRaw("：草稿内容")
	time.Sleep(250 * time.Millisecond)
	_ = p.sendRaw("\x03")
	c.check(p.waitShellIdle(10*time.Second) == nil, "：草稿 Ctrl+C 未回干净提示符")
	_ = p.sendRaw("：ab")
	time.Sleep(150 * time.Millisecond)
	_ = p.sendRaw("\x7f\x7f\x7f")
	c.check(p.waitEditLine("", 5*time.Second) == nil, "退格可正常删除 ： 与正文并回到空提示行: %q", tailStr(mustText(p, false), 300))

	bHTTP := srv.Count()
	_ = p.sendRaw("：\r")
	c.check(p.waitFor("提示：输入", 10*time.Second) == nil, "裸 ： 回车应显示用法提示: %q", tailStr(mustText(p, false), 400))
	c.check(p.waitShellIdle(10*time.Second) == nil, "裸 ： 回车后未回干净 shell")
	_ = p.sendRaw("：   \r")
	c.check(p.waitShellIdle(10*time.Second) == nil, "：加空白回车后未回干净 shell")
	c.check(srv.Count() == bHTTP, "编辑/取消/空前缀路径产生了模型请求")
	if recAfter, _, _ := p.lastRecord(); recBefore != nil && recAfter != nil {
		c.check(recAfter.Seq == recBefore.Seq && recAfter.Command == recBefore.Command, "前缀行编辑/取消在 shell 中误执行了命令")
	}
}

func runHostA05(c *caseCtx) {
	srv := newFixedFake("A05_SHOULD_NOT_BE_CALLED")
	defer srv.Close()

	g, p, err := launchProviderGUI(c, "a05main", c.pe.providerCfg("", srv.URL), c.cwdDir("a05"), nil)
	if err != nil {
		c.failf("A05 启动失败: %v", err)
		return
	}
	_ = g
	cwdDir := c.cwdDir("a05")

	half, err := p.runShell(": ok_x", 15*time.Second)
	c.check(err == nil && half != nil && intVal(half.ExitCode) == 0, "半角 : 未正常执行: %v", err)
	c.check(srv.Count() == 0, "半角 : 触发 HTTP")

	_ = p.sendRaw("echo ")
	time.Sleep(150 * time.Millisecond)
	_ = p.sendRaw("：")
	time.Sleep(250 * time.Millisecond)
	c.check(!p.assistantOpenOnScreen("："), "行中输入 ： 唤起了助手")
	_ = p.sendRaw("hi")
	_, werr := p.waitForText(func(s string) bool { return strings.Contains(s, "echo ：hi") }, 5*time.Second)
	c.check(werr == nil, "行中 ： 未作为普通字符插入编辑行")
	_ = p.sendRaw("\r")
	_, werr = waitLineExact(p, "：hi", 8*time.Second)
	c.check(werr == nil, "echo ：hi 输出不符: %v", werr)
	c.check(p.waitShellIdle(8*time.Second) == nil, "行中 ： echo 后未回提示符")

	_ = p.sendRaw("echo ABC")
	_, werr = p.waitForText(func(s string) bool { return strings.Contains(s, "echo ABC") }, 5*time.Second)
	c.check(werr == nil, "echo ABC 未完整进入编辑行: %v", werr)
	_ = p.sendRaw("\x01")
	time.Sleep(200 * time.Millisecond)
	_ = p.sendRaw("：")
	_, werr = p.waitForText(func(s string) bool { return strings.Contains(s, "：echo ABC") }, 5*time.Second)
	c.check(werr == nil, "非空行按行首后输入 ： 未作为普通字符插入: %v 尾部=%q", werr, tailStr(mustText(p, false), 300))
	c.check(!p.assistantOpenOnScreen("："), "非空行按行首后输入 ： 唤起了助手")
	_ = p.sendRaw("\x03")
	c.check(p.waitShellIdle(8*time.Second) == nil, "行首取消后未回干净提示符")

	_ = p.sendRaw("printf '%s\\n' 'abc\r")
	if !c.check(p.waitFor("AGPS2>", 6*time.Second) == nil, "未进入 PS2 续行提示符") {
		p.escapeToShell()
	}
	_ = p.sendRaw("：")
	time.Sleep(200 * time.Millisecond)
	c.check(!p.assistantOpenOnScreen("："), "PS2 续行中 ： 唤起了助手")
	_ = p.sendRaw("def'\r")
	_, werr = p.waitForText(func(s string) bool {
		return strings.Contains(strings.ReplaceAll(s, "\r", ""), "abc\n：def\n")
	}, 10*time.Second)
	c.check(werr == nil, "续行字面量 ： 输出不符: %v 尾部=%q", werr, tailStr(mustText(p, false), 500))
	c.check(p.waitShellIdle(10*time.Second) == nil, "续行结束后未回提示符")

	heredocFile := filepath.Join(cwdDir, "heredoc_out.txt")
	_ = p.sendRaw("cat <<'HEREDOC_EOF_A5' > " + shq(filepath.ToSlash(heredocFile)) + "\r")
	time.Sleep(400 * time.Millisecond)
	_ = p.sendRaw("：heredoc_body\r")
	time.Sleep(200 * time.Millisecond)
	_ = p.sendRaw("HEREDOC_EOF_A5\r")
	c.check(p.waitShellIdle(12*time.Second) == nil, "heredoc 未结束")
	if hb, err := os.ReadFile(heredocFile); err == nil {
		c.check(string(hb) == "：heredoc_body\n", "heredoc 内容被改动: %q", string(hb))
	} else {
		c.failf("读取 heredoc 输出失败: %v", err)
	}

	_, _ = p.runShell("echo HIST_SEARCH_NEEDLE_X7", 15*time.Second)
	_ = p.sendRaw("\x12")
	time.Sleep(200 * time.Millisecond)
	_ = p.sendRaw("NEEDLE_X7")
	time.Sleep(500 * time.Millisecond)
	c.check(!p.assistantOpenOnScreen("：") && !p.assistantOpenOnScreen("？"), "Ctrl+R 历史搜索中唤起了助手")
	_ = p.sendRaw("\x03")
	time.Sleep(200 * time.Millisecond)
	_ = p.sendRaw("\x15")
	c.check(p.waitShellIdle(8*time.Second) == nil, "退出历史搜索未回干净提示符")

	f1 := filepath.Join(cwdDir, "paste_should_not_1.txt")
	f2 := filepath.Join(cwdDir, "paste_should_not_2.txt")
	seqBefore, _, _ := p.lastRecord()
	pasteCmds := "touch " + shq(filepath.ToSlash(f1)) + "\ntouch " + shq(filepath.ToSlash(f2))
	c.check(p.sendPaste(pasteCmds) == nil, "多行 sendPaste 失败")
	time.Sleep(900 * time.Millisecond)
	c.check(!fileExists(f1) && !fileExists(f2), "多行粘贴未经确认即执行了 shell 命令")
	c.check(!p.assistantOpenOnScreen("："), "多行 shell 粘贴唤起了助手")
	_ = p.sendRaw("\x03")
	c.check(p.waitShellIdle(10*time.Second) == nil, "多行粘贴 Ctrl+C 后未回提示符")
	c.check(!fileExists(f1) && !fileExists(f2), "取消多行粘贴后文件仍被创建")
	if after, _, _ := p.lastRecord(); seqBefore != nil && after != nil {
		c.check(after.Seq == seqBefore.Seq, "取消多行粘贴产生了新命令记录")
	}

	bHTTP := srv.Count()
	c.check(p.sendPaste("：多行草稿\n第二行") == nil, "多行 ： 粘贴发送失败")
	time.Sleep(300 * time.Millisecond)
	c.check(!p.assistantOpenOnScreen("："), "bracketed paste 期间直接拉起助手")
	_ = p.sendRaw("\r")
	_, blockErr := p.waitForText(func(s string) bool { return strings.Contains(s, "包含换行") }, 12*time.Second)
	c.check(blockErr == nil, "多行 ： 粘贴回车后未显示多行拦截提示: %v 屏幕尾部=%q", blockErr, tailStr(mustText(p, false), 500))
	c.check(p.waitShellIdle(15*time.Second) == nil, "多行 ： 粘贴拦截后未回干净 shell 提示符")
	c.check(srv.Count() == bHTTP, "多行前缀拦截路径产生了 HTTP")
	c.check(srv.Count() == 0, "A05 全程普通输入/取消不应有任何 HTTP 请求，实际 %d", srv.Count())
}
