// ui.go：ag-remote 的远端 UI 状态机（结构与 ag-cui 的 ui.go 对齐）。
// 差异：输出经由 crlfWriter 写往 SSH 通道；终端尺寸取自 pty-req /
// window-change 维护的 Channel 状态；core 退出时不结束进程，
// 只标记会话失效，由输入循环收尾并关闭通道。
package main

import (
	"fmt"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"aigentum/internal/cui"
	"aigentum/internal/protocol"
)

// 刷新与速率窗口参数（与 ag-cui 一致）。
const (
	tickInterval = 300 * time.Millisecond // 计时刷新
	speedWindow  = 3 * time.Second        // 速率滑动窗口
)

// remoteUI 远端终端渲染状态机。
type remoteUI struct {
	mu        sync.Mutex
	running   bool   // 一轮对话进行中（抑制提示符）
	approveID string // 非空表示正在等待用户审批该 ID 的工具调用
	ready     bool   // 已收到 session_ready
	readyCh   chan struct{}

	prompted bool        // 提示符悬挂在光标前（行内无用户输入）
	typing   atomic.Bool // 输入管线中有未提交的用户按键
	model    string
	bye      bool        // 用户主动退出：core 退出时不打错误横幅
	deadFlag atomic.Bool // core 已退出（输入循环据此收尾）
	stopTick chan struct{}

	out   io.Writer
	zone  *cui.ThinkZone        // 思考窗口（默认打开、两行滚动）
	md    *cui.MarkdownRenderer // 正文 Markdown 渲染（活动区实时重绘）
	meter *cui.Meter            // 正文输出速率

	streaming    bool
	ctxUsed      int
	ctxLimit     int
	statsPending string // 本次调用结束待输出的统计行

	// 任务状态接口（见 protocol.TaskState），与 ag-cui 对齐：
	// state 由 core 上报；heartbeatSec=0 表示未启用心跳；
	// lastMsgAt + warned 构成中断看门狗。
	state        protocol.State
	heartbeatSec int
	lastMsgAt    time.Time
	warned       bool
	coreLog      string
}

// newRemoteUI 组装远端 UI 状态机。out 的 "\n" 由调用方决定是否
// 适配为 "\r\n"（SSH 通道需经 crlfWriter，测试可直接用 Builder）；
// width/height 通常来自 SSH 通道的 pty 状态（window-change 实时更新）。
func newRemoteUI(out io.Writer, width, height func() int) *remoteUI {
	u := &remoteUI{
		out:      out,
		readyCh:  make(chan struct{}),
		meter:    cui.NewMeter(speedWindow),
		stopTick: make(chan struct{}),
	}
	u.zone = cui.NewThinkZone(out, width, cui.NewMeter(speedWindow), func() string { return u.ctxText() })
	u.md = cui.NewMarkdownRenderer(out, width, height, u.liveStatus)
	return u
}

// liveStatus 正文流式期间显示在活动区末尾的瞬态状态（速度/上下文）。
func (u *remoteUI) liveStatus() string {
	if !u.streaming {
		return ""
	}
	return cui.SpeedText(u.meter.Rate()) + " · ctx " + u.ctxText()
}

func (u *remoteUI) busy() bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.running
}

// dead 返回 core 是否已退出。
func (u *remoteUI) dead() bool { return u.deadFlag.Load() }

// pendingApproval 返回等待审批的请求 ID（空串表示无）。
func (u *remoteUI) pendingApproval() string {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.approveID
}

// clearApproval 清除审批等待状态。
func (u *remoteUI) clearApproval() {
	u.mu.Lock()
	u.approveID = ""
	u.mu.Unlock()
}

// note 输出一行提示（取消提示等），终结流式可视化状态。
func (u *remoteUI) note(s string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.erasePrompt()
	u.endStream()
	fmt.Fprintln(u.out, s)
	if !u.running {
		u.prompt()
	}
}

func (u *remoteUI) prompt() {
	u.prompted = true
	fmt.Fprint(u.out, cui.Cyan+"you> "+cui.Reset)
}

// erasePrompt 擦除悬挂的提示符行（仅当行内没有用户输入时）。
func (u *remoteUI) erasePrompt() {
	if u.prompted && !u.typing.Load() {
		u.prompted = false
		fmt.Fprint(u.out, "\r"+cui.EraseLine)
	}
}

// setTyping 由输入管线同步编辑缓冲状态。
func (u *remoteUI) setTyping(on bool) {
	u.typing.Store(on)
}

// lineSubmitted 用户提交一行输入后调用。
func (u *remoteUI) lineSubmitted() {
	u.mu.Lock()
	u.prompted = false
	u.mu.Unlock()
	u.typing.Store(false)
}

// currentPromptLocked 返回当前输入行的提示符（审批等待时为审批提示）。
// 调用方需已持有 u.mu。
func (u *remoteUI) currentPromptLocked() string {
	if u.approveID != "" {
		return cui.Yellow + "  allow? [y]es / [a]lways / [n]o: " + cui.Reset
	}
	return cui.Cyan + "you> " + cui.Reset
}

// modelPrefix 模型回复起始处的名字前缀行。
func (u *remoteUI) modelPrefix() {
	if u.model == "" {
		return
	}
	fmt.Fprintf(u.out, "%s%s>%s\n", cui.Magenta, u.model, cui.Reset)
}

// tickLoop 周期性刷新：思考窗口（耗时/速率跳动），或正文活动区。
func (u *remoteUI) tickLoop() {
	ticker := time.NewTicker(tickInterval)
	defer ticker.Stop()
	for {
		select {
		case <-u.stopTick:
			return
		case <-ticker.C:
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
}

// livenessFactor 心跳容忍倍数：连续 3 个周期无消息才判定中断。
// 取 3 而非 2——单次 GC 停顿、网络休眠唤醒都可能吃掉一两个周期。
const livenessFactor = 3

// checkLiveness 心跳看门狗。调用方需持有 u.mu。
//
// 任务处于 running 却长期收不到 core 的任何消息，说明 core 已崩溃或挂死。
// 此时不会有终局消息到来，只能靠超时判定为"意外中断"，
// 并与用户主动取消（cancelled）区分开。
func (u *remoteUI) checkLiveness() {
	if u.heartbeatSec <= 0 || u.warned || u.state != protocol.StateRunning {
		return
	}
	silent := time.Since(u.lastMsgAt)
	if silent < time.Duration(u.heartbeatSec*livenessFactor)*time.Second {
		return
	}
	u.warned = true
	u.endStream()
	cui.ChimeBell(u.out, cui.ChimeDone)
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

// renderLoop 协议消息分发主循环；消息通道关闭（core 退出）时
// 标记会话失效并输出诊断（用户主动退出除外）。
func (u *remoteUI) renderLoop(msgs <-chan protocol.Message, coreLog string) {
	u.mu.Lock()
	u.coreLog = coreLog
	u.mu.Unlock()

	for m := range msgs {
		u.handleMsg(m)
	}
	u.deadFlag.Store(true)
	u.mu.Lock()
	wasReady := u.ready
	bye := u.bye
	u.mu.Unlock()
	if bye {
		return
	}
	msg := "\nag-core exited unexpectedly"
	if !wasReady {
		msg = "\nag-core exited before becoming ready"
	}
	if coreLog != "" {
		msg += " (core log: " + coreLog + ")"
	}
	u.mu.Lock()
	u.endStream()
	fmt.Fprintln(u.out, msg)
	u.mu.Unlock()
}

// handleMsg 处理单条协议消息。
func (u *remoteUI) handleMsg(m protocol.Message) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.erasePrompt()
	// 任何一条 core 消息都刷新存活时间戳：心跳只是"至少有一条"的保底，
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
		fmt.Fprintln(u.out, cui.Dim+"commands: /new /img <path> /resume [id] /sessions /skills /todo /init /undo /redo /bye · Esc Esc interrupt · Ctrl+C cancel"+cui.Reset)
		u.prompt()
	case protocol.TypeStatus:
		if m.Content == "thinking" {
			u.running = true
			if u.streaming {
				u.md.Flush()
				u.streaming = false
			}
			u.zone.Open()
		} else {
			u.endStream()
			fmt.Fprintln(u.out, cui.Dim+"  ... "+m.Content+cui.Reset)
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
				u.modelPrefix()
			} else if !wasZone || !summarized {
				fmt.Fprintln(u.out)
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
		cui.ChimeBell(u.out, cui.ChimeApproval) // 响铃随 SSH 通道传给客户端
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
		cui.ChimeBell(u.out, cui.ChimeDone) // 响铃随 SSH 通道传给客户端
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
func (u *remoteUI) handleTaskState(m protocol.Message) {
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

// handleUsage 处理用量消息（与 ag-cui 一致）。
func (u *remoteUI) handleUsage(m protocol.Message) {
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
		u.zone.Draw(true)
	}
}

// endStream 结束一切流式可视化状态。
func (u *remoteUI) endStream() {
	u.zone.Collapse()
	u.md.Flush()
	u.streaming = false
}

// ctxText 格式化当前上下文占用。
func (u *remoteUI) ctxText() string {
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
