// input.go：ag-remote 的远端输入管线。从 SSH 通道读取按键并路由：
// 审批响应 > 斜杠命令（命令表驱动）> 普通用户消息。
//
// 与 ag-cui 的本地行编辑器差异：输入来自 SSH 通道而非本机控制台——
// pty 协商后客户端按键原样到达（Enter=\r、方向键=CSI 序列、
// Ctrl+C=0x03 字节而非信号），因此：
//   - Enter 接受 \r 与 \n（吞掉 CRLF 残余的孤立 \n）；
//   - ESC 用 50ms 前瞻区分转义序列与单独 ESC（双击 ESC 打断）；
//   - Ctrl+C 双击退出会话，单击在运行中时取消当前生成；
//   - 无剪贴板/文件选择框（远端用户无法触达服务端 GUI），
//     附件统一走 /img <服务端路径>。
package main

import (
	"encoding/base64"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"aigentum/internal/cui"
	"aigentum/internal/ipc"
	"aigentum/internal/protocol"
	"aigentum/internal/sshserver"
)

// 附件尺寸上限（与 ag-cui 一致）。
const (
	maxImageBytes = 4 << 20
	maxTextBytes  = 256 << 10
)

// escDoubleWindow 双击 ESC 的判定窗口。
const escDoubleWindow = 500 * time.Millisecond

// intrDoubleWindow 双击 Ctrl+C 的判定窗口。
const intrDoubleWindow = 1500 * time.Millisecond

// readPollTimeout 行编辑器的等待粒度：超时后轮询 core 存活状态。
const readPollTimeout = 200 * time.Millisecond

// exitCommands 直接退出会话的命令。
var exitCommands = map[string]bool{
	"/exit": true,
	"/quit": true,
	"/bye":  true,
}

// slashCommands 斜杠命令表：命令 -> 发送的协议消息类型。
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

// editor 远端行编辑器：单 goroutine（输入循环）串行使用。
type editor struct {
	u    *remoteUI
	link *ipc.Link
	ch   *sshserver.Channel
	att  attState

	buf      []byte    // 当前行缓冲（UTF-8 字节）
	utf8     []byte    // 未完成的多字节序列
	queue    []string  // 粘贴文本中排队的后续行
	lastESC  time.Time // 上次单独 ESC 按键时刻（双击判定）
	lastIntr time.Time // 上次 Ctrl+C 按键时刻（双击判定）
}

// inputLoop 主循环：读行 -> 路由；返回即会话结束。
func (e *editor) inputLoop() {
	for {
		line, ok := e.readLine()
		if !ok {
			return // SSH 断开 / core 退出 / 用户退出
		}
		if e.route(line) {
			return
		}
	}
}

// route 处理一行输入；返回 true 表示退出输入循环。
func (e *editor) route(line string) bool {
	// 剥离开头的 BOM：管道/自动化客户端可能在输入流起始处携带 U+FEFF，
	// 会破坏斜杠命令匹配并作为正文发给模型。
	input := strings.TrimPrefix(strings.TrimSpace(line), "\uFEFF")

	// 审批等待中：输入行作为审批响应（默认拒绝）
	if id := e.u.pendingApproval(); id != "" {
		e.sendApproval(id, input)
		return false
	}
	if input == "" {
		e.repromptIfIdle()
		return false
	}
	if exitCommands[input] {
		e.u.mu.Lock()
		e.u.bye = true
		e.u.mu.Unlock()
		_ = e.link.Send(protocol.Message{Type: protocol.TypeShutdown})
		return true
	}
	if input == "/img" || strings.HasPrefix(input, "/img ") {
		e.cmdAttach(strings.TrimSpace(strings.TrimPrefix(input, "/img")))
		return false
	}
	if msgType, ok := slashCommands[input]; ok {
		_ = e.link.Send(protocol.Message{Type: msgType})
		return false
	}
	if input == "/resume" || strings.HasPrefix(input, "/resume ") {
		id := strings.TrimSpace(strings.TrimPrefix(input, "/resume"))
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
	e.att = attState{}
	if err := e.link.Send(msg); err != nil {
		return true
	}
	return false
}

// readLine 读取并回显一行用户输入。
func (e *editor) readLine() (string, bool) {
	// 粘贴排队的行直接提交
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

	for {
		b, err := e.ch.NextByte(readPollTimeout)
		if err != nil {
			if err == sshserver.ErrTimeout {
				if e.u.dead() {
					return "", false // core 已退出
				}
				continue
			}
			return "", false // EOF / 通道关闭
		}
		c := b

		// 多字节 UTF-8 序列攒批
		if c >= 0x80 {
			e.handleHighByte(c)
			atLineStart = false
			continue
		}
		e.utf8 = e.utf8[:0]

		switch {
		case c == 0x0D || c == 0x0A: // Enter（\r；\n 兼容部分客户端）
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
		case c == 0x03: // Ctrl+C：运行中取消，空闲双击退出
			atLineStart = false
			now := time.Now()
			if now.Sub(e.lastIntr) < intrDoubleWindow {
				e.u.mu.Lock()
				e.u.bye = true
				e.u.mu.Unlock()
				return "", false
			}
			e.lastIntr = now
			if e.u.busy() {
				_ = e.link.Send(protocol.Message{Type: protocol.TypeCancel})
				e.u.note(cui.Yellow + "\n[cancelling... press Ctrl+C again to quit]" + cui.Reset)
			} else {
				e.u.note(cui.Yellow + "\n[press Ctrl+C again to quit]" + cui.Reset)
			}
		case c == 0x1B: // ESC：转义序列 / 双击打断
			atLineStart = false
			e.handleESC()
		case c == 0x04: // Ctrl+D：空行时退出
			if len(e.buf) == 0 {
				e.u.mu.Lock()
				e.u.bye = true
				e.u.mu.Unlock()
				return "", false
			}
		case c < 0x20: // 其他控制字节忽略（Tab/Ctrl+V 等远端不可用）
			atLineStart = false
		default: // 可打印 ASCII
			atLineStart = false
			e.buf = append(e.buf, c)
			e.echo([]byte{c})
			e.syncTyping()
		}
	}
}

// handleESC 处理 ESC 按键：50ms 内有后续字节则按转义序列吞掉
// （CSI 吞到最终字节、SS3 再吞一字节、其余按 Alt+组合键忽略），
// 超时视为单独 ESC——双击打断模型输出，单击清空当前输入行。
func (e *editor) handleESC() {
	b2, err := e.ch.NextByte(50 * time.Millisecond)
	if err != nil {
		// 单独 ESC
		now := time.Now()
		if now.Sub(e.lastESC) < escDoubleWindow {
			e.lastESC = time.Time{}
			e.interrupt()
		} else {
			e.lastESC = now
		}
		return
	}
	switch b2 {
	case '[': // CSI：吞到最终字节（0x40-0x7E）
		for {
			fb, err := e.ch.NextByte(100 * time.Millisecond)
			if err != nil {
				return
			}
			if fb >= 0x40 && fb <= 0x7E {
				return
			}
		}
	case 'O': // SS3：再吞一字节
		_, _ = e.ch.NextByte(100 * time.Millisecond)
	default:
		// Alt+key 等：忽略
	}
}

// handleHighByte 处理 >= 0x80 的字节：UTF-8 序列攒批。
func (e *editor) handleHighByte(c byte) {
	e.utf8 = append(e.utf8, c)
	if utf8Complete(e.utf8) || len(e.utf8) >= 4 {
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

// syncTyping 把编辑缓冲的非空状态同步给 UI。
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

// cmdAttach /img 命令：远端无剪贴板，仅支持服务端路径。
func (e *editor) cmdAttach(arg string) {
	if arg == "" {
		e.noteLine("(clipboard not available remotely; use /img <path-on-server>)")
		return
	}
	e.attachPath(arg)
}

// attachPath 按类型附加服务端文件：图像入附件，文本并入消息。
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
		e.att.images = append(e.att.images, protocol.ImageData{
			MIME: mime,
			Data: base64.StdEncoding.EncodeToString(data),
		})
		e.noteLine(fmt.Sprintf("+ image %s (%.0fKB)", filepath.Base(path), float64(len(data))/1024))
		e.redraw()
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

// noteLine 输出一行提示（附件反馈等）。
func (e *editor) noteLine(s string) {
	e.u.mu.Lock()
	fmt.Fprintln(e.u.out)
	fmt.Fprintln(e.u.out, cui.Dim+"  "+s+cui.Reset)
	e.u.mu.Unlock()
	e.redraw()
}

// repromptIfIdle 空闲时重印输入提示符。
func (e *editor) repromptIfIdle() {
	e.u.mu.Lock()
	defer e.u.mu.Unlock()
	if !e.u.running {
		e.u.prompt()
	}
}

// sendApproval 提交审批决定（y/yes=allow，a/always=always，其余 deny）。
func (e *editor) sendApproval(id, input string) {
	decision := "deny"
	switch strings.ToLower(input) {
	case "y", "yes":
		decision = "allow"
	case "a", "always":
		decision = "always"
	}
	e.u.clearApproval()
	e.u.mu.Lock()
	fmt.Fprintln(e.u.out) // 结束审批提示行
	e.u.mu.Unlock()
	if err := e.link.Send(protocol.Message{Type: protocol.TypeApprovalResponse, ID: id, Content: decision}); err != nil {
		e.u.mu.Lock()
		fmt.Fprintln(e.u.out, cui.Red+"  [send failed: "+err.Error()+"]"+cui.Reset)
		e.u.mu.Unlock()
	}
}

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
