// input.go：输入管线。读取用户输入并路由：
// 审批响应 > 斜杠命令（命令表驱动）> 普通用户消息。
//
// 交互式终端下运行内置的 raw 模式行编辑器（编辑键：可打印字符含
// UTF-8、退格、Enter；控制键：Ctrl+V 粘贴剪贴板图像/文本、
// Ctrl+I/Tab 打开文件选择（图像入附件，文本文件并入消息）、
// 双击 ESC 打断模型输出；Ctrl+C 走信号路径由 main 处理）。
// raw 模式不可用（stdin 重定向 / 非 Windows）时回落到按行读取。
package main

import (
	"bufio"
	"encoding/base64"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"aigentum/internal/cui"
	"aigentum/internal/ipc"
	"aigentum/internal/protocol"
)

// 附件尺寸上限：图像 4MB（base64 后约 5.3MB，协议行上限 8MB）；
// 单个文本附件 256KB。
const (
	maxImageBytes = 4 << 20
	maxTextBytes  = 256 << 10
)

// escDoubleWindow 双击 ESC 的判定窗口。
const escDoubleWindow = 500 * time.Millisecond

// exitCommands 直接退出会话的命令。
var exitCommands = map[string]bool{
	"/exit": true,
	"/quit": true,
	"/bye":  true,
}

// slashCommands 斜杠命令表：命令 -> 发送的协议消息类型。
// /img（剪贴板/路径附件）、/resume（带参数）与 /exit 系列由输入循环特判。
var slashCommands = map[string]string{
	"/new":      protocol.TypeNewSession,
	"/undo":     protocol.TypeUndo,
	"/redo":     protocol.TypeRedo,
	"/sessions": protocol.TypeListSessions,
	"/skills":   protocol.TypeListSkills,
	"/todo":     protocol.TypeListTodos,
	"/init":     protocol.TypeInitEnv,
}

// attState 输入管线的待发送附件。
type attState struct {
	images []protocol.ImageData // 图像附件（base64）
	texts  []string             // 文本附件块（提交时并入消息正文）
}

// inputLoop 读取用户输入并发送给 core。
func inputLoop(link *ipc.Link, u *ui) {
	restore, err := makeRaw()
	if err != nil {
		cui.Debugf("input: raw mode unavailable (%v), fallback to line mode", err)
		lineInputLoop(link, u)
		return
	}
	setRestoreInput(restore)
	defer restoreTerminal()
	ed := &editor{u: u, link: link}
	ed.rawInputLoop()
}

// ---- raw 模式行编辑器 ----

// editor raw 模式行编辑器：单 goroutine（输入循环）串行使用。
type editor struct {
	u    *ui
	link *ipc.Link
	att  attState

	buf     []byte    // 当前行缓冲（UTF-8 字节）
	utf8    []byte    // 未完成的多字节序列
	queue   []string  // 粘贴文本中排队的后续行
	lastESC time.Time // 上次 ESC 按键时刻（双击判定）
}

// rawInputLoop 主循环：读行 -> 路由。
func (e *editor) rawInputLoop() {
	for {
		line, ok := e.readLine()
		if !ok {
			return // stdin 关闭
		}
		if e.route(line) {
			return // 退出命令
		}
	}
}

// route 处理一行输入；返回 true 表示退出输入循环。
func (e *editor) route(line string) bool {
	input := strings.TrimSpace(line)
	cui.Debugf("input: read line %q", input)

	// 审批等待中：输入行作为审批响应（默认拒绝）
	if id := e.u.pendingApproval(); id != "" {
		e.u.sendApproval(e.link, id, input)
		return false
	}
	if input == "" {
		// 空行时若不在流式中，重新打印提示符
		e.u.repromptIfIdle()
		return false
	}
	if exitCommands[input] {
		cui.Debugf("input: shutdown command")
		_ = e.link.Send(protocol.Message{Type: protocol.TypeShutdown})
		return true
	}
	if input == "/img" || strings.HasPrefix(input, "/img ") {
		e.cmdAttach(strings.TrimSpace(strings.TrimPrefix(input, "/img")))
		return false
	}
	if msgType, ok := slashCommands[input]; ok {
		cui.Debugf("input: command %s -> %s", input, msgType)
		_ = e.link.Send(protocol.Message{Type: msgType})
		return false
	}
	if input == "/resume" || strings.HasPrefix(input, "/resume ") {
		id := strings.TrimSpace(strings.TrimPrefix(input, "/resume"))
		cui.Debugf("input: resume id=%q", id)
		_ = e.link.Send(protocol.Message{Type: protocol.TypeResume, Content: id})
		return false
	}

	// 普通用户消息：文本附件并入正文，图像走 Images 字段
	content := input
	if len(e.att.texts) > 0 {
		var sb strings.Builder
		sb.WriteString(input)
		for _, t := range e.att.texts {
			sb.WriteString("\n\n")
			sb.WriteString(t)
		}
		content = sb.String()
	}
	msg := protocol.Message{Type: protocol.TypeUserInput, Content: content}
	if len(e.att.images) > 0 {
		msg.Images = e.att.images
	}
	nImgs, nTexts := len(msg.Images), len(e.att.texts)
	e.att = attState{}
	cui.Debugf("input: >> user_input %q (images=%d, texts=%d)", input, nImgs, nTexts)
	if err := e.link.Send(msg); err != nil {
		fmt.Fprintf(os.Stderr, "ag-cui: send failed: %v\n", err)
		return true
	}
	return false
}

// readLine 读取并回显一行用户输入。
func (e *editor) readLine() (string, bool) {
	// 粘贴排队的行直接提交（模拟旧行为：多行粘贴逐行生效）
	if len(e.queue) > 0 {
		line := e.queue[0]
		e.queue = e.queue[1:]
		e.writeOut(cui.Dim + line + cui.Reset + "\n")
		e.u.lineSubmitted()
		return line, true
	}

	e.buf = e.buf[:0]
	e.utf8 = e.utf8[:0]
	e.syncTyping()
	atLineStart := true
	var b [1]byte

	for {
		n, err := os.Stdin.Read(b[:])
		if err != nil || n == 0 {
			return "", false // stdin 关闭（Ctrl+Z/EOF/错误）
		}
		c := b[0]

		// 多字节 UTF-8 序列攒批（含 Windows 扩展键消歧）
		if c >= 0x80 {
			e.handleHighByte(c)
			atLineStart = false
			continue
		}
		e.utf8 = e.utf8[:0] // 孤立续字节作废

		switch {
		case c == 0x0D || c == 0x0A: // Enter
			if c == 0x0A && atLineStart && len(e.buf) == 0 {
				continue // CRLF 残余的孤立 LF
			}
			e.writeOut("\n")
			e.u.lineSubmitted()
			line := string(e.buf)
			e.buf = e.buf[:0]
			e.syncTyping()
			return line, true
		case c == 0x08 || c == 0x7F: // Backspace
			atLineStart = false
			if len(e.buf) > 0 {
				i := len(e.buf) - 1
				for i > 0 && (e.buf[i]&0xC0) == 0x80 { // 回退一个 UTF-8 字符
					i--
				}
				e.buf = e.buf[:i]
				e.syncTyping()
				e.redraw()
			}
		case c == 0x1B: // ESC：双击打断
			atLineStart = false
			now := time.Now()
			if now.Sub(e.lastESC) < escDoubleWindow {
				e.lastESC = time.Time{}
				e.interrupt()
			} else {
				e.lastESC = now
			}
		case c == 0x16: // Ctrl+V：剪贴板（图像优先，其次文本）
			atLineStart = false
			e.pasteClipboard()
		case c == 0x09: // Ctrl+I / Tab：文件选择
			atLineStart = false
			e.pickAndAttach()
		case c == 0x04 || c == 0x1A: // Ctrl+D / Ctrl+Z：EOF
			return "", false
		case c < 0x20: // 其他控制字节忽略
			atLineStart = false
		default: // 可打印 ASCII
			atLineStart = false
			e.buf = append(e.buf, c)
			e.echo([]byte{c})
			e.syncTyping()
		}
	}
}

// handleHighByte 处理 >= 0x80 的字节：UTF-8 序列攒批。
// 0xE0 单独出现时与 Windows 扩展键前缀消歧（方向键等，忽略之）。
func (e *editor) handleHighByte(c byte) {
	if len(e.utf8) == 0 && c == 0xE0 {
		// 读下一字节判定：UTF-8 续字节则继续攒批，否则是扩展键（忽略两字节）
		var b [1]byte
		if n, err := os.Stdin.Read(b[:]); err == nil && n == 1 {
			if b[0] >= 0x80 && b[0] < 0xC0 {
				e.utf8 = append(e.utf8, c, b[0])
			}
		}
		return
	}
	e.utf8 = append(e.utf8, c)
	if utf8Complete(e.utf8) || len(e.utf8) >= 4 {
		// 完整序列（或超长透传：兼容非 UTF-8 终端输入）
		e.buf = append(e.buf, e.utf8...)
		e.echo(e.utf8)
		e.utf8 = e.utf8[:0]
	}
}

// utf8Complete 判断 pending 是否已构成完整的 UTF-8 序列。
func utf8Complete(p []byte) bool {
	if len(p) == 0 {
		return false
	}
	var need int
	switch {
	case p[0] >= 0xF0:
		need = 4
	case p[0] >= 0xE0:
		need = 3
	case p[0] >= 0xC0:
		need = 2
	default:
		return true // 孤立续字节：按原样透传
	}
	return len(p) >= need
}

// echo 回显追加的字节（不重绘整行，避免闪烁）。
func (e *editor) echo(b []byte) {
	if len(b) == 0 {
		return
	}
	e.u.mu.Lock()
	fmt.Fprint(e.u.out, string(b))
	e.u.mu.Unlock()
}

// writeOut 输出一段文本（行编辑器自身的终端写入）。
func (e *editor) writeOut(s string) {
	e.u.mu.Lock()
	fmt.Fprint(e.u.out, s)
	e.u.mu.Unlock()
}

// redraw 整行重绘（先擦后写）：提示符 + 当前缓冲。
func (e *editor) redraw() {
	e.u.mu.Lock()
	fmt.Fprint(e.u.out, "\r"+cui.EraseLine+e.u.currentPromptLocked()+string(e.buf))
	e.u.mu.Unlock()
}

// syncTyping 把编辑缓冲的非空状态同步给 UI（保护用户正在输入的行
// 不被协议输出擦除）。
func (e *editor) syncTyping() {
	e.u.setTyping(len(e.buf) > 0 || len(e.utf8) > 0)
}

// interrupt 双击 ESC：打断进行中的模型输出；空闲时清空当前输入行。
func (e *editor) interrupt() {
	if e.u.busy() {
		_ = e.link.Send(protocol.Message{Type: protocol.TypeCancel})
		e.u.note(cui.Yellow + "\n[esc esc: interrupting...]" + cui.Reset)
		return
	}
	if len(e.buf) > 0 {
		e.buf = e.buf[:0]
		e.utf8 = e.utf8[:0]
		e.syncTyping()
		e.redraw()
	}
}

// pasteClipboard 读取剪贴板：优先图像，其次文本。
func (e *editor) pasteClipboard() {
	if png, dims, ok := clipboardImage(); ok {
		e.addImage(png, "image/png", "clipboard "+dims)
		return
	}
	if text, ok := clipboardText(); ok && strings.TrimSpace(text) != "" {
		e.injectText(text)
		return
	}
	e.noteLine("(clipboard has no image or text)")
}

// cmdAttach /img 命令：无参数读剪贴板，带参数按路径附加文件。
func (e *editor) cmdAttach(arg string) {
	if arg == "" {
		e.pasteClipboard()
		return
	}
	e.attachPath(arg)
}

// pickAndAttach Ctrl+I：打开系统文件选择框并附加所选文件。
func (e *editor) pickAndAttach() {
	path, err := pickFile()
	if err != nil {
		e.noteLine("(file picker: " + err.Error() + ")")
		return
	}
	if path == "" {
		return // 用户取消
	}
	e.attachPath(path)
}

// attachPath 按类型附加本地文件：图像入附件，文本文件并入消息。
func (e *editor) attachPath(path string) {
	st, err := os.Stat(path)
	if err != nil {
		e.noteLine("(cannot read " + path + ")")
		return
	}
	if st.IsDir() {
		e.noteLine("(directory not supported: " + path + ")")
		return
	}
	mime, isImage := imageMIME(path)
	if isImage {
		if st.Size() > maxImageBytes {
			e.noteLine(fmt.Sprintf("(image too large: %s, %.1fMB > 4MB)",
				filepath.Base(path), float64(st.Size())/(1<<20)))
			return
		}
		data, err := os.ReadFile(path)
		if err != nil {
			e.noteLine("(read failed: " + err.Error() + ")")
			return
		}
		e.addImage(data, mime, filepath.Base(path))
		return
	}
	if st.Size() > maxTextBytes {
		e.noteLine(fmt.Sprintf("(text file too large: %s, %dKB > 256KB)",
			filepath.Base(path), st.Size()>>10))
		return
	}
	data, err := os.ReadFile(path)
	if err != nil {
		e.noteLine("(read failed: " + err.Error() + ")")
		return
	}
	e.att.texts = append(e.att.texts, textAttachmentBlock(path, string(data)))
	e.noteLine(fmt.Sprintf("+ %s (text, %dKB)", filepath.Base(path), (st.Size()+1023)>>10))
	e.redraw()
}

// addImage 追加图像附件并提示。
func (e *editor) addImage(data []byte, mime, label string) {
	e.att.images = append(e.att.images, protocol.ImageData{
		MIME: mime,
		Data: base64.StdEncoding.EncodeToString(data),
	})
	e.noteLine(fmt.Sprintf("+ image %s (%.0fKB)", label, float64(len(data))/1024))
	e.redraw()
}

// injectText 把剪贴板文本注入当前行：首个换行即提交，余下行排队。
func (e *editor) injectText(text string) {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	text = strings.ReplaceAll(text, "\r", "\n")
	lines := strings.Split(text, "\n")
	// 去掉末尾空行：粘贴文本的结尾换行不应产生空提交
	for len(lines) > 1 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	first := lines[0]
	if first != "" {
		e.buf = append(e.buf, first...)
		e.echo([]byte(first))
		e.syncTyping()
	}
	e.queue = append(e.queue, lines[1:]...)
}

// noteLine 输出一行提示（附件反馈等）：先终结当前输入行，
// 打印提示后在新行重绘提示符与缓冲。
func (e *editor) noteLine(s string) {
	e.u.mu.Lock()
	fmt.Fprintln(e.u.out)
	fmt.Fprintln(e.u.out, cui.Dim+"  "+s+cui.Reset)
	e.u.mu.Unlock()
	e.redraw()
}

// ---- 行模式回落（stdin 非控制台 / 非 Windows） ----

// lineInputLoop 按行读取（终端本地回显），逻辑与旧版一致。
func lineInputLoop(link *ipc.Link, u *ui) {
	reader := bufio.NewReader(os.Stdin)
	var att attState
	stdinEOFDone := false
	for {
		line, err := reader.ReadString('\n')
		if err != nil && line == "" {
			if !stdinEOFDone {
				stdinEOFDone = true
				cui.Debugf("input: stdin read err=%v (EOF/Ctrl+C), retry loop", err)
			}
			// Ctrl+C（signal 已被接管）可能导致读取错误：短暂等待后重试
			time.Sleep(50 * time.Millisecond)
			continue
		}
		input := strings.TrimSpace(line)
		cui.Debugf("input: read line %q (err=%v)", input, err)

		// 审批等待中：输入行作为审批响应（默认拒绝）
		if id := u.pendingApproval(); id != "" {
			u.sendApproval(link, id, input)
			continue
		}

		if input == "" {
			u.repromptIfIdle()
			continue
		}
		if exitCommands[input] {
			cui.Debugf("input: shutdown command")
			_ = link.Send(protocol.Message{Type: protocol.TypeShutdown})
			return
		}
		if input == "/img" || strings.HasPrefix(input, "/img ") {
			lineModeAttach(u, &att, strings.TrimSpace(strings.TrimPrefix(input, "/img")))
			continue
		}
		if msgType, ok := slashCommands[input]; ok {
			cui.Debugf("input: command %s -> %s", input, msgType)
			_ = link.Send(protocol.Message{Type: msgType})
			continue
		}
		if input == "/resume" || strings.HasPrefix(input, "/resume ") {
			id := strings.TrimSpace(strings.TrimPrefix(input, "/resume"))
			cui.Debugf("input: resume id=%q", id)
			_ = link.Send(protocol.Message{Type: protocol.TypeResume, Content: id})
			continue
		}

		content := input
		if len(att.texts) > 0 {
			var sb strings.Builder
			sb.WriteString(input)
			for _, t := range att.texts {
				sb.WriteString("\n\n")
				sb.WriteString(t)
			}
			content = sb.String()
		}
		msg := protocol.Message{Type: protocol.TypeUserInput, Content: content}
		if len(att.images) > 0 {
			msg.Images = att.images
		}
		att = attState{}
		cui.Debugf("input: >> user_input %q (images=%d)", input, len(msg.Images))
		if err := link.Send(msg); err != nil {
			fmt.Fprintf(os.Stderr, "ag-cui: send failed: %v\n", err)
			return
		}
	}
}

// lineModeAttach 行模式下的 /img：仅支持带路径参数（剪贴板依赖 raw 模式）。
func lineModeAttach(u *ui, att *attState, arg string) {
	note := func(s string) {
		u.mu.Lock()
		fmt.Fprintln(u.out, cui.Dim+"  "+s+cui.Reset)
		u.mu.Unlock()
	}
	if arg == "" {
		note("(clipboard image needs an interactive terminal; use /img <path>)")
		return
	}
	st, err := os.Stat(arg)
	if err != nil || st.IsDir() {
		note("(cannot read " + arg + ")")
		return
	}
	mime, isImage := imageMIME(arg)
	if !isImage {
		note("(not an image: " + arg + ")")
		return
	}
	if st.Size() > maxImageBytes {
		note(fmt.Sprintf("(image too large: %s)", filepath.Base(arg)))
		return
	}
	data, err := os.ReadFile(arg)
	if err != nil {
		note("(read failed: " + err.Error() + ")")
		return
	}
	att.images = append(att.images, protocol.ImageData{
		MIME: mime,
		Data: base64.StdEncoding.EncodeToString(data),
	})
	note(fmt.Sprintf("+ image %s (%.0fKB) — will be sent with your next message",
		filepath.Base(arg), float64(len(data))/1024))
}

// ---- 附件工具 ----

// imageMIME 按扩展名识别图像类型。
func imageMIME(path string) (mime string, isImage bool) {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".png":
		return "image/png", true
	case ".jpg", ".jpeg":
		return "image/jpeg", true
	case ".gif":
		return "image/gif", true
	case ".webp":
		return "image/webp", true
	case ".bmp":
		return "image/bmp", true
	}
	return "", false
}

// textAttachmentBlock 构造文本附件块。
func textAttachmentBlock(path, content string) string {
	return "[attached file: " + filepath.Base(path) + "]\n" + content
}

// sendApproval 提交审批决定（y/yes=allow，a/always=always，其余 deny）。
func (u *ui) sendApproval(link *ipc.Link, id, input string) {
	decision := "deny"
	switch strings.ToLower(input) {
	case "y", "yes":
		decision = "allow"
	case "a", "always":
		decision = "always"
	}
	u.clearApproval()
	u.mu.Lock()
	fmt.Fprintln(u.out) // 结束审批提示行（用户回显已在终端）
	u.mu.Unlock()
	if err := link.Send(protocol.Message{Type: protocol.TypeApprovalResponse, ID: id, Content: decision}); err != nil {
		fmt.Fprintf(os.Stderr, "ag-cui: send failed: %v\n", err)
	}
}

// repromptIfIdle 空闲时重印输入提示符。
func (u *ui) repromptIfIdle() {
	u.mu.Lock()
	defer u.mu.Unlock()
	if !u.running {
		u.prompt()
	}
}
