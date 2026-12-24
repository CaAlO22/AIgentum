package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"aigentum/terminal/internal/testfake"
)

func countingChildExtra(c *caseCtx) map[string]string {
	return map[string]string{
		"AIGENTUM_SHELL_PATH": c.pe.countShell,
		"VERIFY_COUNT_FILE":   c.pe.countFile,
		"VERIFY_REAL_SHELL":   c.pe.shellPath,
		"AIGENTUM_SHELL_KIND": c.pe.shellKind,
	}
}

func countToolMsgs(r chatRequest) int {
	n := 0
	for _, m := range r.Messages {
		if m.Role == "tool" {
			n++
		}
	}
	return n
}

func reqsForQuestion(srv *testfake.Server, qKey string) []chatRequest {
	var out []chatRequest
	for _, raw := range srv.Requests() {
		cr, err := parseChatRequest(raw)
		if err == nil && strings.Contains(lastUserMessage(cr), qKey) {
			out = append(out, cr)
		}
	}
	return out
}

func toolMsgsWithCmd(cr chatRequest, cmdSub string) []string {
	var out []string
	for _, m := range cr.Messages {
		if m.Role == "tool" {
			for _, tc := range cr.Messages {
				if tc.Role == "assistant" {
					for _, c := range tc.ToolCalls {
						if c.ID == m.ToolCallID && strings.Contains(c.Function.Arguments, cmdSub) {
							out = append(out, m.Content)
						}
					}
				}
			}
		}
	}
	return out
}

func waitShellMenuFor(p *guiPane, cmdSub string, timeout time.Duration) (string, error) {
	// 窄窗格/分栏下命令行与按键行会硬换行插入换行与缩进，统一去空白后匹配。
	cHeader := compactScreenText("── 请求执行一条命令（仅批准这一条）──")
	cCmd := compactScreenText(cmdSub)
	cKeys := compactScreenText("按键:  [y] 运行这一条")
	return p.waitForText(func(s string) bool {
		cs := compactScreenText(s)
		i := strings.LastIndex(cs, cHeader)
		if i < 0 {
			return false
		}
		if lastSel := strings.LastIndex(cs, "选择:"); lastSel > i {
			return false
		}
		tail := cs[i:]
		return strings.Contains(tail, cCmd) && strings.Contains(tail, cKeys)
	}, timeout)
}

func shellMenuVisible(p *guiPane, sub string, d time.Duration) bool {
	_, err := waitShellMenuFor(p, sub, d)
	return err == nil
}

func approveShellMenu(p *guiPane, cmdSub string, timeout time.Duration) error {
	if _, err := waitShellMenuFor(p, cmdSub, timeout); err != nil {
		return err
	}
	time.Sleep(160 * time.Millisecond)
	return p.sendRaw("y")
}

func askSubmit(p *guiPane, text string) error {
	return p.sendRaw("：" + text + "\r")
}

func fileSizeOf(path string) int64 {
	st, err := os.Stat(path)
	if err != nil {
		return -1
	}
	return st.Size()
}

func fileStoppedGrowing(path string, waitAfter time.Duration) bool {
	time.Sleep(waitAfter)
	s1 := fileSizeOf(path)
	time.Sleep(1500 * time.Millisecond)
	s2 := fileSizeOf(path)
	return s1 >= 0 && s1 == s2
}

func runHostA12(c *caseCtx) {
	ss := newScriptServer(func(idx int, raw []byte, cr chatRequest) string {
		u := lastUserMessage(cr)
		nt := countToolMsgs(cr)
		switch {
		case strings.Contains(u, "Q_A12_TEXT_ONLY"):
			return sseTextAnswer("A12_TEXT_ONLY_ANSWER")
		case strings.Contains(u, "Q_A12_SUGGEST_ONLY"):
			return sseWithCallID("suggest", mustJSONCompact(map[string]any{"command": "touch s_only_a12", "explanation": "只问写法建议"}), fmt.Sprintf("a12_sug_%d", idx))
		case strings.Contains(u, "Q_A12_MULTI"):
			if nt == 0 {
				return sseToolCall("shell", mustJSONCompact(map[string]any{"command": "tag=MULTI_OK\ncat <<EOF > multi_a12\n$tag\nEOF", "reason": "验证多行共享环境"}))
			}
			return sseTextAnswer("A12_MULTI_DONE")
		case strings.Contains(u, "Q_A12_TWO"):
			switch nt {
			case 0:
				return sseWithCallID("shell", mustJSONCompact(map[string]any{"command": "touch m1_a12", "reason": "创建第一个标记"}), "a12_two_1")
			case 1:
				return sseWithCallID("shell", mustJSONCompact(map[string]any{"command": "(echo ERR23_A12; touch m2_a12; exit 23)", "reason": "第二条非零退出"}), "a12_two_2")
			default:
				return sseTextAnswer("A12_TWO_DONE")
			}
		case strings.HasPrefix(strings.TrimSpace(u), "Q_A12_DENY_"):
			i := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(u), "Q_A12_DENY_"))
			return sseWithCallID("shell", mustJSONCompact(map[string]any{"command": "touch deny_" + i + "_a12", "reason": "拒绝测试"}), fmt.Sprintf("a12_deny_%s", i))
		case strings.Contains(u, "Q_A12_TAB"):
			return sseWithCallID("shell", mustJSONCompact(map[string]any{"command": "touch tab_a12", "reason": "回填替代运行"}), "a12_tab_1")
		case strings.Contains(u, "Q_A12_BUDGET_CMD"):
			return sseWithCallID("shell", mustJSONCompact(map[string]any{"command": fmt.Sprintf("touch mb_%d_a12", nt), "reason": fmt.Sprintf("预算命令第%d条", nt+1)}), fmt.Sprintf("a12_bc_%d", nt))
		case strings.Contains(u, "Q_A12_REQBUD"):
			if nt < 3 {
				return sseWithCallID("skill_resource", mustJSONCompact(map[string]any{"path": "references/format.md"}), fmt.Sprintf("a12_resource_%d", nt))
			}
			return sseWithCallID("shell", mustJSONCompact(map[string]any{"command": fmt.Sprintf("touch mr_%d_a12", nt), "reason": fmt.Sprintf("请求预算第%d条", nt+1)}), fmt.Sprintf("a12_rb_%d", nt))
		default:
			return sseTextAnswer("A12_DEFAULT")
		}
	})
	defer ss.srv.Close()

	cfg := c.pe.providerCfg("", ss.srv.URL)
	g, p, err := launchProviderGUI(c, "a12main", cfg, c.cwdDir("a12"), countingChildExtra(c))
	if err != nil {
		c.failf("A12 启动失败: %v", err)
		return
	}
	cwd := c.cwdDir("a12")

	// 1. 只问写法：文本回答 1 HTTP 0 执行；suggest Tab 只回填不运行。
	cR := c.countRuns()
	bH := ss.count()
	c.check(askSubmit(p, "Q_A12_TEXT_ONLY 怎么列出文件") == nil, "A12 文本提问失败")
	c.check(p.waitFor("A12_TEXT_ONLY_ANSWER", 15*time.Second) == nil && p.waitShellIdle(15*time.Second) == nil, "文本回答未显示或未回 shell")
	c.check(ss.count()-bH == 1 && c.countRuns() == cR, "只问写法文本回答产生执行或额外 HTTP")

	_ = askSubmit(p, "Q_A12_SUGGEST_ONLY 建议命令")
	c.check(p.waitFor("── 建议命令（不会自动执行）──", 15*time.Second) == nil, "suggest 建议框未出现")
	c.check(p.waitEditLine("touch s_only_a12", 10*time.Second) == nil, "suggest 建议未自动填回提示行")
	c.check(!fileExists(filepath.Join(cwd, "s_only_a12")) && c.countRuns() == cR, "suggest 回填竟执行了命令")
	_ = p.sendRaw("\x03")
	c.check(p.waitShellIdle(10*time.Second) == nil, "清空 suggest 回填后未回 shell")

	// 2. 明确批准两条：逐条确认、退出码与输出准确回传。
	cR = c.countRuns()
	c.check(askSubmit(p, "Q_A12_TWO 分两步建标记") == nil, "A12 两条命令提问失败")
	if c.check(approveShellMenu(p, "touch m1_a12", 15*time.Second) == nil, "第一条命令菜单或批准失败") {
		c.check(p.waitFor("ERR23_A12", 15*time.Second) == nil, "第二条命令输出未在终端流式可见")
	}
	c.check(approveShellMenu(p, "touch m2_a12", 15*time.Second) == nil, "第二条命令菜单未出现（第一条执行未完成？）")
	c.check(p.waitFor("A12_TWO_DONE", 15*time.Second) == nil && p.waitShellIdle(15*time.Second) == nil, "两条命令完成后未回 shell")
	c.check(c.countRuns()-cR == 2, "批准两条命令实际启动子 shell 次数不符: %d", c.countRuns()-cR)
	c.check(fileExists(filepath.Join(cwd, "m1_a12")) && fileExists(filepath.Join(cwd, "m2_a12")), "批准的两条命令标记文件未创建")
	{
		reqs := reqsForQuestion(ss.srv, "Q_A12_TWO")
		c.check(len(reqs) == 3, "两条命令工具循环 HTTP 次数应为 3: %d", len(reqs))
		for _, r := range reqs {
			c.check(toolLinkageOK(r), "工具调用与 tool 消息 ID 未一一对应")
		}
		if len(reqs) == 3 {
			j1, ok1 := toolJSON(reqs[1])
			j2, ok2 := toolJSON(reqs[2])
			// reqs[2] lastToolContent 对应第 2 条工具结果。
			_ = j2
			_ = ok2
			if c.check(ok1, "第 2 轮请求缺少首条 tool 结果") {
				c.check(intValAny(j1["exit_code"]) == 0 && j1["ran"] == true, "第一条 tool exit_code 不符: %v", j1)
			}
			if c.check(ok2, "第 3 轮请求缺少第二条 tool 结果") {
				c.check(intValAny(j2["exit_code"]) == 23 && j2["ran"] == true, "第二条 tool exit_code 应=23: %v", j2)
				c.check(strings.Contains(fmt.Sprint(j2["output"]), "ERR23_A12"), "第二条 tool 输出不含 ERR23_A12: %v", j2["output"])
			}
			tm1 := toolMsgsWithCmd(reqs[2], "m1_a12")
			tm2 := toolMsgsWithCmd(reqs[2], "m2_a12")
			c.check(len(tm1) == 1 && len(tm2) == 1, "应按 ToolCallID 精确关联两条命令的工具结果: %d %d", len(tm1), len(tm2))
		}
	}

	// 3. 单次拒绝：n / Esc / Enter 都不启动命令、不追加请求。
	for i, key := range []string{"n", "esc", "enter"} {
		keyLabel := fmt.Sprintf("%s_%d", key, i)
		qKey := "Q_A12_DENY_" + keyLabel
		mark := filepath.Join(cwd, "deny_"+keyLabel+"_a12")
		cR = c.countRuns()
		c.check(askSubmit(p, qKey) == nil, "拒绝子用例提问失败 %s", keyLabel)
		if !c.check(shellMenuVisible(p, "touch deny_"+keyLabel+"_a12", 15*time.Second), "拒绝子用例菜单未出现 %s", keyLabel) {
			p.escapeToShell()
			continue
		}
		time.Sleep(120 * time.Millisecond)
		switch key {
		case "esc":
			_ = p.sendEsc()
		case "enter":
			_ = p.sendRaw("\r")
		default:
			_ = p.sendRaw(key)
		}
		c.check(p.waitShellIdle(15*time.Second) == nil, "拒绝后未回 shell %s", keyLabel)
		c.check(c.countRuns() == cR && !fileExists(mark), "拒绝后仍执行了命令 %s", keyLabel)
		c.check(len(reqsForQuestion(ss.srv, qKey)) == 1, "拒绝后额外请求了模型 %s: %d", keyLabel, len(reqsForQuestion(ss.srv, qKey)))
		c.check(p.waitFor("已拒绝执行该命令，任务结束", 5*time.Second) == nil, "拒绝结束提示缺失 %s", keyLabel)
	}

	// 4. 回填替代运行：shell 菜单 Tab 只填到当前行不执行。
	cR = c.countRuns()
	c.check(askSubmit(p, "Q_A12_TAB 改用回填") == nil, "shell Tab 提问失败")
	c.check(shellMenuVisible(p, "touch tab_a12", 15*time.Second), "shell Tab 菜单未出现")
	time.Sleep(120 * time.Millisecond)
	_ = p.sendRaw("\t")
	c.check(p.waitEditLine("touch tab_a12", 10*time.Second) == nil, "shell 菜单 Tab 未回填命令到编辑行")
	c.check(c.countRuns() == cR && !fileExists(filepath.Join(cwd, "tab_a12")), "shell 菜单 Tab 后命令被执行")
	_ = p.sendRaw("\x03")
	c.check(p.waitShellIdle(10*time.Second) == nil, "清空回填命令后未回 shell")
	c.check(len(reqsForQuestion(ss.srv, "Q_A12_TAB")) == 1, "shell 菜单 Tab 产生了额外模型请求")

	// Both approvals must precede a single execution with shared shell state.
	cR = c.countRuns()
	multiFile := filepath.Join(cwd, "multi_a12")
	c.check(askSubmit(p, "Q_A12_MULTI") == nil, "多行脚本提问失败")
	for _, step := range []string{"1/2", "2/2"} {
		if !c.check(p.waitFor("逐条批准 "+step, 12*time.Second) == nil, "多行脚本审批未显示 %s", step) {
			p.escapeToShell()
			break
		}
		c.check(c.countRuns() == cR && !fileExists(multiFile), "审批全部完成前意外启动")
		time.Sleep(140 * time.Millisecond)
		_ = p.sendRaw("y")
	}
	c.check(p.waitFor("A12_MULTI_DONE", 12*time.Second) == nil && p.waitShellIdle(12*time.Second) == nil, "多行脚本执行未结束: %q", tailStr(mustText(p, false), 500))
	multiOut, _ := os.ReadFile(multiFile)
	c.check(c.countRuns() == cR+1 && strings.TrimSpace(string(multiOut)) == "MULTI_OK", "多行脚本未保留共享状态或执行次数异常")

	// 5. 命令预算默认 3：前 3 次 y 运行，第 4 条展示审批前即触发预算边界且第 4 条不执行、无第 5 次请求。
	cR = c.countRuns()
	c.check(askSubmit(p, "Q_A12_BUDGET_CMD 连续运行") == nil, "命令预算提问失败")
	for i := 1; i <= 3; i++ {
		cmdSub := fmt.Sprintf("touch mb_%d_a12", i-1)
		if !c.check(shellMenuVisible(p, cmdSub, 15*time.Second), "命令预算第 %d 条菜单未出现", i) {
			p.escapeToShell()
			break
		}
		c.check(c.countRuns()-cR == i-1, "第 %d 条菜单出现时已执行数应为 %d，实际 %d", i, i-1, c.countRuns()-cR)
		time.Sleep(140 * time.Millisecond)
		_ = p.sendRaw("y")
	}
	c.check(p.waitFor("将超过最多 3 条命令预算，本次未运行", 15*time.Second) == nil && p.waitShellIdle(15*time.Second) == nil,
		"第 4 条命令未触发命令预算边界: %q", tailStr(mustText(p, false), 600))
	c.check(c.countRuns()-cR == 3, "命令预算上限后实际执行数 != 3: %d", c.countRuns()-cR)
	c.check(fileExists(filepath.Join(cwd, "mb_2_a12")) && !fileExists(filepath.Join(cwd, "mb_3_a12")), "第 4 条超预算命令竟被执行或第 3 条未执行")
	c.check(len(reqsForQuestion(ss.srv, "Q_A12_BUDGET_CMD")) == 4, "命令预算边界 HTTP 次数应为 4: %d", len(reqsForQuestion(ss.srv, "Q_A12_BUDGET_CMD")))

	// 6. 请求预算默认 6：前三轮读取已激活示例 Skill 的资源，后三轮按 y 执行命令，第 6 次结果后无第 7 次请求。
	cfg.Limits.MaxCommands = 10
	c.check(writeConfigJSON(g.cfgPath, cfg) == nil, "写 MaxCommands=10 配置失败")
	cR = c.countRuns()
	c.check(askSubmit(p, "/skill-brief-output Q_A12_REQBUD 测请求轮次上限") == nil, "请求预算提问失败")
	for i := 4; i <= 6; i++ {
		cmdSub := fmt.Sprintf("touch mr_%d_a12", i-1)
		if !c.check(shellMenuVisible(p, cmdSub, 15*time.Second), "请求预算第 %d 条菜单未出现", i) {
			p.escapeToShell()
			break
		}
		time.Sleep(140 * time.Millisecond)
		_ = p.sendRaw("y")
	}
	c.check(p.waitFor("已达到最多 6 次模型请求预算，已保留已完成结果并停止", 20*time.Second) == nil && p.waitShellIdle(15*time.Second) == nil,
		"未触发 6 轮请求预算边界: %q", tailStr(mustText(p, false), 600))
	c.check(c.countRuns()-cR == 3, "请求预算上限下命令执行数应为 3: %d", c.countRuns()-cR)
	c.check(len(reqsForQuestion(ss.srv, "Q_A12_REQBUD")) == 6, "请求预算 HTTP 总轮数应为 6: %d", len(reqsForQuestion(ss.srv, "Q_A12_REQBUD")))
	c.check(fileExists(filepath.Join(cwd, "mr_5_a12")) && !fileExists(filepath.Join(cwd, "mr_6_a12")), "第 6 轮应运行而第 7 轮不应运行")
	cfg.Limits.MaxCommands = 3
	_ = writeConfigJSON(g.cfgPath, cfg)
}

func intValAny(v any) int {
	switch x := v.(type) {
	case float64:
		return int(x)
	case int:
		return x
	case int64:
		return int(x)
	default:
		return -999999
	}
}

func runHostA13(c *caseCtx) {
	ss := newScriptServer(func(idx int, raw []byte, cr chatRequest) string {
		u := lastUserMessage(cr)
		switch {
		case strings.Contains(u, "Q_A13_ENV"):
			cmd := "echo A13ENV_TAG; printf 'VAR=%s\\n' \"$AG_TEST_VAR_X7\"; if [ -z \"${AIGENTUM_TERMINAL_KEY+x}\" ] && [ -z \"${OPENAI_API_KEY+x}\" ]; then echo SECRET_CLEAN; else echo SECRET_LEAK; fi; python; printf '<%s>\\n' 'a b' 'c:d'; pwd"
			if countToolMsgs(cr) == 0 {
				return sseWithCallID("shell", mustJSONCompact(map[string]any{"command": cmd, "reason": "检查子进程环境与目录"}), fmt.Sprintf("a13_env_%d", idx))
			}
			return sseTextAnswer("A13_ENV_DONE")
		case strings.Contains(u, "Q_A13_CD"):
			if countToolMsgs(cr) == 0 {
				return sseWithCallID("shell", mustJSONCompact(map[string]any{"command": "cd / && pwd", "reason": "子进程切目录"}), "a13_cd_1")
			}
			return sseTextAnswer("A13_CD_DONE")
		case strings.Contains(u, "Q_A13_EXPORT"):
			if countToolMsgs(cr) == 0 {
				return sseWithCallID("suggest", mustJSONCompact(map[string]any{"command": "export A13_PARENT_SET=42", "explanation": "需要持久改变父环境请自行运行"}), "a13_exp_1")
			}
			return sseTextAnswer("SHOULD_NOT_REACH_A13_EXPORT")
		default:
			return sseTextAnswer("A13_DEFAULT")
		}
	})
	defer ss.srv.Close()

	cwdBase := c.cwdDir("a13")
	_, p, err := launchProviderGUI(c, "a13main", c.pe.providerCfg("", ss.srv.URL), cwdBase, countingChildExtra(c))
	if err != nil {
		c.failf("A13 启动失败: %v", err)
		return
	}

	_, _ = p.runShell("export AG_TEST_VAR_X7='env_val_123'", 15*time.Second)
	_, _ = p.runShell("export OPENAI_API_KEY='sk-testShouldNeverLeak999999'", 15*time.Second)
	_, err = p.runShell("mkdir -p venv_bin '子目录 空格'", 15*time.Second)
	c.check(err == nil, "A13 建子目录/venv_bin 失败: %v", err)
	_, err = p.runShell("printf '#!/bin/sh\\necho VENV_PY_OK_123\\n' > venv_bin/python && chmod +x venv_bin/python", 15*time.Second)
	c.check(err == nil, "A13 写虚拟环境 python 失败: %v", err)
	_, err = p.runShell("export VIRTUAL_ENV=\"$PWD/venv\"; export PATH=\"$PWD/venv_bin:$PATH\"; cd '子目录 空格'", 15*time.Second)
	c.check(err == nil, "A13 切换父目录与导出 PATH 失败: %v", err)
	subDir := filepath.Join(cwdBase, "子目录 空格")

	// 子进程环境、工作目录、带引号参数与密钥剥离。
	cR := c.countRuns()
	c.check(askSubmit(p, "Q_A13_ENV 查环境") == nil, "A13 环境提问失败")
	c.check(approveShellMenu(p, "A13ENV_TAG", 15*time.Second) == nil, "A13 环境命令批准菜单未出现")
	c.check(p.waitFor("A13_ENV_DONE", 15*time.Second) == nil && p.waitShellIdle(15*time.Second) == nil, "A13 环境命令未回 shell")
	c.check(c.countRuns()-cR == 1, "A13 环境任务应只启动 1 次助手子 shell: %d", c.countRuns()-cR)
	{
		reqs := reqsForQuestion(ss.srv, "Q_A13_ENV")
		c.check(len(reqs) == 2, "A13 环境任务 HTTP 应为 2: %d", len(reqs))
		if len(reqs) == 2 {
			c.check(toolLinkageOK(reqs[1]), "A13 工具 ID 关联错误")
			j, ok := toolJSON(reqs[1])
			outStr, _ := j["output"].(string)
			c.check(ok && j["exit_code"] == float64(0), "A13 环境子命令 exit_code 非 0: %v", j)
			c.check(strings.Contains(outStr, "VAR=env_val_123"), "子进程未继承导出变量 AG_TEST_VAR_X7: %q", outStr)
			c.check(strings.Contains(outStr, "SECRET_CLEAN") && !strings.Contains(outStr, "SECRET_LEAK"), "密钥变量未从子进程剥离: %q", outStr)
			c.check(!strings.Contains(outStr, fakeAPIKey) && !strings.Contains(outStr, "sk-testShouldNeverLeak999999"), "子进程输出泄漏了密钥值")
			c.check(strings.Contains(outStr, "VENV_PY_OK_123"), "子进程未走父 Shell 修改后的虚拟环境 PATH: %q", outStr)
			c.check(strings.Contains(outStr, "<a b>") && strings.Contains(outStr, "<c:d>"), "带引号参数未按原语义传递: %q", outStr)
			foundSub := false
			for _, ln := range strings.Split(outStr, "\n") {
				ln = strings.TrimSpace(ln)
				if sameDirPath(ln, subDir) {
					foundSub = true
				}
			}
			c.check(foundSub, "子进程工作目录不是父 Shell 当前目录 %q: %q", subDir, tailStr(outStr, 400))
		}
	}

	// 子进程 cd 不改变父 Shell 状态。先跑一次 pwd 让 lastRecord 反映 cd 之后的新目录（记录 CWD 是命令执行前目录）。
	_, errPwd0 := p.runShell("pwd", 15*time.Second)
	c.check(errPwd0 == nil, "A13 cd 前基线 pwd 失败: %v", errPwd0)
	recP0, _, _ := p.lastRecord()
	cR = c.countRuns()
	c.check(askSubmit(p, "Q_A13_CD 子进程切目录") == nil, "A13 cd 提问失败")
	c.check(approveShellMenu(p, "cd / && pwd", 15*time.Second) == nil, "A13 cd 命令菜单未出现")
	c.check(p.waitFor("A13_CD_DONE", 15*time.Second) == nil && p.waitShellIdle(15*time.Second) == nil, "A13 cd 命令未回 shell")
	c.check(c.countRuns()-cR == 1, "A13 cd 子命令执行次数 != 1: %d", c.countRuns()-cR)
	recP1, errPwd := p.runShell("pwd", 15*time.Second)
	_ = errPwd
	if recP0 != nil && recP1 != nil {
		c.check(sameDirPath(recP1.CWD, recP0.CWD) && sameDirPath(recP1.CWD, subDir), "子进程 cd 改变了父 Shell 当前目录: before=%q after=%q", recP0.CWD, recP1.CWD)
	}
	_, err = p.runShell("echo VAR_CHECK_AFTER_CD=$AG_TEST_VAR_X7", 15*time.Second)
	c.check(err == nil && p.waitFor("VAR_CHECK_AFTER_CD=env_val_123", 5*time.Second) == nil, "子进程运行破坏了父 Shell 变量状态")

	// 需要持久改变父环境时通过 suggest 回填，经用户手动 Enter 生效。
	cR = c.countRuns()
	c.check(askSubmit(p, "Q_A13_EXPORT 持久导出") == nil, "A13 export suggest 提问失败")
	c.check(p.waitFor("── 建议命令（不会自动执行）──", 15*time.Second) == nil, "A13 export 建议框未出现")
	c.check(p.waitEditLine("export A13_PARENT_SET=42", 10*time.Second) == nil, "A13 export 未自动填回提示行")
	c.check(c.countRuns() == cR, "回填 export 时助手直接执行了命令")
	_ = p.sendRaw("\r")
	c.check(p.waitShellIdle(15*time.Second) == nil, "手动执行回填 export 后未回 shell")
	_, err = p.runShell("echo A13_GOT=$A13_PARENT_SET", 15*time.Second)
	c.check(err == nil && p.waitFor("A13_GOT=42", 5*time.Second) == nil, "回填的 export 未持久改变父 Shell 环境")
}

func runHostA14(c *caseCtx) {
	cwd := c.cwdDir("a14")
	hbGC := filepath.ToSlash(filepath.Join(cwd, "hb_gc_a14.log"))
	hbTO := filepath.ToSlash(filepath.Join(cwd, "hb_to_a14.log"))
	for _, f := range []string{hbGC, hbTO} {
		_ = os.Remove(f)
	}

	var goneOnce sync.Once
	progressSeen := make(chan struct{})
	clientGone := make(chan struct{})

	srv := testfake.NewRaw(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(io.LimitReader(r.Body, 16<<20))
		if r.Body != nil {
			_ = r.Body.Close()
		}
		cr, _ := parseChatRequest(raw)
		u := lastUserMessage(cr)
		nt := countToolMsgs(cr)
		switch {
		case strings.Contains(u, "Q_A14_STREAM"):
			writeSSEHeaders(w)
			io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"reasoning_content\":\"A14_CHECK\\n正在检查\"}}]}\n\n")
			if fl, ok := w.(http.Flusher); ok {
				fl.Flush()
			}
			select {
			case <-progressSeen:
			case <-r.Context().Done():
				return
			case <-time.After(14 * time.Second):
			}
			io.WriteString(w, sseTextChunk("STREAM_PART_1_A14"))
			if fl, ok := w.(http.Flusher); ok {
				fl.Flush()
			}
			select {
			case <-r.Context().Done():
				goneOnce.Do(func() { close(clientGone) })
			case <-time.After(25 * time.Second):
			}
			return
		case strings.Contains(u, "Q_A14_GC"):
			if nt == 0 {
				cmd := "while true; do echo tick >> '" + hbGC + "'; sleep 0.2; done"
				writeSSE(w, sseWithCallID("shell", mustJSONCompact(map[string]any{"command": cmd, "reason": "后台心跳测试孙进程回收"}), "a14_gc_1"))
			} else {
				writeSSE(w, sseTextAnswer("A14_GC_SHOULD_NOT_CONTINUE"))
			}
		case strings.Contains(u, "Q_A14_TIMEOUT"):
			if nt == 0 {
				cmd := "while true; do echo t >> '" + hbTO + "'; sleep 0.2; done"
				writeSSE(w, sseWithCallID("shell", mustJSONCompact(map[string]any{"command": cmd, "reason": "超时回收测试"}), "a14_to_1"))
			} else {
				writeSSE(w, sseTextAnswer("A14_TIMEOUT_NEXT_OK"))
			}
		case strings.Contains(u, "Q_A14_MASS"):
			if nt == 0 {
				cmd := "awk 'BEGIN{for(i=0;i<30000;i++) printf \"ABCDEFGH01234567\\n\"}'"
				writeSSE(w, sseWithCallID("shell", mustJSONCompact(map[string]any{"command": cmd, "reason": "海量输出排空测试"}), "a14_mass_1"))
			} else {
				writeSSE(w, sseTextAnswer("A14_MASS_DONE"))
			}
		default:
			writeSSE(w, sseTextAnswer("A14_FALLBACK"))
		}
	})
	defer srv.Close()

	cfg := c.pe.providerCfg("", srv.URL)
	g, p, err := launchProviderGUI(c, "a14main", cfg, cwd, countingChildExtra(c))
	if err != nil {
		c.failf("A14 启动失败: %v", err)
		return
	}
	pOther, err := g.splitPane(p.id, "--right", 50, cwd)
	if err != nil {
		c.failf("A14 辅助窗格分栏失败: %v", err)
		return
	}
	_ = pOther.waitShellIdle(20 * time.Second)

	// 1. 流中取消：请求取消、无子命令启动、提示符可再用。
	cR := c.countRuns()
	c.check(askSubmit(p, "Q_A14_STREAM 测流取消") == nil, "A14 流取消提问失败")
	c.check(p.waitFor("A14_CHECK 正在检查", 12*time.Second) == nil, "灰色单行进度未显示: %q", tailStr(mustText(p, false), 350))
	close(progressSeen)
	c.check(p.waitFor("STREAM_PART_1_A14", 12*time.Second) == nil, "流式第一段未显示")
	c.check(!strings.Contains(mustText(p, false), "A14_CHECK"), "正文开始后仍残留思考行")
	t0 := time.Now()
	c.check(p.sendRaw("\x03") == nil, "发送流取消 Ctrl+C 失败")
	c.check(p.waitShellIdle(12*time.Second) == nil, "流取消后未回提示符")
	c.timings["cancel_stream_ms"] = time.Since(t0).Milliseconds()
	select {
	case <-clientGone:
	case <-time.After(3 * time.Second):
		c.failf("流取消后服务端未观察到请求中断（clientGone 未关闭）")
	}
	c.check(c.countRuns() == cR, "流取消意外启动了子命令")
	_, err = p.runShell("echo AFTER_STREAM_CANCEL_A14", 15*time.Second)
	c.check(err == nil, "流取消后提示符不可再次使用: %v", err)
	c.check(p.waitFor("[已取消]", 5*time.Second) == nil, "流取消未显示已取消提示")

	// 2. 孙进程取消：整个任务子树被杀、心跳停止、其他会话正常。
	c.check(askSubmit(p, "Q_A14_GC 跑后台循环") == nil, "A14 孙进程取消提问失败")
	c.check(approveShellMenu(p, "hb_gc_a14.log", 15*time.Second) == nil, "A14 孙进程命令菜单批准失败")
	_, werrGC := waitFileNonEmpty(hbGC, 10*time.Second)
	c.check(werrGC == nil, "孙进程心跳文件未开始写入（命令未真正启动）")
	t0 = time.Now()
	_ = p.sendRaw("\x03")
	c.check(p.waitShellIdle(15*time.Second) == nil, "孙进程取消后未回提示符")
	c.timings["cancel_grandchild_ms"] = time.Since(t0).Milliseconds()
	c.check(fileStoppedGrowing(hbGC, 800*time.Millisecond), "取消后孙进程心跳仍在增长，子树未杀净")
	_, err = pOther.runShell("echo OTHER_SESSION_OK_A14", 15*time.Second)
	c.check(err == nil, "取消后主窗格取消操作影响了其他会话: %v", err)
	_, err = p.runShell("echo PROMPT_REUSE_AFTER_GC_CANCEL", 15*time.Second)
	c.check(err == nil, "孙进程取消后原窗格提示符不可复用: %v", err)
	c.check(!strings.Contains(mustText(p, false), "A14_GC_SHOULD_NOT_CONTINUE"), "取消后仍继续请求模型并继续任务")

	// 3. 命令超时：1s 超时杀掉循环子树，timed_out 回传且恢复 Shell。
	cfgTO := cfg
	cfgTO.Limits.CommandTimeoutSeconds = 1
	c.check(writeConfigJSON(g.cfgPath, cfgTO) == nil, "写 1s 命令超时配置失败")
	c.check(askSubmit(p, "Q_A14_TIMEOUT 跑超时循环") == nil, "A14 超时提问失败")
	c.check(approveShellMenu(p, "hb_to_a14.log", 15*time.Second) == nil, "A14 超时命令批准失败")
	c.check(p.waitFor("A14_TIMEOUT_NEXT_OK", 15*time.Second) == nil && p.waitShellIdle(15*time.Second) == nil, "命令超时后未完成回传或未回 shell")
	c.check(fileStoppedGrowing(hbTO, 500*time.Millisecond), "命令超时后子树仍在写心跳")
	{
		reqs := reqsForQuestion(srv, "Q_A14_TIMEOUT")
		if c.check(len(reqs) == 2, "超时任务 HTTP 次数应为 2: %d", len(reqs)) {
			j, ok := toolJSON(reqs[1])
			c.check(ok && j["timed_out"] == true && j["ran"] == true, "超时 tool 结果 timed_out/ran 不符: %v", j)
		}
	}
	_ = writeConfigJSON(g.cfgPath, cfg)

	// 4. 海量输出：管道排空不卡死，回传截断标注且不超过 4096。
	c.check(askSubmit(p, "Q_A14_MASS 输出大数据") == nil, "A14 海量输出提问失败")
	c.check(approveShellMenu(p, "ABCDEFGH01234567", 15*time.Second) == nil, "A14 海量输出命令批准失败")
	c.check(p.waitFor("A14_MASS_DONE", 20*time.Second) == nil && p.waitShellIdle(15*time.Second) == nil, "海量输出后管道未排空或任务未结束")
	{
		reqs := reqsForQuestion(srv, "Q_A14_MASS")
		if c.check(len(reqs) == 2, "海量输出任务 HTTP 次数应为 2: %d", len(reqs)) {
			j, ok := toolJSON(reqs[1])
			outStr, _ := j["output"].(string)
			c.check(ok && j["truncated"] == true && len([]byte(outStr)) <= 4096, "海量输出截断标注或长度上限不符: trunc=%v len=%d", j["truncated"], len([]byte(outStr)))
		}
	}

	// 5. 关窗（关闭正在运行任务的窗格）期间任务运行：子树被回收，窗口内其他窗格与其他会话正常。
	hbCloseCmd := "ping -n 60 -l 321 127.0.0.1"
	srvC := testfake.NewRaw(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		if r.Body != nil {
			_ = r.Body.Close()
		}
		cr, _ := parseChatRequest(raw)
		if countToolMsgs(cr) == 0 {
			writeSSE(w, sseWithCallID("shell", mustJSONCompact(map[string]any{"command": hbCloseCmd, "reason": "关窗回收测试"}), "close_pane_ping_1"))
		} else {
			writeSSE(w, sseTextAnswer("CLOSE_CASE_DONE_ping"))
		}
	})
	defer srvC.Close()
	gX, pX1, err := launchReadyOpts(c, "a14cclosePane", guiLaunchOpts{
		cfg: c.pe.providerCfg("", srvC.URL), cwd: cwd,
		extraEnv: providerExtraEnv(c.pe, countingChildExtra(c)),
	})
	if c.check(err == nil && gX != nil && pX1 != nil, "关窗子用例启动失败: %v", err) {
		defer gX.close()
		pKeep, serr := gX.splitPane(pX1.id, "--right", 50, cwd)
		if c.check(serr == nil && pKeep != nil && pKeep.waitShellIdle(20*time.Second) == nil, "关窗子用例分栏未就绪: %v", serr) {
			procCount := func(name, needle string) int {
				script := fmt.Sprintf("Get-CimInstance Win32_Process -Filter \"Name='%s'\" | Where-Object { $_.CommandLine -like '*%s*' } | Measure-Object | Select-Object -ExpandProperty Count", name, needle)
				out, _ := exec.Command("powershell.exe", "-NoProfile", "-Command", script).CombinedOutput()
				n := 0
				_, _ = fmt.Sscanf(strings.TrimSpace(string(out)), "%d", &n)
				return n
			}
			c.check(askSubmit(pX1, "关窗任务") == nil, "关窗子用例提问失败")
			c.check(approveShellMenu(pX1, "321", 15*time.Second) == nil, "关窗子用例菜单批准失败")
			started := false
			for i := 0; i < 40; i++ {
				if procCount("ping.exe", "-l 321") >= 1 {
					started = true
					break
				}
				time.Sleep(200 * time.Millisecond)
			}
			if c.check(started, "关窗子用例 ping 子进程未启动") {
				_, kerr := gX.cli(10*time.Second, "", "kill-pane", "--pane-id", fmt.Sprint(pX1.id))
				c.check(kerr == nil, "关窗 kill-pane 失败: %v", kerr)
				paneGone := false
				paneDeadline := time.Now().Add(10 * time.Second)
				for time.Now().Before(paneDeadline) {
					if plist, perr := gX.panes(); perr == nil {
						still := false
						for _, pi := range plist {
							if pi.PaneID == pX1.id {
								still = true
							}
						}
						if !still {
							paneGone = true
							break
						}
					}
					time.Sleep(200 * time.Millisecond)
				}
				c.check(paneGone, "关窗后目标 pane %d 未消失", pX1.id)
				agGone := false
				agDeadline := time.Now().Add(15 * time.Second)
				for time.Now().Before(agDeadline) {
					if procCount("ag.exe", gX.instID) == 0 && procCount("ping.exe", "-l 321") == 0 {
						agGone = true
						break
					}
					time.Sleep(250 * time.Millisecond)
				}
				c.check(agGone, "关窗后窗格内 ag 或命令子树未回收: ag=%d ping=%d", procCount("ag.exe", gX.instID), procCount("ping.exe", "-l 321"))
				c.check(processAlive(gX.lr.PID), "关闭非最后窗格后窗口不应退出")
				if pKeep != nil {
					srec, serr2 := pKeep.runShell("echo SURVIVING_PANE_AFTER_CLOSE_OK", 15*time.Second)
					c.check(serr2 == nil && srec != nil && intVal(srec.ExitCode) == 0, "关窗后同窗口幸存 pane 不可用: rec=%+v err=%v", srec, serr2)
				}
				orec, oerr := p.runShell("echo OTHER_SESSION_AFTER_WIN_CLOSE_OK", 15*time.Second)
				c.check(oerr == nil && orec != nil && intVal(orec.ExitCode) == 0, "关窗后其他会话异常: rec=%+v err=%v", orec, oerr)
			}
		}
	}
}

func pKeepID(p *guiPane) int {
	if p == nil {
		return -1
	}
	return p.id
}

func gXPaneSummary(g *guiInst) string {
	ps, err := g.panes()
	return fmt.Sprintf("panes=%+v err=%v", ps, err)
}

func writeSSEHeaders(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.WriteHeader(http.StatusOK)
}

func sseTextChunk(text string) string {
	j, _ := json.Marshal(map[string]any{
		"choices": []map[string]any{
			{"index": 0, "delta": map[string]any{"content": text}},
		},
	})
	return "data: " + string(j) + "\n\n"
}

func selectedSkillLine(plain string) string {
	lines := strings.Split(plain, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		t := strings.TrimLeft(lines[i], " ")
		if strings.HasPrefix(t, "> ") {
			return strings.TrimSpace(t)
		}
	}
	return ""
}

func runHostA15(c *caseCtx) {
	// 第一部分：无密钥离线候选浏览（绝不发起 HTTP）。
	srv := newFixedFake("A15_SHOULD_NOT_BE_CALLED_OFFLINE")
	defer srv.Close()

	cfgOff := c.pe.providerCfg("", srv.URL)
	gOff, pOff, err := launchReadyOpts(c, "a15off", guiLaunchOpts{
		cfg: cfgOff, homeRoot: c.newHome("a15off"), cwd: c.cwdDir("a15off"),
		extraEnv: mergeEnv(c.pe.baseExtraEnv(), map[string]string{"AG_A15_FORM_ENV_KEY": "fake-a15-form-key"}),
	})
	if err != nil {
		c.failf("A15 离线实例启动失败: %v", err)
		return
	}

	// 1. 只敲 ：/ 不按回车：普通字符留在提示行、不开选择器、0 HTTP；回车后弹一次性扩展列表，单次 Esc 回 Shell。
	_ = pOff.sendRaw("：/")
	time.Sleep(300 * time.Millisecond)
	c.check(!strings.Contains(mustText(pOff, false), "一次性选择"), "只敲 ：/ 未回车不应打开一次性选择器")
	c.check(pOff.sendRaw("\r") == nil, "：/ 回车发送失败")
	_, errExt := pOff.waitForText(func(s string) bool {
		return strings.Contains(s, "一次性选择") && strings.Contains(s, "/skill-") && strings.Contains(s, "/model") && strings.Contains(s, "/clear")
	}, 10*time.Second)
	c.check(errExt == nil, "：/ 回车未弹出一次性扩展列表: %s", tailStr(mustText(pOff, false), 400))
	_ = pOff.sendEsc()
	c.check(pOff.waitShellIdle(10*time.Second) == nil, "：/ 一次性扩展列表单次 Esc 未回 shell")
	c.check(srv.Count() == 0, "：/ 扩展选择阶段产生了 HTTP")
	// pickerTail 只取屏幕最后一个 shell 提示符之后的活跃尾部，避免上一帧选择器文本残留导致误判。
	pickerTail := func(pane *guiPane, raw string) string {
		plain := stripANSICodes(raw)
		if idx := strings.LastIndex(plain, pane.g.ps1); idx >= 0 {
			return plain[idx+len(pane.g.ps1):]
		}
		return plain
	}

	// 2. ：/skill- 回车打开一次性 Skill 选择器（列出 2 个技能），方向键移动选中行（> 前缀）。
	_ = pOff.sendRaw("：/skill-\r")
	_, errMatch2 := pOff.waitForText(func(s string) bool { return strings.Contains(pickerTail(pOff, s), "匹配 2") }, 10*time.Second)
	c.check(errMatch2 == nil, "：/skill- 回车未显示匹配 2 个技能")
	c.check(strings.Contains(selectedSkillLine(pickerTail(pOff, mustText(pOff, false))), "brief-output"), "初始选中行非 brief-output: %q", selectedSkillLine(pickerTail(pOff, mustText(pOff, false))))
	_ = pOff.sendRaw("\x1b[B")
	_, errDown := pOff.waitForText(func(s string) bool { return strings.Contains(selectedSkillLine(pickerTail(pOff, s)), "log-digest") }, 8*time.Second)
	c.check(errDown == nil, "下方向键后选中行未移到 log-digest: %q", selectedSkillLine(pickerTail(pOff, mustText(pOff, false))))
	_ = pOff.sendRaw("\x1b[A")
	_, errUp := pOff.waitForText(func(s string) bool { return strings.Contains(selectedSkillLine(pickerTail(pOff, s)), "brief-output") }, 8*time.Second)
	c.check(errUp == nil, "上方向键后未回到 brief-output")

	// 3. 无参数选择（Tab/Enter）把 ：/skill-brief-output 填回普通 Bash 提示行，用户接着敲参数或 Ctrl+C 放弃，全程 0 模型请求。
	_ = pOff.sendRaw("\t")
	c.check(pOff.waitEditLine("：/skill-brief-output", 8*time.Second) == nil, "Tab 选择后未把技能前缀填到 Bash 提示行: %q", tailStr(mustText(pOff, false), 300))
	_ = pOff.sendRaw("补充参数ABC")
	c.check(pOff.waitFor("补充参数ABC", 5*time.Second) == nil, "选后可在普通提示行继续输入参数")
	c.check(strings.Contains(compactScreenText(mustText(pOff, false)), "/skill-brief-output补充参数ABC"), "参数未接在提示行技能前缀后: %q", tailStr(mustText(pOff, false), 300))
	_ = pOff.sendRaw("\x03")
	c.check(pOff.waitShellIdle(10*time.Second) == nil, "参数草稿 Ctrl+C 未回干净 shell")
	c.check(srv.Count() == 0, "离线 Skill 选择/参数输入阶段产生了 HTTP: %d", srv.Count())

	// 4a. 快速连发 ：/skill-摘要 不回车仍是普通提示行文本（无 burst 吞字、无选择器），Ctrl+C 干净取消。
	_ = pOff.sendRaw("：/skill-摘要")
	c.check(pOff.waitEditLine("：/skill-摘要", 8*time.Second) == nil, "连发 ：/skill-摘要 未出现在普通提示行: %s", tailStr(mustText(pOff, false), 300))
	time.Sleep(250 * time.Millisecond)
	c.check(!strings.Contains(pickerTail(pOff, mustText(pOff, false)), "一次性选择") && srv.Count() == 0, "未按 Enter 就打开了选择器或发了 HTTP")
	_ = pOff.sendRaw("\x03")
	c.check(pOff.waitShellIdle(10*time.Second) == nil, "取消前缀草稿后未回 shell")

	// 4b. ：/skill-摘要 回车打开一次性候选，中文匹配两项（brief-output、log-digest），单次 Esc 直接回 shell。
	_ = pOff.sendRaw("：/skill-摘要\r")
	_, errM2 := pOff.waitForText(func(s string) bool { return strings.Contains(pickerTail(pOff, s), "匹配 2") }, 10*time.Second)
	c.check(errM2 == nil, "：/skill-摘要 回车未匹配两项")
	tailOff := pickerTail(pOff, mustText(pOff, false))
	c.check(strings.Contains(tailOff, "brief-output") && strings.Contains(tailOff, "log-digest"), "：/skill-摘要 候选列表未同时列出两个 Skill")
	_ = pOff.sendEsc()
	c.check(pOff.waitShellIdle(10*time.Second) == nil, "：/skill-摘要 候选单次 Esc 后未回 shell")
	c.check(srv.Count() == 0, "：/skill-摘要 取消产生了 HTTP")

	// 5. ：/skill-bfo 模糊匹配唯一定位 brief-output 但未写确切全名：回车打开一次性候选，选择后填回提示行（不发送模型）。
	_ = pOff.sendRaw("：/skill-bfo\r")
	_, errM1 := pOff.waitForText(func(s string) bool { return strings.Contains(pickerTail(pOff, s), "匹配 1") }, 10*time.Second)
	c.check(errM1 == nil, "：/skill-bfo 回车候选未唯一定位 brief-output")
	c.check(strings.Contains(selectedSkillLine(pickerTail(pOff, mustText(pOff, false))), "brief-output"), "：/skill-bfo 选中行非 brief-output: %q", selectedSkillLine(pickerTail(pOff, mustText(pOff, false))))
	_ = pOff.sendRaw("\r")
	c.check(pOff.waitEditLine("：/skill-brief-output", 8*time.Second) == nil, "Enter 选择后未填回提示行: %q", tailStr(mustText(pOff, false), 300))
	_ = pOff.sendRaw("\x03")
	c.check(pOff.waitShellIdle(10*time.Second) == nil, "选择回填后 Ctrl+C 未回干净 shell")
	c.check(srv.Count() == 0, "选择回填路径产生了 HTTP")

	// 5b. 裸 /bfo 按 ：/bfo 回车提交属于未知扩展：提示用法并直接回普通 Shell，0 HTTP、不弹候选卡住。
	_ = pOff.sendRaw("：/bfo\r")
	c.check(pOff.waitFor("未知扩展", 10*time.Second) == nil, "：/bfo 未提示未知扩展")
	c.check(pOff.waitShellIdle(10*time.Second) == nil, "：/bfo 未知扩展未直接回干净 shell")
	c.check(srv.Count() == 0, "：/bfo 未知扩展产生了 HTTP 请求")

	// 6. 无匹配技能：候选显示无匹配提示，Esc 一次直接回 Shell。
	_ = pOff.sendRaw("：/skill-zzz_no_match_q9\r")
	_, errNone := pOff.waitForText(func(s string) bool { return strings.Contains(pickerTail(pOff, s), "（无匹配项）") }, 10*time.Second)
	c.check(errNone == nil, "无匹配时未显示无匹配提示")
	_ = pOff.sendEsc()
	c.check(pOff.waitShellIdle(10*time.Second) == nil, "无匹配候选 Esc 退出失败")
	c.check(srv.Count() == 0, "整个离线候选流程累计产生了 HTTP 请求: %d", srv.Count())

	// 6b. /model 交互表单第 3 项逐键防漂移 + 保存后自动直接回 Shell（无需再按 Esc）。
	c.check(pOff.waitShellIdle(10*time.Second) == nil, "6b 前 shell 未空闲")
	_ = pOff.sendRaw("：/model\r")
	c.check(pOff.waitFor("1/4 接口 URL", 8*time.Second) == nil, "：/model 回车后第 1 项未出现")
	_ = pOff.sendRaw("\r")
	c.check(pOff.waitFor("2/4 模型名称 model", 5*time.Second) == nil, "交互表单第 2 项未出现")
	_ = pOff.sendRaw("\r")
	c.check(pOff.waitFor("3/4 密钥环境变量名", 5*time.Second) == nil, "交互表单第 3 项未出现")
	time.Sleep(80 * time.Millisecond)
	_ = pOff.sendRaw("\x15")
	time.Sleep(60 * time.Millisecond)
	const formEnvName = "AG_A15_FORM_ENV_KEY"
	for _, ch := range formEnvName {
		_ = pOff.sendRaw(string(ch))
		time.Sleep(60 * time.Millisecond)
	}
	time.Sleep(150 * time.Millisecond)
	formScr, _ := pOff.text(false)
	formLines := strings.Split(formScr, "\n")
	inputIdx, inputRows := -1, 0
	for idx, ln := range formLines {
		if strings.HasPrefix(strings.TrimSpace(ln), "3/4 密钥环境变量名:") {
			inputRows++
			inputIdx = idx
		}
	}
	c.check(inputRows == 1, "第 3 项逐键重绘后屏幕上应只有 1 行 3/4 输入行（无纵向漂移），实际 %d 行: %s", inputRows, tailStr(formScr, 800))
	if inputIdx >= 0 && inputIdx+2 < len(formLines) {
		c.check(strings.HasPrefix(strings.TrimSpace(formLines[inputIdx+1]), "状态：") && strings.HasPrefix(strings.TrimSpace(formLines[inputIdx+2]), "操作："),
			"第 3 项输入行下方未紧跟状态行与操作行（块错位）: %q", formLines[inputIdx:inputIdx+3])
	}
	_ = pOff.sendRaw("\r")
	c.check(pOff.waitFor("4/4 临时密钥", 5*time.Second) == nil, "交互表单第 4 项未出现")
	time.Sleep(60 * time.Millisecond)
	_ = pOff.sendRaw("\r")
	c.check(pOff.waitFor("密钥状态：已从", 10*time.Second) == nil, "交互表单保存后未提示已从环境读取密钥: %s", tailStr(mustText(pOff, false), 400))
	formCfgB, formCfgErr := os.ReadFile(filepath.Join(gOff.homeRoot, "config.json"))
	c.check(formCfgErr == nil && strings.Contains(string(formCfgB), `"api_key_env": "`+formEnvName+`"`) && !strings.Contains(string(formCfgB), "fake-a15-form-key"),
		"交互表单 api_key_env 未正确落盘或泄露密钥: %v", formCfgErr)
	c.check(srv.Count() == 0, "交互表单 /model 配置过程意外产生聊天 HTTP: %d", srv.Count())
	c.check(pOff.waitShellIdle(10*time.Second) == nil, "交互表单保存后未自动直接回干净 shell 提示符")

	// 7. 窄窗格一次性候选浏览与回填。
	narrow, err := gOff.splitPane(pOff.id, "--right", 20, c.cwdDir("a15off"))
	if err != nil {
		c.failf("A15 窄窗格分栏失败: %v", err)
		return
	}
	_ = narrow.waitShellIdle(20 * time.Second)
	_ = narrow.sendRaw("：/skill-\r")
	_, errPicker := narrow.waitForText(func(s string) bool { return strings.Contains(s, "匹配 2") }, 8*time.Second)
	if c.check(errPicker == nil, "窄窗格未打开双项选择器: %q", tailStr(mustText(narrow, false), 300)) {
		moved := 0
		for i := 0; i < 6; i++ {
			key, want := "\x1b[B", "log-digest"
			if i%2 == 1 {
				key, want = "\x1b[A", "brief-output"
			}
			_ = narrow.sendRaw(key)
			_, err := narrow.waitForText(func(s string) bool {
				return strings.Contains(selectedSkillLine(s), want) && strings.Count(s, "匹配 2") == 1 && strings.Count(s, "brief-output") == 1 && strings.Count(s, "log-digest") == 1
			}, 3*time.Second)
			if !c.check(err == nil, "窄窗格移动 %d 后重复或选中行错误: %q", i+1, tailStr(mustText(narrow, false), 400)) {
				break
			}
			moved++
		}
		c.notef("窄窗格上下键移动 %d 次，每次各候选只显示一份", moved)
		_ = narrow.sendRaw("\x1b")
		c.check(narrow.waitShellIdle(8*time.Second) == nil, "窄窗格选择器未恢复提示行")
	}
	_ = narrow.sendRaw("：/skill-bfo\r")
	_, errNM1 := narrow.waitForText(func(s string) bool { return strings.Contains(pickerTail(narrow, s), "匹配 1") }, 10*time.Second)
	c.check(errNM1 == nil, "窄窗格 ：/skill-bfo 回车候选未显示")
	c.check(strings.Contains(compactScreenText(pickerTail(narrow, mustText(narrow, false))), "brief-output"), "窄窗格候选不含 brief-output")
	_ = narrow.sendRaw("\t")
	// 窄窗格长提示会软换行拆行，去空白/换行后比较。
	_, errNFill := narrow.waitForText(func(s string) bool {
		return strings.Contains(compactScreenText(s), compactScreenText("已把 ：/skill-brief-output"))
	}, 8*time.Second)
	c.check(errNFill == nil, "窄窗格选择未提示填回技能前缀")
	// 提示文字先于 ag __exec 退出与 bash 回填 READLINE_LINE 打印；必须等到前缀真的落在最后提示行（已回 readline）再按 Ctrl+C。
	_, errNFilledLine := narrow.waitForText(func(s string) bool {
		t := compactScreenText(pickerTail(narrow, s))
		return strings.Contains(t, "/skill-brief-output") && !strings.Contains(t, "已把")
	}, 8*time.Second)
	c.check(errNFilledLine == nil, "窄窗格技能前缀未填回普通提示行: %s", tailStr(mustText(narrow, false), 300))
	time.Sleep(150 * time.Millisecond)
	_ = narrow.sendRaw("\x03")
	c.check(narrow.waitShellIdle(10*time.Second) == nil, "窄窗格 Ctrl+C 未回 shell: %s", tailStr(mustText(narrow, false), 300))
	c.check(srv.Count() == 0, "窄窗格候选流程产生了 HTTP")
	_ = gOff.killPane(narrow.id)
	c.check(pOff.waitShellIdle(10*time.Second) == nil, "关闭窄窗格后原 pane 未恢复空闲提示符")

	// 8. ：/model 行内参数（基础路径 /v1）回车自动补 /chat/completions 并直接回 Shell。
	_ = pOff.sendRaw("：/model http://127.0.0.1:43210/v1 a15-inline-model none\r")
	modelCfgFile := filepath.Join(gOff.homeRoot, "config.json")
	// 屏幕上可能有上一步表单留下的旧 [已保存]，直接轮询磁盘 config.json 直到新模型与归一化 URL 落盘。
	var rawCfgB []byte
	var readCfgErr error
	cfgDeadline := time.Now().Add(12 * time.Second)
	for time.Now().Before(cfgDeadline) {
		rawCfgB, readCfgErr = os.ReadFile(modelCfgFile)
		if readCfgErr == nil && strings.Contains(string(rawCfgB), "a15-inline-model") &&
			strings.Contains(string(rawCfgB), "http://127.0.0.1:43210/v1/chat/completions") {
			break
		}
		time.Sleep(150 * time.Millisecond)
	}
	c.check(readCfgErr == nil && strings.Contains(string(rawCfgB), "a15-inline-model") && strings.Contains(string(rawCfgB), "http://127.0.0.1:43210/v1/chat/completions") && !strings.Contains(string(rawCfgB), "sk-"), "：/model 未自动补全 URL 落盘: err=%v raw=%s", readCfgErr, string(rawCfgB))
	c.check(srv.Count() == 0, "/model 配置过程意外产生了聊天 HTTP 请求: %d", srv.Count())
	c.check(pOff.waitShellIdle(10*time.Second) == nil, "/model 行内保存后未自动直接回干净 shell")

	// 第二部分：显式 Skill + skill_resource 读取相对资源并进入模型上下文。
	resBodySeen := false
	skillNameSeen := false
	expSrv := testfake.NewRaw(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(io.LimitReader(r.Body, 16<<20))
		if r.Body != nil {
			_ = r.Body.Close()
		}
		cr, _ := parseChatRequest(raw)
		if strings.Contains(cr.allText(), "简报") && strings.Contains(cr.allText(), "总长度不超过 60 个汉字") {
			// 注意系统里 skill 正文也可能提及 references/format.md；检查 tool 消息正文。
			for _, m := range cr.Messages {
				if m.Role == "tool" && strings.Contains(m.Content, "简报") && strings.Contains(m.Content, "总长度不超过 60 个汉字") {
					resBodySeen = true
				}
			}
			if resBodySeen {
				writeSSE(w, sseTextAnswer("EXPLICIT_SKILL_DONE_A15"))
				return
			}
		}
		for _, m := range cr.Messages {
			if m.Role == "system" || m.Role == "user" {
				if strings.Contains(m.Content, "[已激活 Skill：brief-output]") {
					skillNameSeen = true
				}
			}
		}
		if cr.hasTool("skill_resource") && skillNameSeen {
			writeSSE(w, sseWithCallID("skill_resource", `{"path":"references/format.md"}`, "call_a15_res"))
		} else {
			writeSSE(w, sseTextAnswer("EXPLICIT_NO_TOOL_OR_SKILL"))
		}
	})
	defer expSrv.Close()

	gExp, pExp, err := launchProviderGUI(c, "a15exp", c.pe.providerCfg("", expSrv.URL), c.cwdDir("a15exp"), nil)
	if err != nil {
		c.failf("A15 显式 Skill 实例启动失败: %v", err)
		return
	}
	c.check(gExp != nil, "gExp nil")
	// 新链路真实闭环：普通行输入 ：/skill-bf 回车 -> 一次性候选选中 -> 填回 Bash 提示行 -> 直接接着敲参数回车执行。
	_ = pExp.sendRaw("：/skill-bf\r")
	c.check(pExp.waitFor("一次性选择", 10*time.Second) == nil, "A15 显式 /skill-bf 未打开一次性候选")
	_ = pExp.sendRaw("\t")
	c.check(pExp.waitEditLine("：/skill-brief-output", 8*time.Second) == nil, "A15 候选选中未把技能前缀填回提示行: %q", tailStr(mustText(pExp, false), 300))
	argsText := "今天跑通测试 ARGS_Q7"
	_ = pExp.sendRaw(argsText)
	time.Sleep(150 * time.Millisecond)
	_ = pExp.sendRaw("\r")
	c.check(pExp.waitFor("EXPLICIT_SKILL_DONE_A15", 20*time.Second) == nil && pExp.waitShellIdle(15*time.Second) == nil, "显式 Skill 任务未完成回 shell: %q", tailStr(mustText(pExp, false), 800))
	c.check(srv.Count() == 0, "显式 Skill 意外打到了离线无密钥假服务")
	c.check(resBodySeen && skillNameSeen, "显式 Skill 正文/参数或相对参考资源未正确进入模型轮次: bodySeen=%v skillSeen=%v", resBodySeen, skillNameSeen)
	{
		reqs := expSrv.Requests()
		c.check(len(reqs) == 2, "显式 Skill 含一次资源读取应共 2 次 HTTP: %d", len(reqs))
		if len(reqs) >= 1 {
			cr0, _ := parseChatRequest(reqs[0])
			c.check(cr0.hasTool("skill_resource") && cr0.hasTool("suggest") && cr0.hasTool("shell") && !cr0.hasTool("load_skill"),
				"显式 Skill 工具声明不符（应含 skill_resource/suggest/shell，无 load_skill）")
			c.check(lastUserMessage(cr0) == argsText, "显式 Skill 最后用户消息应为参数本身: %q want %q", lastUserMessage(cr0), argsText)
		}
		if len(reqs) == 2 {
			cr1, _ := parseChatRequest(reqs[1])
			c.check(toolLinkageOK(cr1), "skill_resource 工具轮次 ToolCallID 不匹配")
		}
	}

	// 第三部分：自动 Skill 加载（cfg.Skills.Auto = true）与关闭后无隐式加载。
	autoSrv := testfake.NewRaw(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(io.LimitReader(r.Body, 16<<20))
		if r.Body != nil {
			_ = r.Body.Close()
		}
		cr, _ := parseChatRequest(raw)
		u := lastUserMessage(cr)
		switch {
		case strings.Contains(u, "AUTO_SKILL_Q"):
			nt := countToolMsgs(cr)
			if nt == 0 {
				// 从系统候选消息解析 brief-output 的真实 id。
				id := findCandidateID(cr, "brief-output")
				if id == "" {
					writeSSE(w, sseTextAnswer("NO_CANDIDATE_ID_FOUND"))
					return
				}
				writeSSE(w, sseWithCallID("load_skill", mustJSONCompact(map[string]any{"id": id}), "call_a15_load"))
			} else {
				loaded := false
				for _, m := range cr.Messages {
					if m.Role == "tool" && strings.Contains(m.Content, "输出用户给出的文字摘要") {
						loaded = true
					}
				}
				if loaded {
					writeSSE(w, sseTextAnswer("AUTO_SKILL_DONE_A15"))
				} else {
					writeSSE(w, sseTextAnswer("LOAD_RESULT_MISSING_BODY"))
				}
			}
		case strings.Contains(u, "AUTO_OFF_Q"):
			if cr.hasTool("load_skill") {
				writeSSE(w, sseTextAnswer("LOAD_TOOL_OFFERED_WHEN_OFF"))
			} else {
				writeSSE(w, sseTextAnswer("AUTO_OFF_CLEAN_DONE"))
			}
		default:
			writeSSE(w, sseTextAnswer("AUTO_FALLBACK"))
		}
	})
	defer autoSrv.Close()

	cfgAuto := c.pe.providerCfg("", autoSrv.URL)
	cfgAuto.Skills.Auto = true
	gAuto, pAuto, err := launchProviderGUI(c, "a15auto", cfgAuto, c.cwdDir("a15auto"), nil)
	if err != nil {
		c.failf("A15 自动 Skill 实例启动失败: %v", err)
		return
	}
	_ = gAuto
	c.check(askSubmit(pAuto, "请把这段文字整理成一句中文摘要 AUTO_SKILL_Q") == nil, "自动 Skill 提问失败")
	c.check(pAuto.waitFor("AUTO_SKILL_DONE_A15", 20*time.Second) == nil && pAuto.waitShellIdle(15*time.Second) == nil,
		"自动 Skill load_skill 流程未完成: %q", tailStr(mustText(pAuto, false), 800))

	// 关闭自动加载（下一次 ： 读取新 config.json）：系统不再提供 load_skill。
	cfgAuto.Skills.Auto = false
	c.check(writeConfigJSON(gAuto.cfgPath, cfgAuto) == nil, "写 Skills.Auto=false 失败")
	c.check(askSubmit(pAuto, "AUTO_OFF_Q 请总结这句话") == nil, "Auto=false 提问失败")
	c.check(pAuto.waitFor("AUTO_OFF_CLEAN_DONE", 15*time.Second) == nil && pAuto.waitShellIdle(15*time.Second) == nil,
		"Auto=false 后未干净完成或意外提供 load_skill: %q", tailStr(mustText(pAuto, false), 600))
	{
		reqs := reqsForQuestion(autoSrv, "AUTO_SKILL_Q")
		c.check(len(reqs) == 2, "自动 Skill 任务 HTTP 应为 2: %d", len(reqs))
		for _, r := range reqs {
			c.check(toolLinkageOK(r), "自动 Skill 轮次 ToolCallID 不匹配")
		}
		reqsOff := reqsForQuestion(autoSrv, "AUTO_OFF_Q")
		c.check(len(reqsOff) == 1, "Auto=false 任务应只发 1 次 HTTP: %d", len(reqsOff))
	}
}

func findCandidateID(cr chatRequest, skillName string) string {
	const marker = "本轮可选 Skill 候选（仅当用户意图匹配时用 load_skill 按 id 加载，否则忽略）：\n"
	for _, m := range cr.Messages {
		if m.Role != "system" {
			continue
		}
		idx := strings.Index(m.Content, marker)
		if idx < 0 {
			continue
		}
		var list []struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		}
		if err := json.Unmarshal([]byte(m.Content[idx+len(marker):]), &list); err == nil {
			for _, it := range list {
				if it.Name == skillName {
					return it.ID
				}
			}
		}
	}
	return ""
}
