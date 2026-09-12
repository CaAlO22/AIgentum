// Package engine 实现 Agent 核心循环（ReAct 循环）：
// 思考 -> 调用工具 -> 获取结果 -> 继续思考，直到产出最终回复。
// 主 Agent 额外持有 subagent / fusion_subagent 两个元工具。
package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"strings"
	"sync"
	"time"

	"aigentum/internal/browser"
	"aigentum/internal/config"
	"aigentum/internal/fusion"
	"aigentum/internal/llm"
	"aigentum/internal/mem"
	"aigentum/internal/protocol"
	"aigentum/internal/session"
	"aigentum/internal/skills"
	"aigentum/internal/tools"
)

// Emitter 将协议事件发给前端（pipe 模式写 stdout；独立模式打印终端）。
type Emitter func(protocol.Message)

// ApprovalDecision 工具审批决定。
type ApprovalDecision int

const (
	ApprovalDeny   ApprovalDecision = iota // 拒绝本次调用
	ApprovalAllow                          // 允许本次调用
	ApprovalAlways                         // 本会话内始终允许该工具
)

// ApprovalFunc 审批回调（独立 CLI 模式使用）：阻塞等待用户决定。
type ApprovalFunc func(tool, args string) ApprovalDecision

// Options 引擎构造参数。
type Options struct {
	Config       *config.Config
	Model        string       // 覆盖 cfg.Models.Primary
	Scope        *tools.Scope // 非 nil 时启用沙箱
	SubMode      SubMode      // 非空表示子代理模式（禁用元工具）
	SystemPrompt string       // 覆盖默认系统提示词
	MaxTokens    int          // 单请求 max_tokens（子代理用）
	WorkDir      string       // 会话存储 / 技能 / AGENTS.md 的解析根目录（默认当前目录）
	Approver     ApprovalFunc // 非 nil 时用于副作用工具审批；nil 时走协议 approval_request
	Emitter      Emitter
	Logger       *log.Logger

	// 对外状态接口（可选，详见 protocol.TaskState）：
	// OnStateChange 为状态变更订阅回调；StateSinks 为状态消费者
	// （状态文件 / webhook 等）。两者都必须非阻塞——由 Tracker 的
	// 后台 goroutine 串行调用，慢消费者只会拖慢自己，不会拖慢 Agent 循环。
	OnStateChange func(protocol.TaskState)
	StateSinks    []StateSink
}

// 常量：迭代与上下文控制。
const (
	maxIterations      = 80      // 单轮最多工具循环次数（防爆循环）
	defaultContextWin  = 265_000 // 配置缺省上下文窗口（token）
	verdictMaxAttempts = 3       // 裁决 JSON 解析最大重试次数
	bytesPerToken      = 4       // token 估算：字节/4
)

// Engine 持有单次会话的全部状态。
type Engine struct {
	cfg        *config.Config
	client     *llm.Client
	dispatcher *tools.Dispatcher
	emit       Emitter
	logger     *log.Logger

	history      []llm.Message
	systemPrompt string
	maxTokens    int
	model        string
	workDir      string
	ctxWindow    int // 模型上下文窗口（token）
	histBudget   int // 历史字节预算（约 80% 窗口），超出做滑动窗口裁剪

	subMode SubMode
	fusion  *fusion.Runner // 主代理持有；子代理为 nil
	pending *pendingVerdict
	turnCtx context.Context

	// 审批：仅主代理生效
	approver      ApprovalFunc
	allowed       map[string]bool
	approvalMu    sync.Mutex
	approvalChans map[string]chan ApprovalDecision
	approvalSeq   int

	// turnMu 保护 cancelFn 的跨 goroutine 读写
	// （runPipe 的 cancel/new_session 从读循环 goroutine 调用 Cancel）。
	turnMu   sync.Mutex
	cancelFn context.CancelFunc

	// 会话持久化：仅主代理生效
	store        *session.Store
	sessionID    string
	sessionStart time.Time

	skills []skills.Skill

	// 分层记忆（仅主代理）：mem 为持久记忆库（RAG 检索 + 环境信息注入）。
	mem *mem.Store

	// tracker 维护对外暴露的任务状态（机器可读），并向订阅方派发变更。
	tracker *Tracker
}

// pendingVerdict 裁决等待状态。
type pendingVerdict struct {
	session  *fusion.Session
	attempts int
}

// New 创建引擎。
func New(opts Options) (*Engine, error) {
	model := opts.Model
	if model == "" {
		model = opts.Config.Models.Primary
	}
	logger := opts.Logger
	if logger == nil {
		logger = log.New(io.Discard, "", 0)
	}
	var runner *fusion.Runner
	if opts.SubMode == "" {
		runner = fusion.NewRunner(opts.Config, opts.Emitter, logger)
	}
	dispatcher := tools.NewDispatcher(opts.Scope)
	if opts.SubMode == "" {
		// 浏览器仅主代理可用（子代理受沙箱约束，不允许操控外部进程）
		dispatcher.EnableBrowser(browser.Options{
			Executable:   opts.Config.Browser.Executable,
			Headless:     opts.Config.Browser.IsHeadless(),
			UserDataDir:  opts.Config.Browser.UserDataDir,
			SearchEngine: opts.Config.Browser.SearchEngine,
		})
	}

	workDir := opts.WorkDir
	if workDir == "" {
		workDir = workDirOf(opts.Scope)
	}

	var discovered []skills.Skill
	var store *session.Store
	var sessionID string
	var sessionStart time.Time
	var memStore *mem.Store
	if opts.SubMode == "" {
		discovered = skills.Discover(workDir)
		if s, err := session.NewStore(workDir); err == nil {
			store = s
		} else {
			logger.Printf("session store disabled: %v", err)
		}
		sessionID = session.NewID()
		sessionStart = time.Now()
		// 持久记忆（用户级，跨项目）：打开失败不阻断会话，仅禁用相关能力。
		if s, err := mem.OpenUserStore(); err == nil {
			memStore = s
		} else {
			logger.Printf("persistent memory disabled: %v", err)
		}
		dispatcher.EnableMemory(workDir, memStore)
	}
	agentsMD := LoadAgentsMD(workDir)

	// 上下文窗口（token）与历史裁剪预算（按 4 字节/token 估算，预留 20% 余量）。
	// 预算下限 200KB 防止过度裁剪，但不超过完整窗口（尊重用户自定义的小上下文）。
	ctxWindow := opts.Config.Models.ContextWindow
	if ctxWindow <= 0 {
		ctxWindow = defaultContextWin
	}
	histBudget := ctxWindow * bytesPerToken * 4 / 5
	if floor := min(200_000, ctxWindow*bytesPerToken); histBudget < floor {
		histBudget = floor
	}

	sysPrompt := opts.SystemPrompt
	if sysPrompt == "" {
		if opts.SubMode != "" {
			sysPrompt = BuildSubSystemPrompt(opts.SubMode, model, workDir, opts.ScopeShellAllow(), agentsMD)
		} else {
			sysPrompt = BuildMainSystemPrompt(opts.Config, workDir, agentsMD, discovered,
				BuildMemorySection(mem.LoadProjectMemory(workDir), memStore))
		}
	}

	// 状态追踪器：sessionID 此时已确定（子代理模式为空串）。
	tracker := NewTracker(opts.Emitter, logger, sessionID)
	tracker.OnChange(opts.OnStateChange) // OnChange 已做 nil 检查
	for _, s := range opts.StateSinks {
		tracker.AddSink(s)
	}

	return &Engine{
		cfg:           opts.Config,
		client:        llm.NewClient(opts.Config.API.Endpoint, opts.Config.API.APIKey, model),
		dispatcher:    dispatcher,
		emit:          opts.Emitter,
		logger:        logger,
		systemPrompt:  sysPrompt,
		maxTokens:     opts.MaxTokens,
		model:         model,
		workDir:       workDir,
		ctxWindow:     ctxWindow,
		histBudget:    histBudget,
		subMode:       opts.SubMode,
		fusion:        runner,
		approver:      opts.Approver,
		allowed:       map[string]bool{},
		approvalChans: map[string]chan ApprovalDecision{},
		store:         store,
		sessionID:     sessionID,
		sessionStart:  sessionStart,
		skills:        discovered,
		mem:           memStore,
		tracker:       tracker,
	}, nil
}

// workDirOf 从 Scope 推导工作目录（子代理为沙箱根，主代理为当前目录）。
func workDirOf(scope *tools.Scope) string {
	if scope != nil && scope.Root != "" {
		return scope.Root
	}
	wd, err := os.Getwd()
	if err != nil {
		return "."
	}
	return wd
}

// ScopeShellAllow 辅助方法：返回作用域命令白名单（用于子代理提示词）。
func (o *Options) ScopeShellAllow() []string {
	if o.Scope == nil {
		return nil
	}
	return o.Scope.AllowCommands
}

// Cancel 取消当前正在进行的生成（Ctrl+C / 双击 ESC）。
func (e *Engine) Cancel() {
	e.turnMu.Lock()
	defer e.turnMu.Unlock()
	if e.cancelFn != nil {
		e.cancelFn()
	}
}

// ModelName 返回引擎实际使用的模型名（覆盖或主配置）。
func (e *Engine) ModelName() string { return e.model }

// State 返回当前任务状态快照（机器可读）。
// 这是外部集成读取状态的主要入口：state 回答"完了没 / 要不要人介入"，
// phase / detail 提供进行中的进度细节，seq 用于判定快照新旧。
func (e *Engine) State() protocol.TaskState { return e.tracker.Snapshot() }

// OnStateChange 注册状态变更订阅回调。回调由后台 goroutine 串行调用，
// 必须非阻塞，且不得反向调用引擎的状态接口（避免死锁）。
func (e *Engine) OnStateChange(hook func(protocol.TaskState)) { e.tracker.OnChange(hook) }

// AddStateSink 注册状态消费者（状态文件 / webhook / 未来的 HTTP 端点等）。
// 注册时立即收到当前状态。
func (e *Engine) AddStateSink(s StateSink) { e.tracker.AddSink(s) }

// MarkInterrupted 由宿主在任务进行中遭遇非用户意图的中断时调用
// （Agent 循环 panic、宿主进程即将退出等）。
// 与 cancelled 的区别：cancelled 是用户主动取消，interrupted 是意外。
func (e *Engine) MarkInterrupted(reason string) {
	e.tracker.Finish(protocol.StateInterrupted, reason)
}

// Close 释放引擎持有的资源（浏览器进程等）。进程退出前调用。
// 若此时仍有任务处于非终结态，状态会被置为 interrupted 并广播/落盘——
// 这样外部消费方不会看到一个永远停在 running 的任务。
func (e *Engine) Close() {
	e.Cancel()
	e.dispatcher.Close()
	e.tracker.Close()
}

// Reset 开始新会话（/new）：
// 取消进行中的回合、清理未裁决的 Fusion 现场（自动 reject + 删除 worktree）、
// 清空对话历史、TODO 列表与"始终允许"的审批记忆，并轮换新的会话 ID。
// 调用方需保证与 Run 串行（或持有同一把锁）。
func (e *Engine) Reset() {
	e.Cancel()
	if e.pending != nil {
		e.forceReject() // 内部会清理 worktree/分支并清空 pending
	}
	e.pending = nil
	e.history = nil
	e.allowed = map[string]bool{}
	if e.store != nil {
		e.sessionID = session.NewID()
		e.sessionStart = time.Now()
		e.tracker.SetSession(e.sessionID)
	}
	e.dispatcher.SetTodos(nil)
	e.emitTodos()
	e.tracker.Idle("new session")
}

// SessionID 返回当前会话 ID（子代理模式为空串）。
func (e *Engine) SessionID() string { return e.sessionID }

// saveSession 将当前会话落盘（仅主代理且历史非空）。
func (e *Engine) saveSession() {
	if e.store == nil || e.sessionID == "" || len(e.history) == 0 {
		return
	}
	sess := &session.Session{
		ID:        e.sessionID,
		Model:     e.model,
		WorkDir:   e.workDir,
		CreatedAt: e.sessionStart,
		Messages:  e.history,
		Todos:     e.dispatcher.Todos(),
	}
	if err := e.store.Save(sess); err != nil {
		e.logger.Printf("save session %s failed: %v", e.sessionID, err)
	}
}

// Resume 恢复已保存的会话（/resume）。id 为空时恢复最近会话。
// 与 Reset 一样需要先清理进行中的回合与未裁决现场。
func (e *Engine) Resume(id string) (string, error) {
	if e.store == nil {
		return "resume", fmt.Errorf("session persistence is not available in this mode")
	}
	e.Cancel()
	if e.pending != nil {
		e.forceReject()
	}
	sess, err := e.store.Load(id)
	if err != nil {
		return "resume", err
	}
	e.history = sess.Messages
	e.sessionID = sess.ID
	e.sessionStart = sess.CreatedAt
	e.allowed = map[string]bool{}
	e.dispatcher.SetTodos(sess.Todos)
	e.emitTodos()
	e.tracker.SetSession(sess.ID)
	e.tracker.Idle("resumed session " + sess.ID)
	return fmt.Sprintf("resumed session %s (%d messages, model %s, saved %s)",
		sess.ID, len(sess.Messages), sess.Model, sess.UpdatedAt.Format("2006-01-02 15:04")), nil
}

// ListSessions 列出可恢复的会话摘要。
func (e *Engine) ListSessions() ([]session.Info, error) {
	if e.store == nil {
		return nil, fmt.Errorf("session persistence is not available in this mode")
	}
	return e.store.List()
}

// Skills 返回已发现的技能列表。
func (e *Engine) Skills() []skills.Skill { return e.skills }

// injectMemoryContext 以用户输入为查询检索持久记忆（自适应 RAG：基础 3 条，
// 第 4、5 条相似度达第 3 条的 90% 时一并选入），命中时把结果格式化为上下文
// 块前缀注入本轮提示词，并向终端广播召回条数。未命中返回原文。
func (e *Engine) injectMemoryContext(userInput string) string {
	if e.mem == nil || strings.TrimSpace(userInput) == "" {
		return userInput
	}
	hits := e.mem.SearchAdaptive(userInput)
	if len(hits) == 0 {
		return userInput
	}
	e.emit(protocol.Message{
		Type:    protocol.TypeStatus,
		Content: fmt.Sprintf("召回了 %d 条记忆", len(hits)),
	})
	var sb strings.Builder
	sb.WriteString("[Relevant memories retrieved from persistent memory]\n")
	for _, h := range hits {
		content := strings.ReplaceAll(strings.TrimSpace(h.Content), "\n", " ")
		fmt.Fprintf(&sb, "- (%s) %s\n", h.Kind, content)
	}
	sb.WriteString("[End of memories]\n\n")
	return sb.String() + userInput
}

// InitEnv 执行环境检查（/init）：采集本机环境信息，作为 environment 条目
// 写入持久记忆（替换旧环境条目），下次会话起全量注入系统提示词。
func (e *Engine) InitEnv() (string, error) {
	if e.mem == nil {
		return "", fmt.Errorf("persistent memory is not available")
	}
	report := mem.CheckEnvironment(e.workDir)
	if _, err := e.mem.ReplaceEnvironment(report); err != nil {
		return "", fmt.Errorf("save environment to persistent memory: %w", err)
	}
	return report + "\n\nSaved to persistent memory; it will be injected into the system prompt of future sessions.", nil
}

// TodoText 渲染当前 TODO 清单（/todo 指令的输出）。
func (e *Engine) TodoText() string { return tools.RenderTodos(e.dispatcher.Todos()) }

// emitTodos 广播 TODO 列表变更。空列表不上报，避免 /new、/resume
// 复位后向前端刷出 "todo: null/[]" 噪音。
func (e *Engine) emitTodos() {
	items := e.dispatcher.Todos()
	if len(items) == 0 {
		return
	}
	data, err := json.Marshal(items)
	if err != nil {
		return
	}
	e.emit(protocol.Message{Type: protocol.TypeTodoUpdate, Content: string(data)})
}

// Undo 撤销最近一轮 agent 造成的文件修改（write_file/edit_file），返回摘要。
// 调用方需保证与 Run 串行（或持有同一把锁）。
func (e *Engine) Undo() (string, error) {
	applied, summary, err := e.dispatcher.Undo()
	if applied {
		e.history = append(e.history, llm.Message{
			Role: llm.RoleUser,
			Content: "SYSTEM (out-of-band): the user executed /undo. " + summary +
				". Those file changes are now reverted; do not assume they are still in effect.",
		})
	}
	e.saveSession()
	return summary, err
}

// Redo 重新应用最近被撤销的一轮文件修改，返回摘要。
func (e *Engine) Redo() (string, error) {
	applied, summary, err := e.dispatcher.Redo()
	if applied {
		e.history = append(e.history, llm.Message{
			Role: llm.RoleUser,
			Content: "SYSTEM (out-of-band): the user executed /redo. " + summary +
				". Those file changes are back in effect.",
		})
	}
	e.saveSession()
	return summary, err
}

// Run 执行一轮对话：接收用户输入，驱动 ReAct 循环直至结束。
func (e *Engine) Run(userInput string) error {
	return e.RunWithImages(userInput, nil)
}

// RunWithImages 执行一轮对话，支持随输入携带图像（多模态）。
func (e *Engine) RunWithImages(userInput string, images []llm.ImagePart) error {
	// 分层记忆加载：以本轮用户输入为查询，自适应 RAG 检索持久记忆
	// （基础 3 条，第 4、5 条相似度达第 3 条的 90% 时一并选入），
	// 命中则作为上下文前缀注入（新会话首轮与用户询问相关内容时自然生效）。
	userInput = e.injectMemoryContext(userInput)

	e.dispatcher.BeginTurn()
	defer e.dispatcher.EndTurn()

	ctx, cancel := context.WithCancel(context.Background())
	e.turnCtx = ctx
	e.turnMu.Lock()
	e.cancelFn = cancel
	e.turnMu.Unlock()
	defer func() {
		cancel()
		e.turnMu.Lock()
		e.cancelFn = nil
		e.turnMu.Unlock()
	}()

	userMsg := llm.Message{Role: llm.RoleUser, Content: userInput}
	if len(images) > 0 {
		userMsg.Images = images
	}
	e.history = append(e.history, userMsg)

	// 回合开始：状态进入 running/llm。先置状态再发 status:"thinking"，
	// 让外部消费方（含 Ctrl+C 判定）从回合起点就能看到"有任务在跑"。
	e.tracker.BeginTurn()
	e.tracker.Set(protocol.StateRunning, protocol.PhaseLLM, "")
	e.emitStatus("thinking")

	for i := 0; i < maxIterations; i++ {
		e.trimHistory()
		// 未在等裁决时才回到 llm 阶段；等裁决期间保持 PhaseVerdict，
		// 否则外部会看到"裁决等待"被误报成普通推理。
		if e.pending == nil {
			e.tracker.Set(protocol.StateRunning, protocol.PhaseLLM, "")
		}
		msgs := e.messages()
		promptEst := estimateTokens(msgs)
		// 请求开始：广播当前上下文占用估算（前端实时显示）。
		e.emit(protocol.Message{
			Type: protocol.TypeUsage, PromptTokens: promptEst, ContextLimit: e.ctxWindow,
		})

		req := &llm.ChatRequest{Messages: msgs, Tools: e.toolDefs(), MaxTokens: e.maxTokens}
		callStart := time.Now()

		resp, err := e.client.ChatStream(ctx, req,
			func(delta string) {
				e.emit(protocol.Message{Type: protocol.TypeAssistantDelta, Content: delta})
			},
			func(delta string) {
				e.emit(protocol.Message{Type: protocol.TypeThinkingDelta, Content: delta})
			})
		if err != nil {
			if errors.Is(err, context.Canceled) || ctx.Err() != nil {
				// 取消（用户意图）：补发 session_end 让前端恢复输入，
				// 否则提示符永不回来。
				e.tracker.Finish(protocol.StateCancelled, "cancelled by user")
				e.emitStatus("cancelled")
				e.emit(protocol.Message{Type: protocol.TypeSessionEnd})
				return nil
			}
			// 失败（非用户意图）：LLM 端点错误、网络中断、上下文溢出等。
			e.tracker.Finish(protocol.StateFailed, err.Error())
			e.emit(protocol.Message{Type: protocol.TypeError, Content: err.Error(), IsError: true})
			return err
		}
		msg := resp.Choices[0].Message
		e.emitUsageFinal(resp, msg, promptEst, time.Since(callStart))
		e.history = append(e.history, msg)
		e.emit(protocol.Message{Type: protocol.TypeAssistantMsg, Content: msg.Content})

		// 若在等待 Fusion 裁决，尝试从本条消息提取裁决 JSON。
		if e.pending != nil {
			if verdict, ok := extractVerdict(msg.Content); ok {
				if e.handleVerdict(verdict) {
					continue // 裁决已执行，注入结果让 Agent 收尾
				}
			}
			// 未提取到：重试或放弃
			e.pending.attempts++
			if e.pending.attempts < verdictMaxAttempts {
				e.history = append(e.history, llm.Message{
					Role: llm.RoleUser,
					Content: "INVALID VERDICT: your previous message did not contain a parseable verdict JSON. " +
						"Output ONLY the JSON object now, e.g. {\"verdict\":\"adopt\",\"model\":\"<name>\",\"reason\":\"...\"}",
				})
				continue
			}
			// 放弃：默认 reject 并清理现场
			e.forceReject()
			continue
		}

		if len(msg.ToolCalls) == 0 {
			break // 最终回复
		}

		for _, tc := range msg.ToolCalls {
			// 工具执行阶段（工具名进 Detail）：审批等待由 requestApproval
			// 接管为 awaiting_user，返回后由 execTool 恢复为 running/tool。
			e.tracker.Set(protocol.StateRunning, protocol.PhaseTool, tc.Function.Name)
			e.emit(protocol.Message{Type: protocol.TypeToolCall, Name: tc.Function.Name, Arguments: tc.Function.Arguments})
			result, isErr := e.execTool(ctx, tc)
			e.emit(protocol.Message{Type: protocol.TypeToolResult, Name: tc.Function.Name, Content: result, IsError: isErr})
			e.history = append(e.history, llm.Message{
				Role: llm.RoleTool, ToolCallID: tc.ID, Name: tc.Function.Name, Content: result,
			})
		}
		if e.pending != nil {
			// 本轮产出了 fusion 材料，下一轮等待主模型给出裁决 JSON。
			e.tracker.Set(protocol.StateRunning, protocol.PhaseVerdict, "")
		} else {
			e.tracker.Set(protocol.StateRunning, protocol.PhaseLLM, "")
		}
		e.emitStatus("thinking")
	}

	e.tracker.Finish(protocol.StateDone, "")
	e.emit(protocol.Message{Type: protocol.TypeSessionEnd})
	e.saveSession()
	return nil
}

// emitStatus 发送状态事件。
func (e *Engine) emitStatus(s string) {
	e.emit(protocol.Message{Type: protocol.TypeStatus, Content: s})
}

// emitUsageFinal 广播本次调用的最终用量与输出速度（优先真实 usage，缺省回落到估算）。
func (e *Engine) emitUsageFinal(resp *llm.ChatResponse, msg llm.Message, promptEst int, elapsed time.Duration) {
	prompt := resp.Usage.PromptTokens
	if prompt <= 0 {
		prompt = promptEst
	}
	completion := resp.Usage.CompletionTokens
	if completion <= 0 {
		completion = (len(msg.Content) + len(msg.Reasoning)) / bytesPerToken
	}
	total := resp.Usage.TotalTokens
	if total <= 0 {
		total = prompt + completion
	}
	var speed float64
	if sec := elapsed.Seconds(); sec > 0 {
		speed = float64(completion) / sec
	}
	e.emit(protocol.Message{
		Type:             protocol.TypeUsage,
		IsFinal:          true,
		PromptTokens:     prompt,
		CompletionTokens: completion,
		TotalTokens:      total,
		ContextLimit:     e.ctxWindow,
		Speed:            speed,
		ElapsedMs:        elapsed.Milliseconds(),
	})
}

// estimateTokens 按字节/4 估算一组消息的 token 数（含工具调用块与图像附件）。
func estimateTokens(msgs []llm.Message) int {
	n := 0
	for _, m := range msgs {
		n += len(m.Content) + 16
		for _, img := range m.Images {
			n += len(img.Data) + 64
		}
		for _, tc := range m.ToolCalls {
			n += len(tc.Function.Name) + len(tc.Function.Arguments) + 24
		}
	}
	return n / bytesPerToken
}

// messages 组装完整请求消息（system + history）。
func (e *Engine) messages() []llm.Message {
	out := make([]llm.Message, 0, len(e.history)+1)
	out = append(out, llm.Message{Role: llm.RoleSystem, Content: e.systemPrompt})
	return append(out, e.history...)
}

// toolDefs 返回可用工具定义（子代理无元工具、浏览器与记忆工具）。
func (e *Engine) toolDefs() []llm.Tool {
	defs := tools.Definitions()
	if e.subMode != "" || e.fusion == nil {
		filtered := defs
		if e.subMode != "" {
			filtered = make([]tools.RawTool, 0, len(defs))
			for _, d := range defs {
				// 记忆与浏览器仅主代理可用：子代理受沙箱约束，
				// 且不应读写跨会话/跨项目的用户级状态。
				if d.Function.Name == tools.ToolBrowser ||
					d.Function.Name == tools.ToolEditMemory ||
					d.Function.Name == tools.ToolSearchMemory {
					continue
				}
				filtered = append(filtered, d)
			}
		}
		return convertDefs(filtered)
	}
	meta := []tools.RawTool{{
		Type: "function",
		Function: tools.RawFunction{
			Name:        "subagent",
			Description: "Delegate a well-defined subtask to a SINGLE cheap sub-model. Returns the sub-agent's final report.",
			Parameters: map[string]any{
				"type":     "object",
				"required": []string{"mission_context", "model"},
				"properties": map[string]any{
					"mission_context": map[string]any{"type": "string", "description": "Complete, self-contained description of the subtask"},
					"model":           map[string]any{"type": "string", "description": "Model name chosen from the sub-model roster"},
				},
			},
		},
	}, {
		Type: "function",
		Function: tools.RawFunction{
			Name:        "fusion_subagent",
			Description: "Fan out a complex task to MULTIPLE sub-models running in parallel git worktrees, then review their reports/diffs and adjudicate. ONLY for debugging/refactoring/modifying EXISTING projects - NEVER for creating a project from scratch.",
			Parameters: map[string]any{
				"type":     "object",
				"required": []string{"mission_context"},
				"properties": map[string]any{
					"mission_context": map[string]any{"type": "string", "description": "Complete task description given to every competing agent"},
					"models":          map[string]any{"type": "string", "description": `"default" for all configured sub-models, or comma-separated subset`},
				},
			},
		},
	}}
	return convertDefs(append(defs, meta...))
}

// convertDefs 将 tools 包的定义转换为 llm.Tool。
func convertDefs(raw []tools.RawTool) []llm.Tool {
	out := make([]llm.Tool, 0, len(raw))
	for _, t := range raw {
		out = append(out, llm.Tool{Type: t.Type, Function: llm.ToolFunction{
			Name: t.Function.Name, Description: t.Function.Description, Parameters: t.Function.Parameters,
		}})
	}
	return out
}

// execTool 分发执行一次工具调用，返回 (结果文本, 是否错误)。
func (e *Engine) execTool(ctx context.Context, tc llm.ToolCall) (string, bool) {
	name := tc.Function.Name
	args := tc.Function.Arguments

	// 副作用工具需用户审批（仅主代理；read-only 工具与 browser 安全动作免审批）
	if e.needsApprovalArgs(name, args) {
		if decision := e.requestApproval(ctx, name, args); decision == ApprovalDeny {
			return fmt.Sprintf("ERROR: the user DENIED the %s call. Do not retry the same operation; ask the user how to proceed.", name), true
		}
	}

	// 标准工具
	if tools.KnownStandardTools[name] {
		result, err := e.dispatcher.Execute(name, args)
		if err != nil {
			return "ERROR: " + err.Error(), true
		}
		if name == tools.ToolTodo {
			e.emitTodos()
		}
		return result, false
	}

	// 元工具（仅主代理）
	if e.subMode != "" || e.fusion == nil {
		return fmt.Sprintf("ERROR: tool %q is not available in this agent mode", name), true
	}

	var argsMap map[string]any
	if err := json.Unmarshal([]byte(args), &argsMap); err != nil {
		return "ERROR: invalid arguments JSON: " + err.Error(), true
	}
	strArg := func(k string) string {
		if v, ok := argsMap[k].(string); ok {
			return v
		}
		return ""
	}

	switch name {
	case "subagent":
		mission := strings.TrimSpace(strArg("mission_context"))
		model := strings.TrimSpace(strArg("model"))
		if mission == "" || model == "" {
			return "ERROR: subagent requires mission_context and model", true
		}
		if _, ok := e.cfg.FindSubModel(model); !ok {
			return fmt.Sprintf("ERROR: model %q is not in the sub-model roster %v", model, e.cfg.SubModelNames()), true
		}
		e.emitStatus("subagent[" + model + "]: running")
		e.tracker.Set(protocol.StateRunning, protocol.PhaseSubagent, model)
		report, err := e.fusion.RunSubagent(ctx, mission, model)
		if err != nil {
			if ctx.Err() != nil {
				return "ERROR: subagent cancelled", true
			}
			return "ERROR: subagent failed: " + err.Error(), true
		}
		return report, false

	case "fusion_subagent":
		mission := strings.TrimSpace(strArg("mission_context"))
		modelsArg := strings.TrimSpace(strArg("models"))
		if mission == "" {
			return "ERROR: fusion_subagent requires mission_context", true
		}
		modelsList, err := e.resolveFusionModels(modelsArg)
		if err != nil {
			return "ERROR: " + err.Error(), true
		}
		e.tracker.Set(protocol.StateRunning, protocol.PhaseFusion, strings.Join(modelsList, ","))
		session, err := e.fusion.RunFusion(ctx, mission, modelsList)
		if err != nil {
			// 硬拦截（spec 5.2）：非已存在 Git 仓库时返回规范规定的错误文本
			return "ERROR: " + err.Error(), true
		}
		// 设置裁决等待状态，并在历史中注入裁决请求
		e.pending = &pendingVerdict{session: session}
		e.history = append(e.history, llm.Message{Role: llm.RoleUser, Content: verdictRequestText()})
		return session.Materials(), false

	default:
		return fmt.Sprintf("ERROR: unknown tool %q", name), true
	}
}

// needsApproval 判断工具调用是否需要用户审批。
// 规则：仅主代理生效；read-only 工具（read_file/list_directory/todo）免审批；
// 副作用标准工具与元工具（subagent/fusion_subagent）需要审批；
// "始终允许"的决定按工具名记忆。
func (e *Engine) needsApproval(name string) bool {
	if e.subMode != "" {
		return false
	}
	switch name {
	case tools.ToolReadFile, tools.ToolListDirectory, tools.ToolTodo:
		return false
	}
	// 记忆工具属于 agent 自管理状态（类似 todo），免审批。
	if name == tools.ToolEditMemory || name == tools.ToolSearchMemory {
		return false
	}
	if !tools.KnownStandardTools[name] && name != "subagent" && name != "fusion_subagent" {
		return false // 未知工具走 unknown 错误路径，不审批
	}
	return !e.allowed[name]
}

// needsApprovalArgs 按参数细分审批（browser：temp profile 安全动作免审批，user profile 全审批）。
func (e *Engine) needsApprovalArgs(name, args string) bool {
	if name != tools.ToolBrowser {
		return e.needsApproval(name)
	}
	if e.subMode != "" || e.allowed[name] {
		return false
	}
	var parsed struct {
		Action  string `json:"action"`
		Profile string `json:"profile"`
	}
	if err := json.Unmarshal([]byte(args), &parsed); err != nil {
		return true // 无法解析动作时保守要求审批
	}
	return tools.BrowserNeedsApproval(parsed.Action, parsed.Profile)
}

// requestApproval 请求审批：优先走 Approver 回调（独立 CLI）；
// 否则经协议发送 approval_request 并阻塞等待 approval_response（pipe 模式）。
func (e *Engine) requestApproval(ctx context.Context, name, args string) ApprovalDecision {
	if e.approver != nil {
		e.tracker.Set(protocol.StateAwaitUser, protocol.PhaseApproval, name)
		d := e.approver(name, args)
		if d == ApprovalAlways {
			e.allowed[name] = true
		}
		e.tracker.Set(protocol.StateRunning, protocol.PhaseTool, name)
		return d
	}

	e.approvalMu.Lock()
	e.approvalSeq++
	id := fmt.Sprintf("appr-%d-%d", time.Now().UnixMilli(), e.approvalSeq)
	ch := make(chan ApprovalDecision, 1)
	e.approvalChans[id] = ch
	e.approvalMu.Unlock()
	defer func() {
		e.approvalMu.Lock()
		delete(e.approvalChans, id)
		e.approvalMu.Unlock()
	}()

	// 进入"等待用户介入"：这是唯一会阻塞引擎推进的状态，
	// 外部消费方（自动化脚本、监控）据此知道必须有人来应答。
	e.tracker.Set(protocol.StateAwaitUser, protocol.PhaseApproval, name)
	e.emit(protocol.Message{Type: protocol.TypeApprovalRequest, ID: id, Name: name, Arguments: args})
	select {
	case d := <-ch:
		if d == ApprovalAlways {
			e.allowed[name] = true
		}
		// 无论批准与否，都回到工具执行阶段继续本轮。
		e.tracker.Set(protocol.StateRunning, protocol.PhaseTool, name)
		return d
	case <-ctx.Done():
		e.tracker.Set(protocol.StateRunning, protocol.PhaseTool, name)
		return ApprovalDeny // 回合被取消视为拒绝
	}
}

// ResolveApproval 处理前端返回的审批响应（pipe 模式由协议循环调用）。
// content 取值："allow" / "always" / "deny"（其它一律视为 deny）。
func (e *Engine) ResolveApproval(id, content string) {
	var d ApprovalDecision
	switch strings.ToLower(strings.TrimSpace(content)) {
	case "allow", "y", "yes":
		d = ApprovalAllow
	case "always", "a":
		d = ApprovalAlways
	default:
		d = ApprovalDeny
	}
	e.approvalMu.Lock()
	ch, ok := e.approvalChans[id]
	e.approvalMu.Unlock()
	if ok {
		select {
		case ch <- d:
		default:
		}
	}
}

// resolveFusionModels 解析 models 参数："default" -> 全部；逗号分隔 -> 子集。
func (e *Engine) resolveFusionModels(arg string) ([]string, error) {
	roster := e.cfg.SubModelNames()
	if len(roster) == 0 {
		return nil, fmt.Errorf("no sub-models configured (models.sub is empty)")
	}
	if arg == "" || arg == "default" || arg == "\"default\"" {
		return roster, nil
	}
	var picked []string
	for _, name := range strings.Split(arg, ",") {
		name = strings.TrimSpace(strings.Trim(strings.TrimSpace(name), `"`))
		if name == "" {
			continue
		}
		if name == "default" {
			continue
		}
		if _, ok := e.cfg.FindSubModel(name); !ok {
			return nil, fmt.Errorf("model %q is not in the sub-model roster %v", name, roster)
		}
		picked = append(picked, name)
	}
	if len(picked) == 0 {
		return nil, fmt.Errorf("models argument resolved to an empty set")
	}
	return picked, nil
}

// handleVerdict 执行裁决。返回 true 表示已注入结果并应继续循环。
func (e *Engine) handleVerdict(v fusion.Verdict) bool {
	session := e.pending.session
	e.pending = nil

	if v.Verdict == "adopt" && v.Model == "" {
		e.pending = &pendingVerdict{session: session}
		return false
	}
	outcome, err := e.fusion.ExecuteVerdict(v, session)
	if err != nil {
		outcome = "ERROR executing verdict: " + err.Error()
	}
	e.history = append(e.history, llm.Message{
		Role: llm.RoleUser,
		Content: "SYSTEM: verdict executed by engine.\n" + outcome +
			"\nBriefly inform the user of the outcome and any follow-ups you recommend. Do not repeat the diffs.",
	})
	return true
}

// forceReject 裁决解析失败达到上限：默认 reject 并清理。
func (e *Engine) forceReject() {
	session := e.pending.session
	e.pending = nil
	v := fusion.Verdict{Verdict: "reject", Reason: "auto-reject: main agent failed to produce a parseable verdict JSON"}
	outcome, err := e.fusion.ExecuteVerdict(v, session)
	if err != nil {
		outcome = "ERROR: " + err.Error()
	}
	e.history = append(e.history, llm.Message{
		Role: llm.RoleUser,
		Content: "SYSTEM: no valid verdict JSON received; engine auto-rejected and cleaned up all fusion worktrees.\n" +
			outcome + "\nInform the user that the fusion attempt was discarded.",
	})
}

// verdictRequestText 裁决请求注入文本。
func verdictRequestText() string {
	return `FUSION VERDICT REQUIRED
Act as the chief architect: strictly review the reports and diffs from all competing agents above.
Now reply with ONLY a single JSON object (no prose, no markdown fence):
{"verdict": "adopt" | "redo" | "reject", "model": "<model name, required for adopt>", "reason": "<one-paragraph justification>"}
- adopt: merge that model's branch into the current branch (engine will do the merge + cleanup).
- redo: discard all sub-agent work; you will re-implement the task yourself in the main worktree (engine cleans up).
- reject: all proposals unusable; engine cleans up and the user is informed of the failure.`
}

// Verdict 裁决结构（导出供解析）。
type Verdict = fusion.Verdict

// extractVerdict 从助手文本中提取裁决 JSON。
func extractVerdict(text string) (fusion.Verdict, bool) {
	// 1) 优先解析 ```json ... ``` 围栏块
	for _, block := range fencedJSONBlocks(text) {
		if v, ok := parseVerdictObject(block); ok && validVerdict(v) {
			return v, true
		}
	}
	// 2) 扫描裸 JSON 对象
	for _, obj := range balancedJSONObjects(text) {
		if v, ok := parseVerdictObject(obj); ok && validVerdict(v) {
			return v, true
		}
	}
	return fusion.Verdict{}, false
}

// parseVerdictObject 宽容解析：reason 允许是字符串或任意 JSON 值。
func parseVerdictObject(s string) (fusion.Verdict, bool) {
	var m map[string]any
	if err := json.Unmarshal([]byte(s), &m); err != nil {
		return fusion.Verdict{}, false
	}
	verdict, _ := m["verdict"].(string)
	model, _ := m["model"].(string)
	if verdict == "" {
		return fusion.Verdict{}, false
	}
	reason := ""
	switch r := m["reason"].(type) {
	case string:
		reason = r
	case nil:
	default:
		if b, err := json.Marshal(r); err == nil {
			reason = string(b)
		}
	}
	return fusion.Verdict{Verdict: verdict, Model: model, Reason: reason}, true
}

func validVerdict(v fusion.Verdict) bool {
	switch v.Verdict {
	case "adopt":
		return v.Model != ""
	case "redo", "reject":
		return true
	default:
		return false
	}
}

// fencedJSONBlocks 提取 ```json 围栏内容。
func fencedJSONBlocks(text string) []string {
	var blocks []string
	lines := strings.Split(text, "\n")
	var cur []string
	in := false
	for _, ln := range lines {
		t := strings.TrimSpace(ln)
		if !in && (t == "```json" || t == "``` JSON") {
			in = true
			cur = nil
			continue
		}
		if in && t == "```" {
			in = false
			blocks = append(blocks, strings.Join(cur, "\n"))
			continue
		}
		if in {
			cur = append(cur, ln)
		}
	}
	return blocks
}

// balancedJSONObjects 扫描文本中所有平衡的 {...} 片段。
func balancedJSONObjects(text string) []string {
	var objs []string
	depth := 0
	start := -1
	inStr := false
	esc := false
	for i, r := range text {
		if inStr {
			if esc {
				esc = false
			} else if r == '\\' {
				esc = true
			} else if r == '"' {
				inStr = false
			}
			continue
		}
		switch r {
		case '"':
			inStr = true
		case '{':
			if depth == 0 {
				start = i
			}
			depth++
		case '}':
			if depth > 0 {
				depth--
				if depth == 0 && start >= 0 {
					objs = append(objs, text[start:i+1])
					start = -1
				}
			}
		}
	}
	return objs
}

// trimHistory 滑动窗口：超出预算时丢弃最旧的（工具调用块）。
func (e *Engine) trimHistory() {
	estimate := func() int {
		n := len(e.systemPrompt)
		for _, m := range e.history {
			n += len(m.Content) + 64
			for _, img := range m.Images {
				n += len(img.Data)
			}
		}
		return n
	}
	for estimate() > e.histBudget && len(e.history) > 6 {
		// 找到最旧的“带工具调用的 assistant”及其后续 tool 消息块并整体移除
		cut := -1
		for i := 1; i < len(e.history); i++ {
			if len(e.history[i].ToolCalls) > 0 {
				cut = i
				break
			}
		}
		if cut < 0 {
			// 无工具块可删：丢弃第二条普通消息
			if len(e.history) <= 6 {
				break
			}
			e.history = append(e.history[:2], e.history[3:]...)
			continue
		}
		end := cut + 1
		for end < len(e.history) && e.history[end].Role == llm.RoleTool {
			end++
		}
		e.history = append(e.history[:cut], e.history[end:]...)
	}
}
