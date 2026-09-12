// Package protocol 定义 ag-cui 与 ag-core 之间基于 JSON-Line 的双向通信协议。
// 每一行是一个独立的 JSON 对象（Message）。
package protocol

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"sync"
	"time"
)

// ---- 消息类型常量 ----

// CUI -> Core 方向
const (
	TypeUserInput        = "user_input"        // 用户输入 {content}
	TypeCancel           = "cancel"            // 用户请求取消当前正在进行的生成
	TypeNewSession       = "new_session"       // 用户请求开始新会话（清空历史）
	TypeUndo             = "undo"              // 用户请求撤销最近一轮文件修改
	TypeRedo             = "redo"              // 用户请求重做最近被撤销的文件修改
	TypeResume           = "resume"            // 用户请求恢复会话 {content: 会话 id，空串表示最近会话}
	TypeListSessions     = "list_sessions"     // 用户请求列出可恢复的会话
	TypeListSkills       = "list_skills"       // 用户请求列出已发现的技能
	TypeListTodos        = "list_todos"        // 用户请求列出当前任务清单（/todo）
	TypeInitEnv          = "init_env"          // 用户请求环境检查并把结果写入持久记忆（/init）
	TypeApprovalResponse = "approval_response" // 工具审批响应 {id, content: allow|always|deny}
	TypeQueryState       = "query_state"       // 请求当前任务状态快照（外部集成用）
	TypeShutdown         = "shutdown"          // CUI 要求 Core 退出
)

// Core -> CUI 方向
const (
	TypeSessionReady    = "session_ready"    // Core 就绪 {link_id, model, config_path, context_limit}
	TypeStatus          = "status"           // 状态提示 {content}，如 "thinking" / "fusion: 3 agents running"
	TypeAssistantDelta  = "assistant_delta"  // 流式增量文本 {content}
	TypeThinkingDelta   = "thinking_delta"   // 流式思考（reasoning）增量 {content}
	TypeAssistantMsg    = "assistant"        // 一条完整的助手消息 {content}
	TypeToolCall        = "tool_call"        // Agent 发起工具调用 {name, arguments}
	TypeToolResult      = "tool_result"      // 工具执行结果 {name, content, is_error}
	TypeApprovalRequest = "approval_request" // 工具审批请求 {id, name, arguments}
	TypeTodoUpdate      = "todo_update"      // TODO 列表变更 {content: JSON 数组}
	TypeUsage           = "usage"            // token 用量/速度快照 {prompt_tokens, completion_tokens, total_tokens, context_limit, speed, elapsed_ms, is_final}
	TypeInfo            = "info"             // 信息块 {content}（会话列表 / 技能列表等）
	TypeError           = "error"            // 错误 {message -> content, is_error}
	TypeSessionEnd      = "session_end"      // 本轮对话结束（CUI 可以重新接受输入）
	TypeTaskState       = "task_state"       // 任务状态变更 {state, phase, detail, seq, turn_id}
	TypeHeartbeat       = "heartbeat"        // 存活心跳（携带当前状态快照）
)

// ---- 任务状态模型（机器可读，供外部集成消费） ----
//
// 分两级：
//   - State 表达"终局 / 阻塞"语义，外部消费方只看这一层就够判断
//     "任务完了没、要不要人介入"；
//   - Phase 是 running 内部的细分阶段，供需要进度细节的消费者使用。

// State 任务的主状态。
type State string

const (
	StateIdle        State = "idle"          // 空闲：无进行中的任务（初始态 / /new 之后）
	StateRunning     State = "running"       // 执行中：模型推理或工具执行
	StateAwaitUser   State = "awaiting_user" // 阻塞等待用户介入（工具审批等）
	StateDone        State = "done"          // 完成：任务正常结束
	StateCancelled   State = "cancelled"     // 取消：用户主动中断（Ctrl+C / cancel）
	StateFailed      State = "failed"        // 失败：任务因错误终止
	StateInterrupted State = "interrupted"   // 意外中断：非用户意图（进程退出、panic、心跳超时）
)

// Terminal 返回该状态是否为终结态（任务不再推进）。
func (s State) Terminal() bool {
	switch s {
	case StateDone, StateCancelled, StateFailed, StateInterrupted:
		return true
	}
	return false
}

// Blocks 返回该状态是否在等待外部介入：只有 awaiting_user 会卡住
// 直到用户或外部系统给出答复，其余状态引擎都会自行推进。
func (s State) Blocks() bool { return s == StateAwaitUser }

// Succeeded 返回该状态是否为"任务成功完成"（区别于被取消/失败/中断）。
func (s State) Succeeded() bool { return s == StateDone }

// Valid 返回该字符串是否为已知的 State 取值（外部输入校验用）。
func (s State) Valid() bool {
	switch s {
	case StateIdle, StateRunning, StateAwaitUser,
		StateDone, StateCancelled, StateFailed, StateInterrupted:
		return true
	}
	return false
}

// Phase 执行阶段：StateRunning 内部的细分。终结态与 idle 下为空。
type Phase string

const (
	PhaseLLM      Phase = "llm"      // 调用模型（等待 / 接收输出）
	PhaseTool     Phase = "tool"     // 执行工具，Detail 为工具名
	PhaseSubagent Phase = "subagent" // 单模型子代理，Detail 为模型名
	PhaseFusion   Phase = "fusion"   // 多模型并行竞争，Detail 为参与模型
	PhaseVerdict  Phase = "verdict"  // 等待主模型对 fusion 结果做裁决
	PhaseApproval Phase = "approval" // 等待用户审批，Detail 为工具名
)

// TaskState 任务状态的完整快照。三种途径对外暴露：
//  1. task_state 消息：状态变更时主动广播（pipe 模式的 stdout JSON-Line）；
//  2. heartbeat 消息：周期性携带同一份快照，兼作存活探测；
//  3. 状态文件：由 Sink 原子落盘，供外部进程轮询。
//
// Seq 单调递增，消费者可用它判断"哪条更新"，也可据此发现漏收。
type TaskState struct {
	State     State  `json:"state"`
	PrevState State  `json:"prev_state,omitempty"`
	Phase     Phase  `json:"phase,omitempty"`
	Detail    string `json:"detail,omitempty"` // 阶段细节：工具名 / 模型名 / 错误文本
	Seq       int64  `json:"seq"`              // 状态变更序号，单调递增
	TurnID    int64  `json:"turn_id"`          // 回合序号，从 1 开始；0 表示尚无回合
	Since     int64  `json:"since_ms"`         // 进入当前状态的 Unix 毫秒
	SessionID string `json:"session_id,omitempty"`
	PID       int    `json:"pid,omitempty"` // core 进程号，供外部做存活校验
}

// Message 生成承载该快照的协议消息。msgType 取 TypeTaskState 或 TypeHeartbeat。
func (t TaskState) Message(msgType string) Message {
	m := New(msgType)
	m.State = string(t.State)
	m.PrevState = string(t.PrevState)
	m.Phase = string(t.Phase)
	m.Detail = t.Detail
	m.Seq = t.Seq
	m.TurnID = t.TurnID
	m.SinceMs = t.Since
	m.SessionID = t.SessionID
	m.PID = t.PID
	return m
}

// TaskStateOf 从协议消息还原快照（用于 task_state / heartbeat / session_ready）。
func TaskStateOf(m Message) TaskState {
	return TaskState{
		State:     State(m.State),
		PrevState: State(m.PrevState),
		Phase:     Phase(m.Phase),
		Detail:    m.Detail,
		Seq:       m.Seq,
		TurnID:    m.TurnID,
		Since:     m.SinceMs,
		SessionID: m.SessionID,
		PID:       m.PID,
	}
}

// ImageData 是随用户输入携带的一张图像（多模态输入）。
// Data 为 base64 编码的原始图像字节；MIME 如 "image/png"。
type ImageData struct {
	MIME string `json:"mime,omitempty"`
	Data string `json:"data,omitempty"`
}

// Message 是协议中的每一条 JSON-Line 消息。
type Message struct {
	Type      string `json:"type"`
	Content   string `json:"content,omitempty"`
	Name      string `json:"name,omitempty"`
	Arguments string `json:"arguments,omitempty"`
	ID        string `json:"id,omitempty"` // 审批请求/响应的关联 ID
	IsError   bool   `json:"is_error,omitempty"`
	LinkID    string `json:"link_id,omitempty"`
	Model     string `json:"model,omitempty"`
	Timestamp int64  `json:"ts,omitempty"`

	// Images 随 user_input 携带的图像附件（ctrl+v 粘贴 / ctrl+i 上传）。
	Images []ImageData `json:"images,omitempty"`

	// 以下字段供 type=usage / session_ready 使用。
	PromptTokens     int     `json:"prompt_tokens,omitempty"`     // 提示词 token（估算或真实）
	CompletionTokens int     `json:"completion_tokens,omitempty"` // 补全 token
	TotalTokens      int     `json:"total_tokens,omitempty"`      // 总 token（上下文占用）
	ContextLimit     int     `json:"context_limit,omitempty"`     // 模型上下文窗口上限
	Speed            float64 `json:"speed,omitempty"`             // 输出速度（token/s）
	ElapsedMs        int64   `json:"elapsed_ms,omitempty"`        // 本次调用耗时
	IsFinal          bool    `json:"is_final,omitempty"`          // usage：true=调用结束的最终用量

	// 以下字段承载机器可读的任务状态（type=task_state / heartbeat / session_ready）。
	// 语义见 TaskState；此处扁平展开，与既有 usage 字段风格保持一致。
	State        string `json:"state,omitempty"`
	PrevState    string `json:"prev_state,omitempty"`
	Phase        string `json:"phase,omitempty"`
	Detail       string `json:"detail,omitempty"`
	Seq          int64  `json:"seq,omitempty"`
	TurnID       int64  `json:"turn_id,omitempty"`
	SinceMs      int64  `json:"since_ms,omitempty"`
	SessionID    string `json:"session_id,omitempty"`
	PID          int    `json:"pid,omitempty"`
	HeartbeatSec int    `json:"heartbeat_sec,omitempty"` // session_ready：心跳周期（秒），0=未启用
}

// New 构造带时间戳的消息。
func New(msgType string) Message {
	return Message{Type: msgType, Timestamp: time.Now().UnixMilli()}
}

// String 返回便于日志输出的形式。
func (m Message) String() string {
	b, _ := json.Marshal(m)
	return string(b)
}

// Reader 从 io.Reader 中逐行读取并解码 Message。
type Reader struct {
	scanner *bufio.Scanner
	ch      chan Message
	errCh   chan error
	once    sync.Once
}

// buffer 上限放大，避免超长行被截断。
const maxLineSize = 8 * 1024 * 1024

// NewReader 启动后台 goroutine 持续读取并解码。
func NewReader(r io.Reader) *Reader {
	rd := &Reader{
		scanner: bufio.NewScanner(r),
		ch:      make(chan Message, 64),
		errCh:   make(chan error, 1),
	}
	rd.scanner.Buffer(make([]byte, 0, 64*1024), maxLineSize)
	go rd.loop()
	return rd
}

func (rd *Reader) loop() {
	defer rd.once.Do(func() { close(rd.ch) })
	for rd.scanner.Scan() {
		line := rd.scanner.Bytes()
		if len(line) == 0 {
			continue
		}
		var m Message
		if err := json.Unmarshal(line, &m); err != nil {
			// 非协议行（例如误入的日志），跳过但记录错误
			select {
			case rd.errCh <- fmt.Errorf("protocol: skip malformed line: %v", err):
			default:
			}
			continue
		}
		rd.ch <- m
	}
	if err := rd.scanner.Err(); err != nil {
		rd.errCh <- err
	}
}

// Messages 返回消息通道。
func (rd *Reader) Messages() <-chan Message { return rd.ch }

// Err 返回读取过程中的错误（流结束或解析层错误，解析错误不会中断流）。
func (rd *Reader) Err() error {
	select {
	case err := <-rd.errCh:
		return err
	default:
		return nil
	}
}

// Writer 将 Message 以 JSON-Line 形式写出。每次写后立即 Flush（无缓冲），
// 这是 Pipe 模式下避免 CUI 卡死的关键（spec 8.3）。
type Writer struct {
	mu  sync.Mutex
	out io.Writer
	bw  *bufio.Writer
}

// NewWriter 创建带互斥保护的行协议写出器。
func NewWriter(w io.Writer) *Writer {
	return &Writer{out: w, bw: bufio.NewWriter(w)}
}

// Write 序列化并写出一行，随后立即 Flush。
func (wr *Writer) Write(m Message) error {
	data, err := json.Marshal(m)
	if err != nil {
		return fmt.Errorf("protocol: marshal message: %w", err)
	}
	wr.mu.Lock()
	defer wr.mu.Unlock()
	if _, err := wr.bw.Write(data); err != nil {
		return err
	}
	if err := wr.bw.WriteByte('\n'); err != nil {
		return err
	}
	return wr.bw.Flush()
}
