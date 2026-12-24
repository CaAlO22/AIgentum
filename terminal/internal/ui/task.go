package ui

import (
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/mattn/go-runewidth"

	"aigentum/terminal/internal/agent"
	"aigentum/terminal/internal/bridge"
	"aigentum/terminal/internal/config"
	"aigentum/terminal/internal/redact"
)

func (ui *sessionUI) writeOut(s string) {
	ui.outMu.Lock()
	defer ui.outMu.Unlock()
	_, _ = io.WriteString(ui.out, s)
}

func sPrefixForMode(mode string) string {
	if mode == "diagnose" {
		return "？"
	}
	return "："
}

func cleanText(s string) string {
	s = redact.StripANSI(s)
	return strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' || r >= 32 && r != 127 {
			return r
		}
		return -1
	}, s)
}

func displayMultiline(s string) string {
	return strings.ReplaceAll(cleanText(s), "\n", " ⏎ ")
}

func shellExecutablePath() string {
	if p := os.Getenv("AIGENTUM_SHELL_PATH"); p != "" {
		return p
	}
	if s := os.Getenv("SHELL"); s != "" {
		return s
	}
	return "bash"
}

func shellKindName(rec *bridge.Record) string {
	if k := os.Getenv("AIGENTUM_SHELL_KIND"); k == "bash" || k == "zsh" {
		return k
	}
	if rec != nil && (rec.Shell == "bash" || rec.Shell == "zsh") {
		return rec.Shell
	}
	base := strings.ToLower(shellExecutablePath())
	if strings.Contains(base, "zsh") {
		return "zsh"
	}
	return "bash"
}

func (ui *sessionUI) secretValues() []string {
	var out []string
	names := []string{ui.cfg.Provider.APIKeyEnv, "OPENAI_API_KEY", "AG_API_KEY", "ANTHROPIC_API_KEY", "GITHUB_TOKEN", "AIGENTUM_TERMINAL_KEY"}
	for _, n := range names {
		if n != "" {
			if v, _, ok := config.LookupEnvKey(n); ok && v != "" {
				out = append(out, v)
			}
		}
	}
	return out
}

func configSubmitBlockReason(cr *config.Result) string {
	if cr == nil || len(cr.Errors) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("配置存在错误，已禁用模型请求（终端与本地 Skill 搜索仍可正常使用）：")
	limit := len(cr.Errors)
	if limit > 3 {
		limit = 3
	}
	for i := 0; i < limit; i++ {
		iss := cr.Errors[i]
		b.WriteString(fmt.Sprintf("\n  - %s: %s", iss.Field, iss.Message))
	}
	if len(cr.Errors) > limit {
		b.WriteString(fmt.Sprintf("\n  - 另有 %d 处错误，详见 ag doctor", len(cr.Errors)-limit))
	}
	if cr.Path != "" {
		b.WriteString("\n配置文件: " + cr.Path)
		b.WriteString("\n修正后运行 ag doctor --config \"" + cr.Path + "\" 复查，再重新打开助手。")
	}
	return b.String()
}

func (ui *sessionUI) runSubmittedTask(body, mode, explicitSkillID string, action *bridge.Action) {
	ui.writeOut(ui.r.accent + sPrefixForMode(mode) + "\x1b[0m" + displayMultiline(body) + "\r\n")
	if msg := configSubmitBlockReason(ui.cr); msg != "" {
		ui.writeOut("\x1b[31m[未完成] " + redact.StripANSI(msg) + "\x1b[0m\r\n")
		action.Kind = "done"
		return
	}

	var rec *bridge.Record
	if mode == "diagnose" {
		var ok bool
		rec, body, ok = ui.prepareDiagnosis(body)
		if !ok {
			ui.writeOut("\x1b[2m已取消诊断，未发送模型请求。\x1b[0m\r\n")
			action.Kind = "done"
			return
		}
	}

	ctx := ui.ctx
	type uiMsg struct {
		kind  string
		text  string
		dreq  agent.DecisionRequest
		reply chan agent.Decision
	}
	uiCh := make(chan uiMsg, 128)
	doneCh := make(chan agent.Result, 1)

	sendMsg := func(m uiMsg) bool {
		select {
		case uiCh <- m:
			return true
		case <-ctx.Done():
			return false
		}
	}

	req := agent.Request{
		Mode: mode, Body: body, ExplicitSkillID: explicitSkillID, History: ui.ctxStore.loadHistory(),
		Shell: shellExecutablePath(), ShellKind: shellKindName(rec), PaneID: ui.paneID,
		SessionID: ui.sessionID, CWD: ui.cwd, Record: rec, CurrentCWD: ui.cwd,
	}
	if req.Mode == "diagnose" && req.Record == nil {
		req.Mode = "ask"
	}

	go func() {
		res := agent.Run(ctx, ui.cfg, ui.ix, nil, agent.Callbacks{
			Progress: func(str string) { sendMsg(uiMsg{kind: "progress", text: str}) },
			Text:     func(str string) { sendMsg(uiMsg{kind: "text", text: str}) },
			Status:   func(str string) { sendMsg(uiMsg{kind: "status", text: str}) },
			Output:   func(str string) { sendMsg(uiMsg{kind: "output", text: str}) },
			Decide: func(cbCtx context.Context, dr agent.DecisionRequest) agent.Decision {
				ch := make(chan agent.Decision, 1)
				if !sendMsg(uiMsg{kind: "decide", dreq: dr, reply: ch}) {
					return agent.Decision{Action: "cancel"}
				}
				select {
				case d := <-ch:
					return d
				case <-cbCtx.Done():
					return agent.Decision{Action: "cancel"}
				}
			},
		}, req)
		doneCh <- res
	}()

	textClean := newStreamCleaner()
	outClean := newStreamCleaner()
	atLineStart := true
	inToolOutput := false

	writeClean := func(s string) {
		if s == "" {
			return
		}
		s = strings.ReplaceAll(s, "\n", "\r\n")
		ui.writeOut(s)
		atLineStart = strings.HasSuffix(s, "\n")
	}
	ensureNewline := func() {
		if !atLineStart {
			ui.writeOut("\r\n")
			atLineStart = true
		}
	}
	flushOutBlock := func() {
		if inToolOutput {
			writeClean(outClean.Flush(true))
			ensureNewline()
			ui.writeOut("\x1b[2m[/命令输出]\x1b[0m\r\n")
			atLineStart = true
			inToolOutput = false
		}
	}

	var thinking thinkingLine
	tick := time.NewTicker(250 * time.Millisecond)
	defer tick.Stop()
	handleMsg := func(m uiMsg) {
		if m.kind == "progress" {
			if m.text == "" {
				flushOutBlock()
				ensureNewline()
				thinking.start(ui)
			} else {
				thinking.append(m.text)
			}
			return
		}
		thinking.clear()
		switch m.kind {
		case "text":
			flushOutBlock()
			textClean.Write([]byte(m.text))
			writeClean(textClean.Flush(false))
		case "status":
			flushOutBlock()
			ensureNewline()
			ui.writeOut("\x1b[2m[助手] " + runewidth.Truncate(plainSingleLine(m.text), 200, "…") + "\x1b[0m\r\n")
			atLineStart = true
		case "output":
			if !inToolOutput {
				ensureNewline()
				ui.writeOut("\x1b[2m[命令输出]\x1b[0m\r\n")
				inToolOutput = true
				atLineStart = true
			}
			outClean.Write([]byte(m.text))
			writeClean(outClean.Flush(false))
		case "decide":
			flushOutBlock()
			ensureNewline()
			d := ui.handleDecision(ctx, m.dreq)
			m.reply <- d
			atLineStart = true
		}
	}
	drainUI := func() {
		for {
			select {
			case m := <-uiCh:
				handleMsg(m)
			default:
				return
			}
		}
	}

	ctxDone := ctx.Done()
	for {
		select {
		case m := <-uiCh:
			handleMsg(m)
		case ev, ok := <-ui.rd.Events():
			if !ok {
				ui.cancel()
				continue
			}
			if ev.Kind == EvCtrlC || ev.Kind == EvEOF {
				ui.cancel()
			}
		case <-tick.C:
			thinking.draw()
		case <-ctxDone:
			// agent.Run 收到 ctx 取消后会返回；继续等 doneCh 回收结果
			ctxDone = nil
		case res := <-doneCh:
			// agent.Run 返回后不会再写 uiCh，先排空缓冲中的流式消息再收尾。
			drainUI()
			thinking.clear()
			writeClean(textClean.Flush(true))
			flushOutBlock()
			ensureNewline()
			action.Kind = "done"
			action.Text = ""
			fill := ui.printTaskResult(res)
			if res.Kind == "suggest" && fill != "" && redact.CheckCommand(fill, 8192) == nil {
				action.Kind = "fill"
				action.Text = fill
			}
			if ctx.Err() == nil {
				qText := strings.TrimSpace(body)
				if mode == "diagnose" {
					if qText != "" {
						qText = "？" + qText
					} else {
						qText = "（请解释上一条命令）"
					}
				}
				if qText != "" {
					if answer := contextAnswerText(res); answer != "" {
						ui.ctxStore.append(qText, answer)
					}
				}
			}
			return
		}
	}
}

// contextAnswerText 把一轮结果整理成写入窗格上下文的最终回答文本。
// answer 是普通回答；suggest 也属于完整回答（用户问写法、助手给出建议命令），
// 需要把建议命令与说明一起保存，否则下一轮追问时模型看不到上一轮给出的命令。
func contextAnswerText(res agent.Result) string {
	switch res.Kind {
	case "answer":
		return strings.TrimSpace(res.Answer)
	case "suggest", "done":
		// suggest：建议命令自动回填或等待 Tab 回填；done 且带 SuggestCommand：
		// 多行建议被用户 Esc/Enter 放弃回填，但本轮仍给出了完整答案，都要保留在上下文里。
		if res.Kind == "done" && strings.TrimSpace(res.SuggestCommand) == "" {
			return ""
		}
		var b strings.Builder
		if t := strings.TrimSpace(res.Answer); t != "" {
			b.WriteString(t)
		}
		if cmd := strings.TrimSpace(res.SuggestCommand); cmd != "" {
			if b.Len() > 0 {
				b.WriteString("\n\n")
			}
			b.WriteString("建议命令：\n```sh\n")
			b.WriteString(cmd)
			b.WriteString("\n```")
		}
		if ex := strings.TrimSpace(res.SuggestExplanation); ex != "" {
			if b.Len() > 0 {
				b.WriteString("\n")
			}
			b.WriteString("说明：" + ex)
		}
		return strings.TrimSpace(b.String())
	default:
		return ""
	}
}

func (ui *sessionUI) printTaskResult(res agent.Result) string {
	reason := redact.StripANSI(res.StoppedReason)
	switch res.Kind {
	case "error":
		ui.writeOut("\x1b[31m[未完成] " + reason + "\x1b[0m\r\n")
	case "limit":
		ui.writeOut("\x1b[33m[预算边界] " + reason + "\x1b[0m\r\n")
	case "cancel":
		ui.writeOut("\x1b[2m[已取消] " + reason + "\x1b[0m\r\n")
	case "suggest":
		if reason != "" {
			ui.writeOut("\x1b[2m" + reason + "\x1b[0m\r\n")
		}
		ui.writeOut("\x1b[2m[建议命令已填入下一条命令行，未自动执行]\x1b[0m\r\n")
		return res.FillText
	default:
		if reason != "" {
			ui.writeOut("\x1b[2m" + reason + "\x1b[0m\r\n")
		}
	}
	return ""
}

// prepareDiagnosis 冻结记录、按需读取本窗格终端输出，并在敏感/截断/不完整或异常时取得明确确认。
// 返回 (记录或 nil, 最终正文, 是否继续)。
func (ui *sessionUI) prepareDiagnosis(body string) (*bridge.Record, string, bool) {
	if !bridgeDirOK(ui.bridgeDir) || !tokenIDRE.MatchString(ui.instID) || ui.sessionID == "" {
		return ui.contextMissingFallback(body, "当前窗格未绑定可用的桥接目录")
	}
	br, err := bridge.New(ui.bridgeDir, ui.instID)
	if err != nil {
		return ui.contextMissingFallback(body, "无法打开窗格桥接目录")
	}
	br.Timeout = 1200 * time.Millisecond
	if ms, err := strconv.Atoi(strings.TrimSpace(os.Getenv("AIGENTUM_CAPTURE_TIMEOUT_MS"))); err == nil && ms >= 100 && ms <= 5000 {
		br.Timeout = time.Duration(ms) * time.Millisecond
	}

	recVal, err := br.ReadShellRecord(ui.sessionID)
	rec := &recVal
	if err != nil || rec.Seq <= 0 || rec.PaneID != ui.paneID || rec.SessionID != ui.sessionID {
		return ui.contextMissingFallback(body, "本窗格尚未记录可核验的上一条已完成命令")
	}

	// 冻结元数据后立即请求宿主读取该窗格语义区输出。
	frozen := rec
	_ = frozen
	ui.writeOut("\x1b[2m[正在读取上一条命令输出…]\x1b[0m\r\n")
	capCtx, cancel := context.WithTimeout(ui.ctx, br.Timeout+500*time.Millisecond)
	captured, capErr := br.Submit(capCtx, *rec, func(reqID string) error {
		token := base64.StdEncoding.EncodeToString([]byte(reqID))
		ui.writeOut("\x1b]1337;SetUserVar=ag_capture_req=" + token + "\x07")
		return nil
	})
	cancel()

	if capErr == nil {
		captured.Command = rec.Command
		captured.CWD = rec.CWD
		captured.ExitCode = rec.ExitCode
		rec = &captured
	}
	if capErr != nil || rec.Capture == bridge.CaptureUnavailable {
		msg := "上一条命令输出读取超时或不可用，未自动上传整屏。"
		ch := ui.showMenu(msg, map[string]string{
			"f":   "仅发送命令、目录、退出码等字段（不带终端输出）",
			"m":   "手动输入说明后提问",
			"esc": "取消本次诊断（不发请求）",
		})
		switch ch {
		case "f":
			rec.Output = ""
			rec.Capture = bridge.CaptureUnavailable
			rec.Truncated = false
			return rec, body, true
		case "m":
			return ui.manualFallback(body)
		default:
			return nil, body, false
		}
	}

	cleanRec, redacted := bridge.SanitizeRecord(*rec, ui.cfg.Limits.ContextBytes, ui.secretValues()...)
	if redacted || cleanRec.Truncated || cleanRec.Capture != bridge.CaptureComplete {
		preview := bridge.FormatContext(cleanRec, ui.cwd, ui.cfg.Limits.ContextBytes)
		ch := ui.showMenuWithPreview("以下脱敏/裁剪后的内容将随诊断发送，请确认：", preview, map[string]string{
			"y":   "确认发送以上内容",
			"d":   "删减：不带命令输出，仅发送命令与退出码字段",
			"esc": "取消本次诊断",
		})
		switch ch {
		case "y":
			rec = &cleanRec
			return rec, body, true
		case "d":
			cleanRec.Output = ""
			cleanRec.Truncated = false
			cleanRec.Capture = bridge.CapturePartial
			rec = &cleanRec
			return rec, body, true
		default:
			return nil, body, false
		}
	}
	rec = &cleanRec
	return rec, body, true
}

func (ui *sessionUI) contextMissingFallback(body, reason string) (*bridge.Record, string, bool) {
	choices := map[string]string{
		"m":   "手动输入上下文说明后提问",
		"esc": "取消（未执行过命令时不读取整屏）",
	}
	if strings.TrimSpace(body) != "" {
		choices["enter"] = "仅用当前已输入的问题提交，不附带命令记录"
	}
	ch := ui.showMenu(reason+"。缺少上下文时不会静默上传屏幕。", choices)
	switch ch {
	case "m":
		return ui.manualFallback(body)
	case "enter":
		if strings.TrimSpace(body) != "" {
			return nil, body, true
		}
	}
	return nil, body, false
}

func (ui *sessionUI) manualFallback(body string) (*bridge.Record, string, bool) {
	txt, ok := ui.miniInput("输入要提供给助手的说明（Enter 确认，Esc 取消）：", body)
	if !ok || strings.TrimSpace(txt) == "" {
		return nil, body, false
	}
	return nil, txt, true
}

// previewForMenu 将预览按当前窗格宽度和高度截断，保证标题与按键行始终留在可视区域内。
func previewForMenu(s string, cols, maxRows int) string {
	width := cols - 4
	if width < 20 {
		width = 20
	}
	maxLines := maxRows - 10
	if maxRows < 8 {
		maxLines = 14
	}
	if maxLines < 4 {
		maxLines = 4
	}
	if maxLines > 40 {
		maxLines = 40
	}
	var lines []string
	for _, ln := range strings.Split(s, "\n") {
		rs := []rune(ln)
		if len(rs) == 0 {
			lines = append(lines, "")
			continue
		}
		for len(rs) > 0 {
			w, n := 0, 0
			for n < len(rs) && w+runewidth.RuneWidth(rs[n]) <= width {
				w += runewidth.RuneWidth(rs[n])
				n++
			}
			if n == 0 {
				n = 1
			}
			lines = append(lines, string(rs[:n]))
			rs = rs[n:]
		}
	}
	truncated := false
	if len(lines) > maxLines {
		lines = lines[:maxLines]
		truncated = true
	}
	out := strings.Join(lines, "\n")
	if len(out) > 8000 {
		out = strings.ToValidUTF8(out[:8000], "")
		truncated = true
	}
	if truncated {
		out += "\n…[预览已缩短，实际发送内容仍按上述长度上限发送]…"
	}
	return out
}

// showMenu 打印选项并等待单个明确按键。粘贴事件与未知键一律忽略。
func (ui *sessionUI) showMenu(title string, choices map[string]string) string {
	return ui.showMenuWithPreview(title, "", choices)
}

func (ui *sessionUI) showMenuWithPreview(title, preview string, choices map[string]string) string {
	var b strings.Builder
	b.WriteString("\x1b[1m" + plainSingleLine(title) + "\x1b[0m\r\n")
	if preview != "" {
		pv := previewForMenu(cleanText(preview), ui.r.cols, ui.r.maxRows)
		pv = strings.ReplaceAll(pv, "\n", "\r\n")
		b.WriteString("\x1b[2m" + pv + "\x1b[0m\r\n")
	}
	// 固定顺序便于阅读和测试预期
	order := []string{"y", "enter", "f", "d", "m", "esc"}
	printed := map[string]bool{}
	writeLine := func(k string) {
		if label, ok := choices[k]; ok {
			labelText := strings.ToUpper(k)
			if k == "esc" {
				labelText = "Esc"
			} else if k == "enter" {
				labelText = "Enter"
			}
			b.WriteString("  [" + labelText + "] " + plainSingleLine(label) + "\r\n")
			printed[k] = true
		}
	}
	for _, k := range order {
		writeLine(k)
	}
	for k := range choices {
		if !printed[k] {
			writeLine(k)
		}
	}
	ui.rd.Drain()
	ui.writeOut(b.String())

	valid := make(map[string]bool, len(choices))
	for k := range choices {
		valid[k] = true
	}
	for {
		ev := ui.rd.Next(ui.ctx)
		if ui.ctx.Err() != nil || ev.Kind == EvEOF {
			return "esc"
		}
		var key string
		switch ev.Kind {
		case EvRune:
			key = strings.ToLower(string(ev.Rune))
		case EvEnter:
			key = "enter"
		case EvEsc, EvCtrlC:
			key = "esc"
		default:
			continue
		}
		if valid[key] {
			ui.writeOut("选择: " + strings.ToUpper(key) + "\r\n")
			return key
		}
	}
}

func (ui *sessionUI) miniInput(prompt, initial string) (string, bool) {
	rs := []rune(initial)
	cur := len(rs)
	defer ui.r.clearFrame()
	for {
		before := string(rs[:cur])
		after := string(rs[cur:])
		vis := before + after
		ui.r.draw("› ", vis, len(before), prompt, nil)
		ev := ui.rd.Next(ui.ctx)
		if ui.ctx.Err() != nil {
			return "", false
		}
		switch ev.Kind {
		case EvRune:
			if ev.Rune >= 32 && ev.Rune != 127 {
				rs = append(rs[:cur], append([]rune{ev.Rune}, rs[cur:]...)...)
				cur++
			}
		case EvPaste:
			add := []rune(strings.ReplaceAll(plainSingleLine(ev.Text), "\n", " "))
			nr := make([]rune, 0, len(rs)+len(add))
			nr = append(nr, rs[:cur]...)
			nr = append(nr, add...)
			nr = append(nr, rs[cur:]...)
			rs = nr
			cur += len(add)
		case EvBackspace:
			if cur > 0 {
				rs = append(rs[:cur-1], rs[cur:]...)
				cur--
			}
		case EvLeft:
			if cur > 0 {
				cur--
			}
		case EvRight:
			if cur < len(rs) {
				cur++
			}
		case EvHome:
			cur = 0
		case EvEnd:
			cur = len(rs)
		case EvCtrlU:
			rs = rs[cur:]
			cur = 0
		case EvEnter:
			ui.r.clearFrame()
			return string(rs), true
		case EvEsc, EvCtrlC, EvEOF:
			ui.r.clearFrame()
			return "", false
		}
	}
}

func wrapDisplay(s string, width int) string {
	if width < 20 {
		width = 60
	}
	lines := strings.Split(s, "\n")
	var out []string
	for _, ln := range lines {
		runes := []rune(ln)
		for len(runes) > 0 {
			w := 0
			n := 0
			for n < len(runes) && w+runewidth.RuneWidth(runes[n]) <= width {
				w += runewidth.RuneWidth(runes[n])
				n++
			}
			if n == 0 {
				n = 1
			}
			out = append(out, string(runes[:n]))
			runes = runes[n:]
		}
		if len(runes) == 0 && ln == "" {
			out = append(out, "")
		}
	}
	return strings.Join(out, "\r\n        ")
}

func (ui *sessionUI) handleDecision(ctx context.Context, dr agent.DecisionRequest) agent.Decision {
	width := ui.r.cols - 10
	var b strings.Builder
	multi := strings.Contains(dr.Command, "\n")
	preview := wrapDisplay(dr.Command, width)
	if multi {
		lines := strings.Split(dr.Command, "\n")
		for i, line := range lines {
			lines[i] = fmt.Sprintf("%3d │ %s", i+1, line)
		}
		preview = fmt.Sprintf("共 %d 行\r\n%s", len(lines), strings.Join(lines, "\r\n"))
	}
	if dr.Kind == "shell" {
		if dr.Total > 1 {
			fmt.Fprintf(&b, "\x1b[1m── 逐条批准 %d/%d（第 %d 行，第 %d 字节起）──\x1b[0m\r\n", dr.Index, dr.Total, dr.StartLine, dr.StartColumn)
			b.WriteString("全部批准后在同一子 Shell 中运行全文，拒绝任一条则整段不运行。\r\n")
		} else {
			b.WriteString("\x1b[1m── 请求执行一条命令（仅批准这一条）──\x1b[0m\r\n")
		}
		b.WriteString("  Shell: " + plainSingleLine(dr.ShellKind) + " (" + plainSingleLine(shellExecutablePath()) + ")\r\n")
		b.WriteString("  目录:  " + plainSingleLine(dr.CWD) + "\r\n")
		b.WriteString("  命令:  " + preview + "\r\n")
		b.WriteString("  原因:  " + plainSingleLine(dr.Reason) + "\r\n")
		b.WriteString("  回传:  合并输出最多 4 KiB（去 ANSI、脱敏后回传模型）\r\n")
		if dr.Total > 1 {
			b.WriteString("  按键:  [y] 批准这一条   [Tab] 整段回填不执行   [n/Esc/Enter] 拒绝整段   [Ctrl+C] 取消任务\r\n")
		} else {
			b.WriteString("  按键:  [y] 运行这一条   [Tab] 回填不执行   [n/Esc/Enter] 拒绝并结束   [Ctrl+C] 取消任务\r\n")
		}
	} else {
		b.WriteString("\x1b[1m── 建议命令（不会自动执行）──\x1b[0m\r\n")
		b.WriteString("  命令:  " + preview + "\r\n")
		b.WriteString("  说明:  " + plainSingleLine(dr.Reason) + "\r\n")
		if multi {
			b.WriteString("  [Tab] 回填全部行供编辑   [Esc/Enter] 放弃   [Ctrl+C] 取消任务\r\n")
		} else {
			b.WriteString("  动作:  自动填入下一条命令行供你编辑，不会自动执行\r\n")
			ui.rd.Drain()
			ui.writeOut(b.String())
			return agent.Decision{Action: "tab"}
		}
	}
	ui.rd.Drain()
	shownAt := time.Now()
	ui.writeOut(b.String())

	for {
		select {
		case <-ctx.Done():
			ui.writeOut("选择: 取消（任务中断）\r\n")
			return agent.Decision{Action: "cancel"}
		case ev, ok := <-ui.rd.Events():
			if !ok {
				return agent.Decision{Action: "cancel"}
			}
			switch ev.Kind {
			case EvCtrlC:
				ui.cancel()
				ui.writeOut("选择: Ctrl+C 取消任务\r\n")
				return agent.Decision{Action: "cancel"}
			case EvTab:
				ui.writeOut("选择: Tab 回填到命令行（不执行）\r\n")
				return agent.Decision{Action: "tab"}
			case EvEsc, EvEnter:
				if dr.Kind == "shell" {
					ui.writeOut("选择: 拒绝执行\r\n")
					return agent.Decision{Action: "deny"}
				}
				ui.writeOut("选择: 放弃回填\r\n")
				return agent.Decision{Action: "cancel"}
			case EvRune:
				if ev.Rune == 'y' && dr.Kind == "shell" {
					// 只接受提示显示之后主动按下的单个 'y'
					if time.Since(shownAt) < 30*time.Millisecond {
						continue
					}
					if dr.Total > dr.Index {
						ui.writeOut("选择: y 已批准这一条，等待其余审批\r\n")
					} else {
						ui.writeOut("选择: y 批准运行一次\r\n")
					}
					return agent.Decision{Action: "approve"}
				}
				if ev.Rune == 'n' || ev.Rune == 'q' {
					if dr.Kind == "shell" {
						ui.writeOut("选择: n 拒绝执行\r\n")
						return agent.Decision{Action: "deny"}
					}
					ui.writeOut("选择: 放弃回填\r\n")
					return agent.Decision{Action: "cancel"}
				}
			}
		}
	}
}
