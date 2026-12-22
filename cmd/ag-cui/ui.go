// ui.go：ag-cui 的 UI 状态机。
// 职责是把协议消息映射为各渲染组件（思考窗口/Markdown 活动区
// 渲染器）的调用；所有终端写入经由 ui.mu 串行化，
// 组件本身无锁。事件分发规则见 renderLoop。
package main

import (
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"aigentum/internal/cui"
	"aigentum/internal/protocol"
)

// 刷新与速率窗口参数。
const (
	tickInterval = 300 * time.Millisecond // 计时刷新
	speedWindow  = 3 * time.Second        // 速率滑动窗口
)

// ui 终端渲染状态机。
type ui struct {
	mu        sync.Mutex
	running   bool   // 一轮对话进行中（抑制提示符）
	approveID string // 非空表示正在等待用户审批该 ID 的工具调用
	ready     bool   // 已收到 session_ready
	readyCh   chan struct{}
	closing   atomic.Bool // 前端主动退出，core 关闭消息流是预期行为

	prompted bool        // 提示符悬挂在光标前（行内无用户输入）
	typing   atomic.Bool // 输入管线中有未提交的用户按键（提示符不可擦除）
	model    string

	out   io.Writer
	zone  *cui.ThinkZone        // 思考窗口（默认打开、两行滚动）
	md    *cui.MarkdownRenderer // 正文 Markdown 渲染（活动区实时重绘）
	meter *cui.Meter            // 正文输出速率

	streaming    bool // 正文流式进行中
	ctxUsed      int
	ctxLimit     int
	statsPending string // 本次调用结束待输出的统计行

	// 任务状态接口（见 protocol.TaskState）：
	// state 是 core 上报的机器可读状态，替代过去靠 status 文本猜状态的做法；
	// heartbeatSec 由 session_ready 声明，0 表示 core 未启用心跳；
	// lastMsgAt + warned 构成中断看门狗。
	state        protocol.State
	heartbeatSec int
	lastMsgAt    time.Time
	warned       bool
	coreLog      string // core 的 stderr 日志路径，中断告警时一并给出
}

// newUI 组装 UI 状态机。width/height 为终端尺寸查询函数（可为 nil）。
func newUI(out io.Writer, width, height func() int) *ui {
	u := &ui{
		out:     out,
		readyCh: make(chan struct{}),
		meter:   cui.NewMeter(speedWindow),
	}
	u.zone = cui.NewThinkZone(out, width, cui.NewMeter(speedWindow), func() string { return u.ctxText() })
	u.md = cui.NewMarkdownRenderer(out, width, height, u.liveStatus)
	return u
}

// liveStatus 正文流式期间显示在活动区末尾的瞬态状态（速度/上下文）。
func (u *ui) liveStatus() string {
	if !u.streaming {
		return ""
	}
	return cui.SpeedText(u.meter.Rate()) + " · ctx " + u.ctxText()
}

func (u *ui) busy() bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.running
}

// pendingApproval 返回等待审批的请求 ID（空串表示无）。
func (u *ui) pendingApproval() string {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.approveID
}

// clearApproval 清除审批等待状态。
func (u *ui) clearApproval() {
	u.mu.Lock()
	u.approveID = ""
	u.mu.Unlock()
}

// note 输出一行提示（Ctrl+C / ESC 取消提示等），终结流式可视化状态。
func (u *ui) note(s string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.erasePrompt()
	u.endStream()
	fmt.Fprintln(u.out, s)
	if !u.running {
		u.prompt()
	}
}

func (u *ui) prompt() {
	u.prompted = true
	fmt.Fprint(u.out, cui.Cyan+"you> "+cui.Reset)
}

// erasePrompt 擦除悬挂的提示符行（仅当行内没有用户输入时）。
// 供协议消息输出前调用，避免状态行拼接在 "you> " 之后。
func (u *ui) erasePrompt() {
	if u.prompted && !u.typing.Load() {
		u.prompted = false
		fmt.Fprint(u.out, "\r"+cui.EraseLine)
	}
}

// setTyping 由输入管线同步编辑缓冲状态：行内有未提交按键时，
// 悬挂的提示符不可被协议输出擦除（保护用户正在输入的行）。
func (u *ui) setTyping(on bool) {
	u.typing.Store(on)
}

// lineSubmitted 用户提交一行输入后调用：提示符行已由用户回显终结。
func (u *ui) lineSubmitted() {
	u.mu.Lock()
	u.prompted = false
	u.mu.Unlock()
	u.typing.Store(false)
}

// currentPromptLocked 返回当前输入行的提示符（审批等待时为审批提示）。
// 调用方需已持有 u.mu（redraw 在持锁重绘时调用）。
func (u *ui) currentPromptLocked() string {
	if u.approveID != "" {
		return cui.Yellow + "  allow? [y]es / [a]lways / [n]o: " + cui.Reset
	}
	return cui.Cyan + "you> " + cui.Reset
}

// modelPrefix 模型回复起始处的名字前缀行（对应用户侧的 "you> "）。
func (u *ui) modelPrefix() {
	if u.model == "" {
		return
	}
	fmt.Fprintf(u.out, "%s%s>%s\n", cui.Magenta, u.model, cui.Reset)
}

// tickLoop 周期性刷新：思考窗口（耗时/速率跳动），
// 或正文活动区（流式间歇时更新实时速度/上下文），
// 并检查 core 存活（心跳看门狗）。
func (u *ui) tickLoop() {
	ticker := time.NewTicker(tickInterval)
	defer ticker.Stop()
	for range ticker.C {
		u.mu.Lock()
		switch {
		case u.zone.Opened():
			u.zone.Draw(true)
		case u.streaming:
			u.md.RefreshLive()
		}
		u.checkLiveness()
		u.mu.Unlock()
	}
}

// livenessFactor 心跳容忍倍数：连续 3 个周期没有任何消息才判定中断。
// 取 3 而非 2——单次 GC 停顿、系统休眠唤醒都可能吃掉一两个周期。
const livenessFactor = 3

// checkLiveness 心跳看门狗。调用方需持有 u.mu。
//
// 任务处于 running 却长期收不到 core 的任何消息（心跳或其他），
// 说明 core 已崩溃或挂死。此时不会有终局消息到来，只能靠超时判定，
// 并按"意外中断"告知用户——这与用户主动取消（cancelled）是两回事。
func (u *ui) checkLiveness() {
	if u.heartbeatSec <= 0 || u.warned || u.state != protocol.StateRunning {
		return
	}
	silent := time.Since(u.lastMsgAt)
	if silent < time.Duration(u.heartbeatSec*livenessFactor)*time.Second {
		return
	}
	u.warned = true
	u.endStream()
	cui.Chime(cui.ChimeDone)
	fmt.Fprintf(u.out, "%s  [interrupted] no message from ag-core for %s (heartbeat %ds)."+
		" The core process may have crashed or hung.%s\n",
		cui.Red, silent.Round(time.Second), u.heartbeatSec, cui.Reset)
	if u.coreLog != "" {
		fmt.Fprintf(u.out, "%s  core log: %s%s\n", cui.Dim, u.coreLog, cui.Reset)
	}
	if !u.running {
		u.prompt()
	}
}

// renderLoop 协议消息分发主循环。
func (u *ui) renderLoop(msgs <-chan protocol.Message, coreLog string) {
	// 中断告警要带日志路径，先存下来（与 tickLoop 共享，需持锁）。
	u.mu.Lock()
	u.coreLog = coreLog
	u.mu.Unlock()

	for m := range msgs {
		cui.Debugf("ui: << %s len=%d %s", m.Type, len(m.Content), logPreview(m.Content))
		u.handleMsg(m)
	}

	if u.closing.Load() {
		return
	}
	// 消息通道关闭：core 进程退出或管道断裂。
	// 明确告知用户并退出，避免静默挂死在输入循环。
	u.mu.Lock()
	wasReady := u.ready
	u.mu.Unlock()
	msg := "\nag-cui: ag-core exited unexpectedly"
	if !wasReady {
		msg = "\nag-cui: ag-core exited before becoming ready"
	}
	if coreLog != "" {
		msg += " (core log: " + coreLog + ")"
	}
	fmt.Fprintln(os.Stderr, msg)
	restoreTerminal() // 恢复终端输入模式，避免遗留 raw 模式（无回显）
	os.Exit(1)
}

// handleMsg 处理单条协议消息（renderLoop 与测试共用入口）。
func (u *ui) handleMsg(m protocol.Message) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.erasePrompt()
	// 任何一条 core 消息都刷新存活时间戳——心跳只是"至少有一条"的保底，
	// 流式输出本身同样证明 core 活着。
	u.lastMsgAt = time.Now()
	switch m.Type {
	case protocol.TypeSessionReady:
		if !u.ready {
			u.ready = true
			close(u.readyCh)
		}
		if m.Model != "" {
			u.model = m.Model
		}
		if m.HeartbeatSec > 0 {
			u.heartbeatSec = m.HeartbeatSec
		}
		u.state = protocol.TaskStateOf(m).State
		fmt.Fprint(u.out, "\r"+cui.EraseLine) // 擦除 "starting ag-core..." 占位行
		ctxInfo := ""
		if m.ContextLimit > 0 {
			ctxInfo = "  ctx=" + cui.FmtTok(m.ContextLimit)
		}
		fmt.Fprintf(u.out, "%sAIgentum%s  link=%s  model=%s%s  config=%s  session=%s\n",
			cui.Bold, cui.Reset, short(m.LinkID), m.Model, ctxInfo, m.Content, m.ID)
		fmt.Fprintln(u.out, cui.Dim+"commands: /new /img /resume [id] /sessions /skills /todo /init /undo /redo /bye · Ctrl+V image · Ctrl+I file · Esc Esc interrupt · Ctrl+C cancel/quit"+cui.Reset)
		u.prompt()
	case protocol.TypeStatus:
		if m.Content == "thinking" {
			// 回合开始：默认打开思考窗口（占位 + 实时状态）。
			// running 置位让 busy() 从回合起点（而非首个增量）就为真，
			// 双击 ESC/Ctrl+C 在模型慢启动阶段也能打断。
			u.running = true
			if u.streaming {
				u.md.Flush()
				u.streaming = false
			}
			u.zone.Open()
		} else {
			u.endStream()
			fmt.Fprintln(u.out, cui.Dim+"  ... "+m.Content+cui.Reset)
			// 空闲时的状态行（/new、/undo、/resume 的结果反馈）之后
			// 必须重印提示符，否则界面"卡"在状态行无法继续输入。
			if !u.running {
				u.prompt()
			}
		}
	case protocol.TypeThinkingDelta:
		u.running = true
		u.zone.Open()
		u.zone.Feed(m.Content)
	case protocol.TypeAssistantDelta:
		u.running = true
		wasZone := u.zone.Opened()
		summarized := u.zone.Collapse()
		if !u.streaming {
			if u.model != "" {
				u.modelPrefix() // 模型名前缀行（类似 you> 的位置）
			} else if !wasZone || !summarized {
				fmt.Fprintln(u.out) // 与提示符/摘要行分隔
			}
			u.streaming = true
			u.meter.Reset()
		}
		u.meter.Add(len(m.Content))
		u.md.Write(m.Content)
	case protocol.TypeAssistantMsg:
		if !u.md.WroteAny() && !u.streaming && !u.zone.Opened() && u.statsPending == "" && m.Content == "" {
			break
		}
		u.zone.Collapse()
		if !u.md.WroteAny() && m.Content != "" {
			// 无流式增量的兜底：直接渲染完整消息
			if !u.streaming {
				u.modelPrefix()
			}
			u.md.Write(m.Content)
		}
		u.md.Flush()
		u.streaming = false
		if u.statsPending != "" {
			fmt.Fprintln(u.out, cui.Dim+u.statsPending+cui.Reset)
			u.statsPending = ""
		}
	case protocol.TypeToolCall:
		u.endStream()
		fmt.Fprintf(u.out, "%s  >> %s %s%s\n", cui.Dim, m.Name, briefArgs(m.Arguments), cui.Reset)
	case protocol.TypeToolResult:
		if m.IsError {
			u.endStream()
			first := m.Content
			if i := strings.IndexByte(first, '\n'); i > 0 {
				first = first[:i]
			}
			fmt.Fprintf(u.out, "%s  !! %s%s\n", cui.Red, first, cui.Reset)
		}
	case protocol.TypeApprovalRequest:
		u.endStream()
		u.approveID = m.ID
		cui.Chime(cui.ChimeApproval) // 提示音：等待用户审批
		fmt.Fprintf(u.out, "%s  ?? approve %s %s%s\n", cui.Yellow, m.Name, briefArgs(m.Arguments), cui.Reset)
		fmt.Fprint(u.out, cui.Yellow+"  allow? [y]es / [a]lways / [n]o: "+cui.Reset)
	case protocol.TypeTodoUpdate:
		u.endStream()
		fmt.Fprintf(u.out, "%s  todo: %s%s\n", cui.Dim, m.Content, cui.Reset)
	case protocol.TypeUsage:
		u.handleUsage(m)
	case protocol.TypeInfo:
		u.endStream()
		fmt.Fprintln(u.out, cui.Dim+m.Content+cui.Reset)
		if !u.running {
			u.prompt()
		}
	case protocol.TypeError:
		u.endStream()
		fmt.Fprintf(u.out, "%s  [error] %s%s\n", cui.Red, m.Content, cui.Reset)
		if !u.running {
			u.prompt()
		}
	case protocol.TypeSessionEnd:
		u.endStream()
		u.running = false
		u.approveID = ""
		u.statsPending = ""
		u.warned = false
		cui.Chime(cui.ChimeDone) // 提示音：回合完成
		fmt.Fprintln(u.out)
		u.prompt()
	case protocol.TypeTaskState, protocol.TypeHeartbeat:
		u.handleTaskState(m)
	}
}

// handleTaskState 处理机器可读的状态消息。调用方需持有 u.mu。
//
// 刻意不打印内容：人类可读的提示仍由 status 消息负责，
// 这里只驱动状态机与中断检测，避免同一件事在终端上出现两次。
func (u *ui) handleTaskState(m protocol.Message) {
	st := protocol.TaskStateOf(m)
	u.state = st.State
	switch st.State {
	case protocol.StateRunning, protocol.StateAwaitUser:
		// 进行中（含阻塞等待审批：仍需用户应答，不能当作空闲）。
		u.running = true
		u.warned = false
	case protocol.StateDone, protocol.StateCancelled,
		protocol.StateFailed, protocol.StateInterrupted:
		u.warned = false
	}
}

// handleUsage 处理用量消息：请求开始时更新上下文占用（刷新思考窗口），
// 调用结束时缓存最终统计行（随 assistant 消息输出）。
func (u *ui) handleUsage(m protocol.Message) {
	if m.ContextLimit > 0 {
		u.ctxLimit = m.ContextLimit
	}
	if m.IsFinal {
		used := m.TotalTokens
		if used <= 0 {
			used = m.PromptTokens + m.CompletionTokens
		}
		if used > 0 {
			u.ctxUsed = used
		}
		line := fmt.Sprintf("  · %s · ctx %s", cui.SpeedText(m.Speed), u.ctxText())
		if u.ctxLimit > 0 && used > 0 {
			line += fmt.Sprintf(" (%.0f%%)", float64(used)/float64(u.ctxLimit)*100)
		}
		u.statsPending = line
		return
	}
	if m.PromptTokens > 0 {
		u.ctxUsed = m.PromptTokens
	}
	if u.zone.Opened() {
		u.zone.Draw(true) // 刷新思考窗口行尾的 ctx 状态
	}
}

// endStream 结束一切流式可视化状态（思考窗口/正文活动区）。
func (u *ui) endStream() {
	u.zone.Collapse()
	u.md.Flush()
	u.streaming = false
}

// ctxText 格式化当前上下文占用，如 "41.3k/265k"。
func (u *ui) ctxText() string {
	if u.ctxLimit > 0 {
		return cui.FmtTok(u.ctxUsed) + "/" + cui.FmtTok(u.ctxLimit)
	}
	if u.ctxUsed > 0 {
		return cui.FmtTok(u.ctxUsed)
	}
	return "?"
}

// briefArgs 压缩工具参数用于单行展示。
func briefArgs(args string) string {
	oneLine := strings.ReplaceAll(args, "\n", " ")
	if len(oneLine) > 100 {
		return oneLine[:100] + "..."
	}
	return oneLine
}

func short(s string) string {
	if len(s) > 8 {
		return s[:8]
	}
	return s
}

// logPreview 生成消息内容日志预览（换行替换、截断）。
func logPreview(s string) string {
	one := strings.ReplaceAll(s, "\n", "⏎")
	r := []rune(one)
	if len(r) > 50 {
		return fmt.Sprintf("%q", string(r[:50])) + "…"
	}
	return fmt.Sprintf("%q", s)
}
