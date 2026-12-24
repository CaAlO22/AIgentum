package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

func realUserRCHashes() map[string]string {
	home, _ := os.UserHomeDir()
	out := map[string]string{}
	for _, name := range []string{".bashrc", ".zshrc", ".profile", ".zshenv"} {
		p := filepath.Join(home, name)
		if b, err := os.ReadFile(p); err == nil {
			out[p] = sha256Hex(b)
		} else {
			out[p] = "<absent>"
		}
	}
	return out
}

func checkRealUserRCUnchanged(c *caseCtx, before map[string]string) {
	for p, sum := range before {
		after := "<absent>"
		if b, err := os.ReadFile(p); err == nil {
			after = sha256Hex(b)
		}
		c.check(after == sum, "真实用户 rc 文件被修改: %s", p)
	}
}

func runHostA01(c *caseCtx) {
	realBefore := realUserRCHashes()
	defer checkRealUserRCUnchanged(c, realBefore)

	srv := newFixedFake("UNEXPECTED_HTTP_A1")
	defer srv.Close()

	cwd := c.cwdDir("main")
	cfg := c.pe.baseCfg("")
	extra := c.pe.baseExtraEnv()
	delete(extra, "AIGENTUM_TERMINAL_KEY")
	g, p, err := launchReadyOpts(c, "a01main", guiLaunchOpts{cfg: cfg, cwd: cwd, extraEnv: extra})
	if err != nil {
		c.failf("未配置模型启动失败: %v", err)
		return
	}

	sj, err := readSettingsProbe(g)
	if c.check(err == nil, "读取 settings.json 失败: %v", err) {
		c.check(sj.ShellSupported && sj.ShellKind == c.pe.shellKind, "shell_supported/kind 不符: %+v", sj)
		c.check(sameDirPath(sj.CWD, cwd), "启动 cwd 不符（含中文空格目录）: got %q want %q", sj.CWD, cwd)
		c.check(len(sj.DefaultProg) > 0 && strings.EqualFold(filepath.Clean(sj.DefaultProg[0]), filepath.Clean(c.pe.shellPath)),
			"default_prog 未使用目标 shell: %v", sj.DefaultProg)
	}

	homeDir := filepath.Join(g.homeRoot, "home")
	rcFile := filepath.Join(homeDir, ".bashrc")
	if c.pe.shellKind == "zsh" {
		rcFile = filepath.Join(homeDir, ".zshrc")
	}
	rcBefore, _ := os.ReadFile(rcFile)

	rec, err := p.runShell("echo A01_ECHO_OK > "+shq(filepath.ToSlash(filepath.Join(cwd, "a01_echo.txt"))), 15*time.Second)
	c.check(err == nil && rec != nil && intVal(rec.ExitCode) == 0, "基础 echo 命令失败: rec=%+v err=%v", rec, err)
	b, rerr := os.ReadFile(filepath.Join(cwd, "a01_echo.txt"))
	c.check(rerr == nil && strings.TrimSpace(string(b)) == "A01_ECHO_OK", "中文空格 cwd 下输出文件内容异常: %q err=%v", b, rerr)
	if rec != nil {
		c.check(sameDirPath(rec.CWD, cwd), "命令记录 cwd=%q 不在目标中文空格目录", rec.CWD)
	}

	loadedFile := filepath.Join(cwd, "rc_loaded.txt")
	_, err = p.runShell(fmt.Sprintf("printf '%%s|%%s|%%s\\n' \"$USER_RC_MARK\" \"$__AG_BASH_LOADED\" \"$__AG_ZSH_LOADED\" > %s", shq(filepath.ToSlash(loadedFile))), 15*time.Second)
	if c.check(err == nil, "读取 rc 加载标记命令失败: %v", err) {
		lb, _ := os.ReadFile(loadedFile)
		got := strings.TrimSpace(string(lb))
		want := "loaded_once|1|"
		if c.pe.shellKind == "zsh" {
			want = "loaded_once||1"
		}
		c.check(got == want, "用户 rc/助手适配器加载计数异常: got %q want %q", got, want)
	}

	if c.pe.shellKind == "zsh" {
		zdFile := filepath.Join(cwd, "zdot_val.txt")
		_, _ = p.runShell("printf '%s' \"$ZDOTDIR\" > "+shq(filepath.ToSlash(zdFile)), 15*time.Second)
		if zb, err := os.ReadFile(zdFile); c.check(err == nil, "读取 ZDOTDIR 失败: %v", err) {
			zs := strings.TrimSpace(string(zb))
			c.check(sameDirPath(zs, filepath.Join(g.homeRoot, "home")) || zs == "", "ZDOTDIR 未恢复为原始用户目录: %q", zs)
		}
	}

	tp, err := g.spawnTab(cwd)
	if c.check(err == nil, "新建标签页失败: %v", err) {
		c.check(tp.waitShellIdle(25*time.Second) == nil, "新标签页未出现 shell 提示符")
		trec, terr := tp.runShell("echo A01_TAB_OK", 15*time.Second)
		c.check(terr == nil && trec != nil && intVal(trec.ExitCode) == 0 && trec.PaneID == fmt.Sprint(tp.id) && trec.Shell == c.pe.shellKind,
			"新标签页命令/记录异常: rec=%+v err=%v", trec, terr)
	}

	sp, err := g.splitPane(p.id, "--bottom", 35, cwd)
	if c.check(err == nil, "分栏失败: %v", err) {
		c.check(sp.waitShellIdle(25*time.Second) == nil, "分栏未出现 shell 提示符")
		srec, serr := sp.runShell("echo A01_SPLIT_OK", 15*time.Second)
		c.check(serr == nil && srec != nil && intVal(srec.ExitCode) == 0 && srec.PaneID == fmt.Sprint(sp.id) && srec.Shell == c.pe.shellKind,
			"分栏命令/记录异常: rec=%+v err=%v", srec, serr)
	}

	rcAfter, _ := os.ReadFile(rcFile)
	c.check(string(rcBefore) == string(rcAfter), "隔离用户 rc 文件被终端修改")
	c.check(srv.Count() == 0, "未配置模型终端普通操作产生了 HTTP 请求: %d", srv.Count())

	p.escapeToShell()
	c.check(p.waitShellIdle(10*time.Second) == nil, "回到提示符失败")
	// 未配置模型：只敲 ：帮助 不按回车只是普通行文本，不产生助手帧或提示；回车后才提示未配置模型并回 Shell。
	c.check(p.sendRaw("：帮助") == nil, "输入 ：帮助 失败")
	time.Sleep(350 * time.Millisecond)
	plainBefore, _ := p.text(false)
	c.check(!p.assistantOpenOnScreen("：") && !strings.Contains(plainBefore, "未配置模型"),
		"未回车仅输入 ： 前缀不应触发助手或未配置模型提示: %q", tailStr(plainBefore, 300))
	c.check(p.sendRaw("\r") == nil, "发送回车失败")
	_, err = p.waitForText(func(s string) bool {
		return strings.Contains(s, "未配置模型") || strings.Contains(s, "[未完成]")
	}, 15*time.Second)
	c.check(err == nil, "未配置模型 ：帮助 回车未给出提示: %v 尾屏=%q", err, tailStr(mustText(p, false), 500))
	c.check(p.waitShellIdle(15*time.Second) == nil, "未配置模型提示后未回到干净 shell 提示符")
	c.check(srv.Count() == 0, "未配置模型提示路径发出了 HTTP: %d", srv.Count())

	cfg2 := c.pe.providerCfg("", srv.URL)
	g2, p2, err := launchProviderGUI(c, "a01prov", cfg2, cwd, nil)
	if c.check(err == nil, "已配置 provider 实例启动失败: %v", err) {
		_, _ = p2.runShell("echo PLAIN_WITH_PROVIDER_OK", 15*time.Second)
		tp2, terr := g2.spawnTab("")
		if c.check(terr == nil, "第二实例新标签失败: %v", terr) {
			_ = tp2.waitShellIdle(20 * time.Second)
			_, _ = tp2.runShell("echo TAB_WITH_PROVIDER_OK", 15*time.Second)
		}
		c.check(srv.Count() == 0, "已配置 provider 下普通命令/标签不应发模型请求: %d", srv.Count())
	}

	cfg3 := c.pe.providerCfg("", srv.URL)
	g3, err := c.launch(guiLaunchOpts{
		cfg: cfg3, homeRoot: c.newHome("unsup"), cwd: cwd, cwdExplicit: true,
		shellOverride: unsupportedShellPath(), extraEnv: c.pe.baseExtraEnv(),
	})
	if c.check(err == nil, "不支持 Shell 实例启动失败: %v", err) && g3 != nil {
		p3 := g3.paneByID(mustPaneIDs(g3)[0])
		_ = p3.sendRaw("echo UNSUP_READY_A1\r")
		_, werr := waitLineExact(p3, "UNSUP_READY_A1", 25*time.Second)
		c.check(werr == nil, "不支持 Shell 未执行普通 echo: %v", werr)
		sj3, serr := readSettingsProbe(g3)
		c.check(serr == nil && !sj3.ShellSupported, "不支持 Shell 的 shell_supported 应为 false: %+v err=%v", sj3, serr)
		_ = p3.sendRaw("echo UNSUP_AGAIN_B2\r")
		_, werr = waitLineExact(p3, "UNSUP_AGAIN_B2", 15*time.Second)
		c.check(werr == nil, "不支持 Shell 连续第二次命令失败: %v", werr)
		lastFiles, _ := filepath.Glob(filepath.Join(g3.bridgeDir, "last_*.json"))
		c.check(len(lastFiles) == 0, "不支持 Shell 不应生成助手命令快照: %v", lastFiles)
		c.check(srv.Count() == 0, "不支持 Shell 普通命令触发了 HTTP: %d", srv.Count())
	}
	c.notef("无密钥未配置启动 cwd 含中文空格；标签/分栏、rc 单次加载、不支持 Shell(%s) 回退已实测", unsupportedShellPath())
}

func runHostA02(c *caseCtx) {
	srv := newFixedFake("A02_SHOULD_NOT_BE_CALLED")
	defer srv.Close()

	cwd := c.cwdDir("a02")
	cfg := c.pe.providerCfg("", srv.URL)
	g, p, err := launchProviderGUI(c, "a02main", cfg, cwd, nil)
	if err != nil {
		c.failf("A02 启动失败: %v", err)
		return
	}

	_, _ = p.runShell("echo SCROLL_MARK_BEGIN_Q7", 15*time.Second)

	// 历史 Up 与 !!。
	_, err = p.runShell("echo HIST_ITEM_A2_X1", 15*time.Second)
	c.check(err == nil, "历史预置命令失败: %v", err)
	prevHistRec, _, _ := p.lastRecord()
	prevHistSeq := int64(0)
	if prevHistRec != nil {
		prevHistSeq = prevHistRec.Seq
	}
	_ = p.sendRaw("\x1b[A")
	time.Sleep(150 * time.Millisecond)
	_ = p.sendRaw("\r")
	var histRecOK bool
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		lr, _, _ := p.lastRecord()
		if lr != nil && lr.Seq > prevHistSeq && strings.Contains(lr.Command, "HIST_ITEM_A2_X1") && intVal(lr.ExitCode) == 0 {
			histRecOK = true
			break
		}
		time.Sleep(120 * time.Millisecond)
	}
	c.check(histRecOK, "Up 历史召回重跑未成功")
	_ = p.waitShellIdle(10 * time.Second)

	_, _ = p.runShell("echo HIST_BANG_Q3", 15*time.Second)
	_, err = p.runShell("!!", 15*time.Second)
	c.check(err == nil, "!! 重跑命令未收敛: %v", err)
	if hist, herr := readShellHistory(c, p); c.check(herr == nil, "读取 shell 历史失败: %v", herr) {
		c.check(strings.Count(hist, "HIST_BANG_Q3") >= 2, "!! 未将展开命令写入历史: 次数=%d 片段=%q", strings.Count(hist, "HIST_BANG_Q3"), tailStr(hist, 400))
	}

	// Tab 补全文件名且 Ctrl+C 不执行。
	tabFile := filepath.Join(cwd, "zz_tabcomp_unique_x7.txt")
	_ = os.WriteFile(tabFile, []byte("tab-content"), 0600)
	seqBefore, _, _ := p.lastRecord()
	_ = p.sendRaw("cat zz_tabcomp")
	time.Sleep(150 * time.Millisecond)
	_ = p.sendRaw("\t")
	tabDone := false
	for i := 0; i < 40; i++ {
		s, _ := p.text(false)
		if strings.Contains(s, "zz_tabcomp_unique_x7.txt") && !p.assistantOpenOnScreen("：") {
			tabDone = true
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	c.check(tabDone, "Tab 文件名补全未生效")
	_ = p.sendRaw("\x03")
	c.check(p.waitShellIdle(8*time.Second) == nil, "Tab 补全后 Ctrl+C 未回提示符")
	afterCancel, _, _ := p.lastRecord()
	if seqBefore != nil && afterCancel != nil {
		c.check(afterCancel.Seq == seqBefore.Seq, "Tab 补全被误执行")
	}

	// 管道。
	pipeOut := filepath.Join(cwd, "pipe_out.txt")
	prec, err := p.runShell("printf 'a\\nb\\n' | wc -l > "+shq(filepath.ToSlash(pipeOut)), 15*time.Second)
	c.check(err == nil && prec != nil && intVal(prec.ExitCode) == 0, "管道命令失败: %v", err)
	if pb, err := os.ReadFile(pipeOut); err == nil {
		c.check(strings.TrimSpace(string(pb)) == "2", "管道结果不正确: %q", strings.TrimSpace(string(pb)))
	} else {
		c.failf("读取管道结果失败: %v", err)
	}

	// 长运行命令 Ctrl+C 快速中断。
	_ = p.sendRaw("sleep 30\r")
	time.Sleep(700 * time.Millisecond)
	t0 := time.Now()
	_ = p.sendRaw("\x03")
	err = p.waitShellIdle(5 * time.Second)
	cancelMs := time.Since(t0).Milliseconds()
	c.check(err == nil && cancelMs < 3000, "Ctrl+C 中断 sleep 超时: %d ms err=%v", cancelMs, err)
	_, _ = p.runShell("echo AFTER_CTRLC_A2", 15*time.Second)

	// 分栏、缩放与尺寸调整后仍可正常输入与召回。
	if _, serr := g.splitPane(p.id, "--right", 30, ""); c.check(serr == nil, "右侧分栏失败: %v", serr) {
		_, _ = g.cli(10*time.Second, "", "adjust-pane-size", "Right", "--pane-id", fmt.Sprint(p.id), "--amount", "3")
	}
	_, _ = g.cli(10*time.Second, "", "zoom-pane", "--pane-id", fmt.Sprint(p.id), "--zoom")
	_, _ = g.cli(10*time.Second, "", "zoom-pane", "--pane-id", fmt.Sprint(p.id), "--unzoom")
	c.check(p.waitShellIdle(8*time.Second) == nil, "分栏/缩放调整后 shell 状态异常")
	if sb, serr := p.textRange(-500, false); c.check(serr == nil, "读取 scrollback 失败: %v", serr) {
		c.check(strings.Contains(sb, "SCROLL_MARK_BEGIN_Q7"), "scrollback 中未找到早期命令输出")
	}

	// 全屏 Vim 中输入全角冒号问号中文不应唤起助手。
	vimFile := filepath.Join(cwd, "vim_input_a2.txt")
	_ = os.WriteFile(vimFile, []byte("init\n"), 0600)
	httpBeforeVim := srv.Count()
	p.escapeToShell()
	c.check(p.waitShellIdle(10*time.Second) == nil, "Vim 前 shell 未空闲")
	time.Sleep(300 * time.Millisecond)
	vimCmd := "vim " + shq(filepath.ToSlash(vimFile))
	vimCmdWant := compactScreenText(vimCmd)
	cmdOK := false
	for attempt := 0; attempt < 2 && !cmdOK; attempt++ {
		_ = p.sendRaw(vimCmd)
		for i := 0; i < 25; i++ {
			if strings.Contains(compactScreenText(mustText(p, false)), vimCmdWant) {
				cmdOK = true
				break
			}
			time.Sleep(100 * time.Millisecond)
		}
		if !cmdOK {
			_ = p.sendRaw("\x03")
			_ = p.waitShellIdle(5 * time.Second)
			time.Sleep(200 * time.Millisecond)
		}
	}
	c.check(cmdOK, "Vim 命令行未完整输入: %q", tailStr(mustText(p, false), 400))
	_ = p.sendRaw("\r")
	// 不能用文件名判断 Vim 就绪（bash 命令回显本身含文件名）；Vim 全屏界面大量空行以 ~ 开头。
	vimReady := false
	for i := 0; i < 60; i++ {
		plain, _ := p.text(false)
		tildeLines := 0
		for _, ln := range strings.Split(plain, "\n") {
			if strings.HasPrefix(strings.TrimLeft(ln, " "), "~") {
				tildeLines++
			}
		}
		if tildeLines >= 5 {
			vimReady = true
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	c.check(vimReady, "Vim 未正常进入全屏界面: 尾部=%q", tailStr(mustText(p, false), 600))
	_ = p.sendRaw("i")
	c.check(p.waitFor("-- INSERT --", 8*time.Second) == nil, "Vim 未进入 INSERT 模式: %q", tailStr(mustText(p, false), 400))
	for _, r := range "：？中文" {
		_ = p.sendRaw(string(r))
		time.Sleep(70 * time.Millisecond)
	}
	time.Sleep(300 * time.Millisecond)
	vesc, _ := p.text(true)
	c.check(!strings.Contains(vesc, accentSGRForBridge(g.bridgeDir)), "Vim 全屏插入时出现了助手强调色界面")
	_ = p.sendEsc()
	time.Sleep(200 * time.Millisecond)
	_ = p.sendRaw(":w\r")
	time.Sleep(800 * time.Millisecond)
	_ = p.sendRaw(":q\r")
	c.check(p.waitShellIdle(15*time.Second) == nil, "Vim 退出后未回到 shell 提示符")
	if vb, err := os.ReadFile(vimFile); err == nil {
		c.check(strings.Contains(string(vb), "：？中文"), "Vim 写入文件不含完整全角输入: %q", string(vb))
	} else {
		c.failf("读取 Vim 文件失败: %v", err)
	}
	c.check(srv.Count() == httpBeforeVim, "Vim 内全角输入触发了 HTTP 请求")

	// 交互 read 普通与静默读入全角符号。
	read1 := filepath.Join(cwd, "read_normal.txt")
	read2 := filepath.Join(cwd, "read_silent.txt")
	seqR, _, _ := p.lastRecord()
	_ = p.sendRaw("IFS= read -r v; printf '%s' \"$v\" > " + shq(filepath.ToSlash(read1)) + "\r")
	time.Sleep(500 * time.Millisecond)
	_ = p.sendRaw("：foo？bar")
	time.Sleep(300 * time.Millisecond)
	c.check(!p.assistantOpenOnScreen("："), "read 读入 ： 时唤起了助手")
	_ = p.sendRaw("\r")
	c.check(p.waitShellIdle(12*time.Second) == nil, "普通 read 后未回提示符")

	_ = p.sendRaw("IFS= read -r -s v; printf '%s' \"$v\" > " + shq(filepath.ToSlash(read2)) + "\r")
	time.Sleep(500 * time.Millisecond)
	_ = p.sendRaw("：baz？qux")
	time.Sleep(300 * time.Millisecond)
	c.check(!p.assistantOpenOnScreen("？"), "read -s 读入 ？ 时唤起了助手")
	_ = p.sendRaw("\r")
	c.check(p.waitShellIdle(12*time.Second) == nil, "静默 read 后未回提示符")

	if b1, err := os.ReadFile(read1); err == nil {
		c.check(string(b1) == "：foo？bar", "普通 read 内容不一致: %q", string(b1))
	} else {
		c.failf("读取普通 read 输出失败: %v", err)
	}
	if b2, err := os.ReadFile(read2); err == nil {
		c.check(string(b2) == "：baz？qux", "静默 read 内容不一致: %q", string(b2))
	} else {
		c.failf("读取静默 read 输出失败: %v", err)
	}
	lastR, _, _ := p.lastRecord()
	if seqR != nil && lastR != nil {
		c.check(lastR.Seq >= seqR.Seq+2, "两次交互 read 未形成新命令记录")
	}
	c.check(srv.Count() == 0, "A02 全程普通终端交互产生了 %d 次 HTTP 请求", srv.Count())
	c.timings["ctrlc_sleep_ms"] = cancelMs
}

func mustText(p *guiPane, esc bool) string {
	s, _ := p.text(esc)
	return s
}
