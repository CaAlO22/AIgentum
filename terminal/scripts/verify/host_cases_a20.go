package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"aigentum/terminal/internal/testfake"
)

func runHostA20(c *caseCtx) {
	shellVer := binaryVersion(context.Background(), c.pe.shellPath, "--version")
	wezVer := binaryVersion(context.Background(), c.pe.wezCLI, "--version")
	c.notef("运行环境 OS=%s/%s ShellKind=%s Shell=%s 版本=%q WezTermCLI=%q 模型URL均为 127.0.0.1 回环假服务（网络时间为本机回环 HTTP 时延）",
		runtime.GOOS, runtime.GOARCH, c.pe.shellKind, c.pe.shellPath, shellVer, wezVer)

	// 1. 至少 3 次独立启动计时（第 1 次冷启动，其后暖启动），记录原始毫秒值。
	var coldMs int64
	var warmList []int64
	for i := 0; i < 4; i++ {
		srv := newFixedFake("A20_WARM_PONG")
		cfg := c.pe.providerCfg("", srv.URL)
		t0 := time.Now()
		g, p, err := launchProviderGUI(c, fmt.Sprintf("a20start%d", i), cfg, c.cwdDir(fmt.Sprintf("a20s%d", i)), nil)
		c.check(err == nil, "第 %d 次启动失败: %v", i+1, err)
		if err == nil {
			werr := p.waitShellIdle(25 * time.Second)
			ms := time.Since(t0).Milliseconds()
			c.check(werr == nil, "第 %d 次启动后 shell 未就绪: %v", i+1, werr)
			if i == 0 {
				coldMs = ms
				c.timings["cold_launch_to_shell_ms"] = ms
			} else {
				warmList = append(warmList, ms)
				c.timings[fmt.Sprintf("warm_launch_%d_to_shell_ms", i)] = ms
			}
			// 前 3 个实例顺便测一次新 Tab 建立到提示符就绪耗时。
			if i < 3 {
				nt0 := time.Now()
				tp, serr := g.spawnTab(c.cwdDir("a20s0"))
				c.check(serr == nil, "新 Tab spawnTab 失败: %v", serr)
				if serr == nil {
					c.check(tp.waitShellIdle(25*time.Second) == nil, "新 Tab shell 未就绪")
					tabMs := time.Since(nt0).Milliseconds()
					c.timings[fmt.Sprintf("new_tab_%d_ms", i+1)] = tabMs
					_ = g.killPane(tp.id)
				}
			}
			g.close()
		}
		srv.Close()
	}
	if len(warmList) > 0 {
		var sum int64
		for _, v := range warmList {
			sum += v
		}
		c.timings["warm_launch_avg_ms"] = sum / int64(len(warmList))
	}
	c.notef("启动原始数据：cold=%dms，warm=%vms（含 GUI 拉起、独立配置与 shell 首提示符就绪，wezterm-gui 内部建窗耗时另见 launchTotal）", coldMs, warmList)

	// 2. 完整演示路径（单实例、计数子 shell）+ 模型往返与流取消计时。
	cwd := c.cwdDir("a20demo")
	var cancelOnce sync.Once
	demoGone := make(chan struct{})
	srv := testfake.NewRaw(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(io.LimitReader(r.Body, 16<<20))
		if r.Body != nil {
			_ = r.Body.Close()
		}
		cr, _ := parseChatRequest(raw)
		u := lastUserMessage(cr)
		switch {
		case strings.Contains(u, "Q_A20_STREAM"):
			writeSSEHeaders(w)
			_, _ = io.WriteString(w, sseTextChunk("A20_STREAM_CHUNK_1"))
			if fl, ok := w.(http.Flusher); ok {
				fl.Flush()
			}
			select {
			case <-r.Context().Done():
				cancelOnce.Do(func() { close(demoGone) })
			case <-time.After(20 * time.Second):
			}
			return
		case diagContextMessage(cr) != "":
			writeSSE(w, sseTextAnswer("A20_DIAG_ANSWER_OK"))
		case strings.Contains(u, "怎么查看当前目录"):
			writeSSE(w, sseWithCallID("suggest", mustJSONCompact(map[string]any{"command": "pwd", "explanation": "查看当前目录"}), "a20_sug_pwd"))
		case strings.Contains(cr.allText(), "[已激活 Skill：brief-output]"):
			switch countToolMsgs(cr) {
			case 0:
				writeSSE(w, sseWithCallID("shell", mustJSONCompact(map[string]any{"command": "touch m1_a20", "reason": "演示第1步建标记"}), "a20_sk_1"))
			case 1:
				writeSSE(w, sseWithCallID("shell", mustJSONCompact(map[string]any{"command": "touch m2_a20", "reason": "演示第2步建标记"}), "a20_sk_2"))
			default:
				writeSSE(w, sseWithCallID("shell", mustJSONCompact(map[string]any{"command": "touch m3_a20", "reason": "演示第3步建标记"}), "a20_sk_3"))
			}
		default:
			writeSSE(w, sseTextAnswer("A20_PONG_OK"))
		}
	})
	defer srv.Close()

	g, p, err := launchProviderGUI(c, "a20demo", c.pe.providerCfg("", srv.URL), cwd, countingChildExtra(c))
	if err != nil {
		c.failf("A20 演示实例启动失败: %v", err)
		return
	}
	_ = g
	cR0 := c.countRuns()

	// 逐字键入普通命令：不拉起助手、不扫描 Skill、0 模型请求、子 shell 计数不变。
	typeRun := "echo normal_plain_x7"
	for _, r := range typeRun {
		c.check(p.sendRaw(string(r)) == nil, "逐字键入失败")
		time.Sleep(15 * time.Millisecond)
	}
	c.check(!p.assistantOpenOnScreen("：") && !p.assistantOpenOnScreen("？") && srv.Count() == 0, "普通逐字输入拉起了助手")
	_ = p.sendRaw("\r")
	c.check(p.waitShellIdle(15*time.Second) == nil, "普通命令执行后未回 shell")
	if rec, _, _ := p.lastRecord(); c.check(rec != nil && rec.Command == typeRun && intVal(rec.ExitCode) == 0, "普通命令记录不符: %+v", rec) {
	}
	c.check(srv.Count() == 0 && c.countRuns() == cR0, "普通输入触发了模型请求或助手子进程")

	// pwd 普通命令仍不拉起助手。
	recPwd, err := p.runShell("pwd", 15*time.Second)
	c.check(err == nil && recPwd != nil && intVal(recPwd.ExitCode) == 0 && srv.Count() == 0, "普通 pwd 异常: %v", err)
	c.check(!p.assistantOpenOnScreen("：") && c.countRuns() == cR0, "pwd 拉起助手或触发助手子进程")

	// 普通失败 → ？ 诊断同一条报错，正文包含目录/退出码/输出，且不回退混入更早的普通输出。
	_, err = p.runShell("ls ./a20_missing_xyz", 15*time.Second)
	c.check(err == nil, "A20 失败预置命令执行异常: %v", err)
	recFail, _, _ := p.lastRecord()
	c.check(recFail != nil && intVal(recFail.ExitCode) != 0, "A20 预置失败命令退出码应为非零")
	bH := srv.Count()
	dOut := runDiagnoseFlow(p, srv, "", nil, 30*time.Second)
	c.check(dOut.kind == "shell" && dOut.err == nil && srv.Count() == bH+1, "A20 演示 ？ 诊断未正常完成: kind=%s err=%v", dOut.kind, dOut.err)
	if dOut.kind == "shell" {
		cr, _ := parseChatRequest(dOut.lastReq)
		ctxMsg := diagContextMessage(cr)
		sec := contextOutputSection(ctxMsg)
		c.check(strings.Contains(ctxMsg, "a20_missing_xyz") && contextFieldLine(ctxMsg, "退出状态:") != "0" && contextFieldLine(ctxMsg, "退出状态:") != "",
			"诊断上下文命令/退出状态不符: %q", tailStr(ctxMsg, 400))
		c.check(contextFieldLine(ctxMsg, "执行目录:") != "" && (sameDirPath(contextFieldLine(ctxMsg, "执行目录:"), cwd) || sameDirPath(contextFieldLine(ctxMsg, "执行目录:"), recFail.CWD)),
			"诊断执行目录与 cwd 不符: %q", contextFieldLine(ctxMsg, "执行目录:"))
		c.check(!strings.Contains(sec, "normal_plain_x7"), "诊断输出段混入了更早命令的输出")
	}
	c.check(p.waitFor("A20_DIAG_ANSWER_OK", 5*time.Second) == nil, "诊断假回答未显示")

	// ：怎么查看当前目录 → 建议 pwd → Tab 只填入不执行 → 用户编辑加 -P 后手动运行。
	bH = srv.Count()
	recBeforeSug, _, _ := p.lastRecord()
	c.check(askSubmit(p, "怎么查看当前目录") == nil, "A20 提问 pwd 失败")
	c.check(p.waitFor("── 建议命令（不会自动执行）──", 15*time.Second) == nil, "A20 pwd 建议框未出现")
	c.check(p.waitEditLine("pwd", 10*time.Second) == nil, "A20 suggest 未自动填回 pwd")
	c.check(c.countRuns() == cR0 && srv.Count() == bH+1, "建议回填阶段多跑了子命令或多发了请求")
	_ = p.sendRaw(" -P")
	c.check(p.waitEditLine("pwd -P", 5*time.Second) == nil, "用户未能在回填文本后继续编辑为 pwd -P")
	_ = p.sendRaw("\r")
	c.check(p.waitShellIdle(15*time.Second) == nil, "手动运行 pwd -P 后未回 shell")
	if recAfterP, _, _ := p.lastRecord(); recBeforeSug != nil && recAfterP != nil {
		c.check(recAfterP.Seq > recBeforeSug.Seq && recAfterP.Command == "pwd -P" && intVal(recAfterP.ExitCode) == 0, "pwd -P 执行记录不符: %+v", recAfterP)
	}
	c.check(c.countRuns() == cR0, "回填编辑后由用户手动运行的命令被误记为助手子 shell 执行")

	// 模型往返计时（普通 ask 文本回答）。
	bRT := time.Now()
	c.check(askSubmit(p, "ping") == nil, "模型往返提问失败")
	c.check(p.waitFor("A20_PONG_OK", 15*time.Second) == nil && p.waitShellIdle(15*time.Second) == nil, "模型往返未回 shell")
	c.timings["model_roundtrip_ms"] = time.Since(bRT).Milliseconds()

	// 取消计时与请求中断。
	c.check(askSubmit(p, "Q_A20_STREAM 取消演示") == nil, "A20 取消演示提问失败")
	c.check(p.waitFor("A20_STREAM_CHUNK_1", 12*time.Second) == nil, "A20 流取消首块未显示")
	tC := time.Now()
	_ = p.sendRaw("\x03")
	c.check(p.waitShellIdle(12*time.Second) == nil, "A20 流取消后未回 shell")
	c.timings["cancel_to_shell_ms"] = time.Since(tC).Milliseconds()
	select {
	case <-demoGone:
	case <-time.After(3 * time.Second):
		c.failf("A20 流取消后服务端未观察到请求断开")
	}

	// 显式 Skill + 三次命令提议：两次 y 执行，第三次 n 拒绝结束，不跑第四次请求。
	cRSkill := c.countRuns()
	bH = srv.Count()
	_ = p.sendRaw("：/skill-brief-output 摘要演示参数D20\r")
	c.check(approveShellMenu(p, "touch m1_a20", 20*time.Second) == nil, "Skill 第 1 条命令批准失败")
	c.check(approveShellMenu(p, "touch m2_a20", 20*time.Second) == nil, "Skill 第 2 条命令批准失败")
	_, errW := waitShellMenuFor(p, "touch m3_a20", 20*time.Second)
	if c.check(errW == nil, "Skill 第 3 条命令菜单未出现") {
		time.Sleep(150 * time.Millisecond)
		_ = p.sendRaw("n")
	}
	c.check(p.waitFor("已拒绝执行该命令，任务结束", 15*time.Second) == nil && p.waitShellIdle(15*time.Second) == nil,
		"第三次 n 拒绝后未结束 Skill 任务: %q", tailStr(mustText(p, false), 700))
	c.check(fileExists(filepath.Join(cwd, "m1_a20")) && fileExists(filepath.Join(cwd, "m2_a20")) && !fileExists(filepath.Join(cwd, "m3_a20")),
		"Skill 三条命令批准两条拒绝一条的文件结果不符")
	c.check(c.countRuns()-cRSkill == 2, "Skill 演示任务实际子命令执行次数应为 2: %d", c.countRuns()-cRSkill)
	{
		reqs := reqsForQuestion(srv, "摘要演示参数D20")
		if len(reqs) == 0 {
			// 显式 Skill 最后一条 user 消息为参数本身（前缀带 /brief-output 时可能不同），按上下文标记统计。
			for _, raw := range srv.Requests() {
				cr, e := parseChatRequest(raw)
				if e == nil && strings.Contains(cr.allText(), "[已激活 Skill：brief-output]") {
					reqs = append(reqs, cr)
				}
			}
		}
		c.check(len(reqs) == 3, "Skill 三次提议后拒绝应共 3 次模型请求: %d", len(reqs))
		for i, r := range reqs {
			c.check(toolLinkageOK(r), "Skill 第 %d 轮工具关联不匹配", i+1)
		}
		if len(reqs) > 0 {
			c.check(strings.TrimSpace(lastUserMessage(reqs[0])) == "摘要演示参数D20", "Skill 参数未准确作为用户问题传入: %q", lastUserMessage(reqs[0]))
		}
	}
}
