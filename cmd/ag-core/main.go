// ag-core 是 AIgentum 的后端引擎：
//   - 独立 CLI 模式（默认）：在标准终端进行人类可读的输入输出；
//   - Pipe 模式（--pipe --link <id>）：通过 stdin/stdout 的 JSON-Line 协议与 ag-cui 通信；
//   - 子代理模式（--scoped）：作为 fusion/subagent 委托的沙箱执行体。
package main

import (
	"bufio"
	"encoding/base64"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"time"

	"aigentum/internal/config"
	"aigentum/internal/cui"
	"aigentum/internal/engine"
	"aigentum/internal/llm"
	"aigentum/internal/protocol"
	"aigentum/internal/status"
	"aigentum/internal/tools"
)

func main() {
	var (
		pipe    bool
		linkID  string
		scoped  bool
		model   string
		cfgPath string
		resume  string
	)
	flag.BoolVar(&pipe, "pipe", false, "run in pipe (JSON-Line protocol) mode")
	flag.StringVar(&linkID, "link", "", "unique link id assigned by ag-cui")
	flag.BoolVar(&scoped, "scoped", false, "run as a sandboxed sub-agent")
	flag.StringVar(&model, "model", "", "override the model from config")
	flag.StringVar(&cfgPath, "config", "", "explicit path to config file")
	flag.StringVar(&resume, "resume", "", "resume a saved session by id (\"latest\" for the most recent one)")
	flag.Parse()

	cwd, err := os.Getwd()
	if err != nil {
		fatal(err)
	}

	var cfg *config.Config
	if cfgPath != "" {
		cfg, err = config.LoadFile(cfgPath)
	} else {
		cfg, cfgPath, err = config.Load(cwd)
	}
	if err != nil {
		fatal(err)
	}
	if err := cfg.Validate(); err != nil {
		fatal(err)
	}
	// 子模型独立配置覆盖：--model 指定名册中的子模型且其配置了
	// endpoint/api_key/context 时生效，否则沿用主配置。
	cfg.ApplyModelOverrides(model)

	// 日志隔离（spec 8.3）：pipe 模式下日志绝不写 stdout，写文件。
	logger := newLogger(pipe, linkID)

	opts := engine.Options{Config: cfg, Model: model, Logger: logger}
	if scoped {
		mode := engine.SubMode(os.Getenv("AIGENTUM_SUB_MODE"))
		if mode != engine.SubModeFusion {
			mode = engine.SubModeSingle
		}
		scope := &tools.Scope{Root: cwd}
		if sf := os.Getenv("AIGENTUM_SCOPE_FILE"); sf != "" {
			if s, err := tools.LoadScope(sf); err == nil {
				scope = s
				logger.Printf("sub-agent mode=%s scope root=%s whitelist=%d commands",
					mode, s.Root, len(s.AllowCommands))
			} else {
				logger.Printf("load scope file %s failed: %v (fallback: cwd sandbox)", sf, err)
			}
		}
		opts.Scope = scope
		opts.SubMode = mode
		opts.MaxTokens = cfg.Fusion.MaxTokensPerAgent
	}

	// 状态文件（可选）：AIGENTUM_STATUS_FILE=<path> 时把任务状态原子落盘，
	// 供外部进程 / 脚本轮询。子代理不启用——父进程会并行派生多个子代理，
	// 共享同一路径只会互相覆盖。
	if p := strings.TrimSpace(os.Getenv("AIGENTUM_STATUS_FILE")); p != "" && !scoped {
		sf, err := status.NewFile(p)
		if err != nil {
			logger.Printf("status file disabled: %v", err)
		} else {
			opts.StateSinks = append(opts.StateSinks, sf)
			logger.Printf("status file: %s", sf.Path())
		}
	}

	if pipe {
		// SSE 流调试日志接入 core 日志文件（与 CUI 的 ag-cui-debug.log 对应，
		// 用于定位"思考增量攒批到达"类问题的归属：API 侧 vs 转发侧）。
		llm.SetDebugLogger(logger.Writer())
		opts.Emitter = pipeEmitter
		eng, err := engine.New(opts)
		if err != nil {
			fatal(err)
		}
		defer eng.Close()
		// 心跳只给主代理：子代理的 stdout 由 fusion 消费，
		// 周期性消息对父进程是无意义的噪音。
		runPipe(eng, cfg, cfgPath, linkID, logger, heartbeatPeriod(scoped))
		return
	}

	// 独立 CLI 模式
	ui := newConsoleUI()
	opts.Emitter = ui.emit
	// 审批人：与主输入循环共享同一个 stdin reader（Run 阻塞期间无并发读取）。
	ui.approver = func(tool, args string) engine.ApprovalDecision {
		return ui.askApproval(tool, args)
	}
	opts.Approver = ui.approver
	eng, err := engine.New(opts)
	if err != nil {
		fatal(err)
	}
	defer eng.Close()
	runStandalone(eng, cfg, cfgPath, logger, ui, resume)
}

func fatal(err error) {
	fmt.Fprintf(os.Stderr, "ag-core: %v\n", err)
	os.Exit(1)
}

// newLogger pipe 模式写临时日志文件；独立模式写 stderr。
func newLogger(pipe bool, linkID string) *log.Logger {
	if !pipe {
		return log.New(os.Stderr, "[ag-core] ", log.LstdFlags)
	}
	name := "core"
	if linkID != "" {
		name = "core-" + linkID
	}
	path := filepath.Join(os.TempDir(), "aigentum-"+name+".log")
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return log.New(io.Discard, "", 0)
	}
	return log.New(f, "[ag-core] ", log.LstdFlags)
}

// ---- pipe 模式 ----

var stdoutWriter = protocol.NewWriter(os.Stdout)

func pipeEmitter(m protocol.Message) { _ = stdoutWriter.Write(m) }

// defaultHeartbeatSec 心跳周期默认值（秒）。
const defaultHeartbeatSec = 5

// heartbeatPeriod 解析心跳周期：AIGENTUM_HEARTBEAT_SEC=0 表示关闭。
//
// 心跳是"意外中断"检测的基础设施：core 被 kill / OOM / 死锁时不会发出
// 任何终局消息，消费方只能靠心跳超时把任务判定为 interrupted。
func heartbeatPeriod(scoped bool) int {
	if scoped {
		return 0 // 子代理的 stdout 由 fusion 解析，不需要心跳
	}
	v := strings.TrimSpace(os.Getenv("AIGENTUM_HEARTBEAT_SEC"))
	if v == "" {
		return defaultHeartbeatSec
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 0 {
		return defaultHeartbeatSec
	}
	return n
}

// heartbeatLoop 周期性写出存活心跳（携带当前状态快照）。
func heartbeatLoop(sec int, eng *engine.Engine, stop <-chan struct{}) {
	ticker := time.NewTicker(time.Duration(sec) * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-stop:
			return
		case <-ticker.C:
			// 携带完整快照：消费方即使漏收了某条 task_state，
			// 也会在下一个心跳窗口内自愈到正确状态。
			_ = stdoutWriter.Write(eng.State().Message(protocol.TypeHeartbeat))
		}
	}
}

func runPipe(eng *engine.Engine, cfg *config.Config, cfgPath, linkID string, logger *log.Logger, hbSec int) {
	// 就绪通告：以状态快照为基底填充会话字段，消费方从第一条消息
	// 就能拿到 state + heartbeat_sec，知道本连接支持状态接口。
	ready := eng.State().Message(protocol.TypeSessionReady)
	ready.LinkID = linkID
	ready.Model = eng.ModelName()
	ready.Content = cfgPath
	ready.ID = eng.SessionID()
	ready.ContextLimit = cfg.Models.ContextWindow
	ready.HeartbeatSec = hbSec
	_ = stdoutWriter.Write(ready)
	// 配置层面的提示（如项目级配置未被信任）放在就绪之后，
	// 否则前端会在 session_ready 之前就印出提示符。
	if cfg.LoadNotice != "" {
		_ = stdoutWriter.Write(protocol.Message{Type: protocol.TypeStatus, Content: cfg.LoadNotice})
	}

	reader := protocol.NewReader(os.Stdin)
	var runMu sync.Mutex
	var runWg sync.WaitGroup

	if hbSec > 0 {
		stop := make(chan struct{})
		defer close(stop)
		go heartbeatLoop(hbSec, eng, stop)
		logger.Printf("heartbeat enabled: %ds", hbSec)
	}

	for m := range reader.Messages() {
		switch m.Type {
		case protocol.TypeUserInput:
			content := m.Content
			images := decodeImages(m.Images)
			runWg.Add(1)
			go func() {
				defer runWg.Done()
				// Agent 循环 panic 兜底：转为 interrupted 状态对外上报，
				// 而不是让进程无声崩溃——那样外部只能看到管道断开，
				// 无从区分"任务完成"与"崩了"。
				defer func() {
					if r := recover(); r != nil {
						logger.Printf("PANIC in turn: %v\n%s", r, debug.Stack())
						eng.MarkInterrupted(fmt.Sprintf("panic in agent loop: %v", r))
						_ = stdoutWriter.Write(protocol.Message{
							Type: protocol.TypeError, IsError: true,
							Content: fmt.Sprintf("internal panic: %v", r),
						})
						_ = stdoutWriter.Write(protocol.Message{Type: protocol.TypeSessionEnd})
					}
				}()
				runMu.Lock()
				defer runMu.Unlock()
				if err := eng.RunWithImages(content, images); err != nil {
					// engine 已发过 TypeError；此处仅补 session_end 让前端恢复输入
					_ = stdoutWriter.Write(protocol.Message{Type: protocol.TypeSessionEnd})
				}
			}()
		case protocol.TypeCancel:
			eng.Cancel()
		case protocol.TypeQueryState:
			// 状态快照拉取：供外部集成或后挂载的消费者对齐当前状态。
			// 同步回复、不经队列，保证读到的是最新的已提交状态。
			_ = stdoutWriter.Write(eng.State().Message(protocol.TypeTaskState))
		case protocol.TypeNewSession:
			// 先取消进行中的回合（若正阻塞在审批等待，取消使其立即返回），
			// 再持锁串行等待回合收尾后重置，避免死锁在 runMu 上。
			eng.Cancel()
			runWg.Add(1)
			go func() {
				defer runWg.Done()
				runMu.Lock()
				defer runMu.Unlock()
				eng.Reset()
				_ = stdoutWriter.Write(protocol.Message{
					Type: protocol.TypeStatus, Content: "new session started",
				})
			}()
		case protocol.TypeUndo, protocol.TypeRedo:
			undo := m.Type == protocol.TypeUndo
			runWg.Add(1)
			go func() {
				defer runWg.Done()
				runMu.Lock()
				defer runMu.Unlock()
				var (
					summary string
					err     error
				)
				if undo {
					summary, err = eng.Undo()
				} else {
					summary, err = eng.Redo()
				}
				if err != nil {
					_ = stdoutWriter.Write(protocol.Message{
						Type: protocol.TypeError, Content: summary + ": " + err.Error(), IsError: true,
					})
				}
				_ = stdoutWriter.Write(protocol.Message{Type: protocol.TypeStatus, Content: summary})
			}()
		case protocol.TypeApprovalResponse:
			eng.ResolveApproval(m.ID, m.Content)
		case protocol.TypeResume:
			id := m.Content
			runWg.Add(1)
			go func() {
				defer runWg.Done()
				runMu.Lock()
				defer runMu.Unlock()
				summary, err := eng.Resume(id)
				if err != nil {
					_ = stdoutWriter.Write(protocol.Message{
						Type: protocol.TypeError, Content: summary + ": " + err.Error(), IsError: true,
					})
					return
				}
				_ = stdoutWriter.Write(protocol.Message{Type: protocol.TypeStatus, Content: summary})
			}()
		case protocol.TypeListSessions:
			runWg.Add(1)
			go func() {
				defer runWg.Done()
				runMu.Lock()
				defer runMu.Unlock()
				_ = stdoutWriter.Write(protocol.Message{Type: protocol.TypeInfo, Content: sessionsText(eng)})
			}()
		case protocol.TypeListSkills:
			runWg.Add(1)
			go func() {
				defer runWg.Done()
				runMu.Lock()
				defer runMu.Unlock()
				_ = stdoutWriter.Write(protocol.Message{Type: protocol.TypeInfo, Content: skillsText(eng)})
			}()
		case protocol.TypeListTodos:
			runWg.Add(1)
			go func() {
				defer runWg.Done()
				runMu.Lock()
				defer runMu.Unlock()
				_ = stdoutWriter.Write(protocol.Message{Type: protocol.TypeInfo, Content: eng.TodoText()})
			}()
		case protocol.TypeInitEnv:
			// 环境检查（/init）：采集本机环境写入持久记忆，返回报告。
			runWg.Add(1)
			go func() {
				defer runWg.Done()
				runMu.Lock()
				defer runMu.Unlock()
				report, err := eng.InitEnv()
				if err != nil {
					_ = stdoutWriter.Write(protocol.Message{
						Type: protocol.TypeError, Content: "init: " + err.Error(), IsError: true,
					})
					return
				}
				_ = stdoutWriter.Write(protocol.Message{Type: protocol.TypeInfo, Content: report})
			}()
		case protocol.TypeShutdown:
			return
		}
	}
	// stdin 已关闭（EOF）：等待进行中的回合完成后再退出，
	// 避免父进程写完任务即关管道导致子代理被截断。
	runWg.Wait()
}

// decodeImages 把协议层 base64 图像附件解码为 llm 图像块（无效项静默丢弃）。
func decodeImages(images []protocol.ImageData) []llm.ImagePart {
	if len(images) == 0 {
		return nil
	}
	out := make([]llm.ImagePart, 0, len(images))
	for _, img := range images {
		data, err := base64.StdEncoding.DecodeString(img.Data)
		if err != nil || len(data) == 0 {
			continue
		}
		mime := img.MIME
		if mime == "" {
			mime = "image/png"
		}
		out = append(out, llm.ImagePart{MIME: mime, Data: data})
	}
	return out
}

// sessionsText 渲染可恢复会话列表（pipe 模式 TypeInfo 载荷）。
func sessionsText(eng *engine.Engine) string {
	infos, err := eng.ListSessions()
	if err != nil {
		return "sessions unavailable: " + err.Error()
	}
	if len(infos) == 0 {
		return "no saved sessions"
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, "saved sessions (current: %s):\n", eng.SessionID())
	for _, in := range infos {
		preview := strings.ReplaceAll(in.Preview, "\n", " ")
		fmt.Fprintf(&sb, "  %s  %s  msgs=%d  %s\n",
			in.ID, in.UpdatedAt.Format("2006-01-02 15:04"), in.Messages, preview)
	}
	return strings.TrimRight(sb.String(), "\n")
}

// skillsText 渲染已发现技能列表（pipe 模式 TypeInfo 载荷）。
func skillsText(eng *engine.Engine) string {
	list := eng.Skills()
	if len(list) == 0 {
		return "no skills discovered (.aigentum/skills/<name>/SKILL.md)"
	}
	var sb strings.Builder
	sb.WriteString("discovered skills:\n")
	for _, sk := range list {
		desc := sk.Description
		if desc == "" {
			desc = "(no description)"
		}
		fmt.Fprintf(&sb, "  %s: %s\n    %s\n", sk.Name, desc, sk.Path)
	}
	return strings.TrimRight(sb.String(), "\n")
}

// ---- 独立 CLI 模式 ----

// consoleUI 人类可读的终端渲染器。
type consoleUI struct {
	w        *bufio.Writer
	in       *bufio.Reader // 共享 stdin reader（主循环与审批提示复用）
	approver engine.ApprovalFunc
}

func newConsoleUI() *consoleUI {
	return &consoleUI{w: bufio.NewWriter(os.Stdout), in: bufio.NewReader(os.Stdin)}
}

func (u *consoleUI) flush() { _ = u.w.Flush() }

// askApproval 终端审批提示：[y]es 允许一次 / [a]lways 本会话放行 / [n]o 拒绝。
func (u *consoleUI) askApproval(tool, args string) engine.ApprovalDecision {
	args = strings.ReplaceAll(args, "\n", " ")
	if len(args) > 120 {
		args = args[:120] + "..."
	}
	cui.Chime(cui.ChimeApproval) // 提示音：等待用户审批
	fmt.Fprintf(u.w, "\n  [approve?] %s %s\n  allow? [y]es / [a]lways / [n]o: ", tool, args)
	u.flush()
	line, err := u.in.ReadString('\n')
	if err != nil {
		return engine.ApprovalDeny
	}
	switch strings.ToLower(strings.TrimSpace(line)) {
	case "y", "yes":
		return engine.ApprovalAllow
	case "a", "always":
		return engine.ApprovalAlways
	default:
		return engine.ApprovalDeny
	}
}

func (u *consoleUI) emit(m protocol.Message) {
	switch m.Type {
	case protocol.TypeAssistantDelta:
		u.w.WriteString(m.Content)
		u.flush()
	case protocol.TypeAssistantMsg:
		u.w.WriteString("\n\n")
		u.flush()
	case protocol.TypeToolCall:
		args := strings.ReplaceAll(m.Arguments, "\n", " ")
		if len(args) > 120 {
			args = args[:120] + "..."
		}
		fmt.Fprintf(u.w, "  [tool] %s %s\n", m.Name, args)
		u.flush()
	case protocol.TypeToolResult:
		if m.IsError {
			first := m.Content
			if i := strings.IndexByte(first, '\n'); i > 0 {
				first = first[:i]
			}
			fmt.Fprintf(u.w, "  [tool!] %s\n", first)
			u.flush()
		}
	case protocol.TypeTodoUpdate:
		fmt.Fprintf(u.w, "  [todo] %s\n", m.Content)
		u.flush()
	case protocol.TypeInfo:
		fmt.Fprintf(u.w, "%s\n", m.Content)
		u.flush()
	case protocol.TypeStatus:
		fmt.Fprintf(u.w, "  ... %s\n", m.Content)
		u.flush()
	case protocol.TypeUsage:
		if m.IsFinal && m.TotalTokens > 0 {
			fmt.Fprintf(u.w, "  · %s · ctx %s\n", speedText(m.Speed), usageText(m.TotalTokens, m.ContextLimit))
			u.flush()
		}
	case protocol.TypeSessionEnd:
		cui.Chime(cui.ChimeDone) // 提示音：回合完成
	case protocol.TypeTaskState:
		// 独立模式只打印"非正常完成"的终结态：done 每轮都有，打印是噪音；
		// cancelled / failed / interrupted 才是人（或包装脚本）需要看到的。
		if st := protocol.TaskStateOf(m); st.State.Terminal() && !st.State.Succeeded() {
			line := fmt.Sprintf("  [state] %s", st.State)
			if st.Detail != "" {
				line += " " + st.Detail
			}
			fmt.Fprintln(u.w, line)
			u.flush()
		}
	case protocol.TypeError:
		fmt.Fprintf(u.w, "  [error] %s\n", m.Content)
		u.flush()
	}
}

// speedText 格式化输出速度。
func speedText(speed float64) string {
	if speed < 0.05 {
		return "-- tok/s"
	}
	return fmt.Sprintf("%.1f tok/s", speed)
}

// usageText 格式化上下文占用，如 "41.3k/265k (16%)"。
func usageText(used, limit int) string {
	s := fmtTok(used)
	if limit > 0 {
		s += "/" + fmtTok(limit) + fmt.Sprintf(" (%.0f%%)", float64(used)/float64(limit)*100)
	}
	return s
}

// fmtTok 格式化 token 数：整千显示为整数 k，否则保留一位小数。
func fmtTok(n int) string {
	if n >= 1000 {
		if n%1000 == 0 {
			return fmt.Sprintf("%dk", n/1000)
		}
		return fmt.Sprintf("%.1fk", float64(n)/1000)
	}
	return fmt.Sprintf("%d", n)
}

func runStandalone(eng *engine.Engine, cfg *config.Config, cfgPath string, logger *log.Logger, ui *consoleUI, resumeID string) {
	fmt.Printf("AIgentum core (standalone mode)\n  model : %s\n  config: %s\n  commands: /new (new session) | /resume [id] /sessions (restore/list sessions) | /skills | /todo | /init (env check into memory) | /undo /redo | /bye /exit (quit)\n\n",
		cfg.Models.Primary, cfgPath)
	if cfg.LoadNotice != "" {
		fmt.Fprintf(os.Stderr, "%s\n\n", cfg.LoadNotice)
	}
	if resumeID != "" {
		if resumeID == "latest" {
			resumeID = ""
		}
		printTurnResult(eng.Resume(resumeID))
	}
	for {
		fmt.Print("you> ")
		line, err := ui.in.ReadString('\n')
		if err != nil {
			break
		}
		input := strings.TrimSpace(line)
		if input == "" {
			continue
		}
		switch {
		case input == "/exit" || input == "/quit" || input == "/bye":
			return
		case input == "/new":
			eng.Reset()
			fmt.Println("-- new session started --")
			continue
		case input == "/undo":
			printTurnResult(eng.Undo())
			continue
		case input == "/redo":
			printTurnResult(eng.Redo())
			continue
		case input == "/sessions":
			fmt.Println(sessionsText(eng))
			continue
		case input == "/skills":
			fmt.Println(skillsText(eng))
			continue
		case input == "/todo":
			fmt.Println(eng.TodoText())
			continue
		case input == "/init":
			printTurnResult(eng.InitEnv())
			continue
		case input == "/resume" || strings.HasPrefix(input, "/resume "):
			id := strings.TrimSpace(strings.TrimPrefix(input, "/resume"))
			printTurnResult(eng.Resume(id))
			continue
		}
		if err := eng.Run(input); err != nil {
			logger.Printf("turn error: %v", err)
		}
	}
}

// printTurnResult 打印 /undo /redo /resume 的执行结果。
func printTurnResult(summary string, err error) {
	if err != nil {
		fmt.Printf("-- %s: %v --\n", summary, err)
		return
	}
	fmt.Printf("-- %s --\n", summary)
}
