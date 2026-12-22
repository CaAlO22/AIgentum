// 本文件实现引擎侧的任务状态追踪：维护当前状态、向协议层广播变更、
// 并把变更异步派发给外部消费者（订阅回调 / Sink）。
//
// 设计约束（重要）：
//  1. 广播 task_state 走同步路径——Emitter 自带互斥锁且只写管道，
//     同步才能保证 task_state 与 tool_call / assistant_delta 等事件同序；
//  2. 派发给 hook / Sink 走异步路径——Sink 可能是磁盘或网络 I/O，
//     绝不能阻塞 Agent 主循环。队列满时丢弃中间态（状态是"最新值语义"，
//     消费者关心的是当前状态而非每一个过渡），并计数以便排查。
package engine

import (
	"io"
	"log"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"aigentum/internal/protocol"
)

// StateSink 是任务状态的对外消费者（状态文件 / HTTP / webhook 等）的接口。
//
// 实现必须满足：
//   - Write 由 Tracker 的后台 goroutine 串行调用，无需自带并发保护；
//   - Write 应尽量快：它虽不会阻塞 Agent 循环，但会阻塞同队列后续状态；
//   - Close 在引擎关闭时调用一次，用于flush与资源释放。
type StateSink interface {
	Write(protocol.TaskState) error
	Close() error
}

// trackerQueue 是状态派发队列容量。满则丢弃最旧之外的更新（见 Set）。
const trackerQueue = 128

// Tracker 维护引擎的当前任务状态，并在变更时广播/派发。
type Tracker struct {
	emit   Emitter
	logger *log.Logger

	// mu 保护 cur / sinks / hooks / closed。
	// queue 与 turnSeq 自带同步，不在 mu 保护范围内，
	// 且不得在持锁时做 I/O 或调用外部回调（避免死锁）。
	mu     sync.Mutex
	cur    protocol.TaskState
	sinks  []StateSink
	hooks  []func(protocol.TaskState)
	closed bool

	queue   chan protocol.TaskState
	stop    chan struct{}
	done    chan struct{}
	dropped atomic.Int64
	turnSeq atomic.Int64
}

// NewTracker 创建追踪器并启动后台派发 goroutine。初始状态为 idle。
// emit / logger 为 nil 时使用空实现。
func NewTracker(emit Emitter, logger *log.Logger, sessionID string) *Tracker {
	if emit == nil {
		emit = func(protocol.Message) {}
	}
	if logger == nil {
		logger = log.New(io.Discard, "", 0)
	}
	t := &Tracker{
		emit:   emit,
		logger: logger,
		cur: protocol.TaskState{
			State:     protocol.StateIdle,
			Since:     time.Now().UnixMilli(),
			SessionID: sessionID,
			PID:       os.Getpid(),
		},
		queue: make(chan protocol.TaskState, trackerQueue),
		stop:  make(chan struct{}),
		done:  make(chan struct{}),
	}
	go t.dispatchLoop()
	return t
}

// Set 迁移到新状态并返回变更后的快照。
// state + phase + detail 三者全等时不重复广播（避免高频噪音，
// 例如连续多轮 PhaseLLM）。
func (t *Tracker) Set(state protocol.State, phase protocol.Phase, detail string) protocol.TaskState {
	snap, changed := t.apply(state, phase, detail, false)
	if changed {
		t.publish(snap)
	}
	return snap
}

// apply 在锁内完成状态归一化与迁移，返回快照与"是否真的发生了变更"。
//
// force=true 绕过 closed 早退，仅供 Close 在关闭前落入终结态使用：
// 若走 Set 路径，Close 已置 closed 会让这次迁移静默失效。
func (t *Tracker) apply(state protocol.State, phase protocol.Phase, detail string, force bool) (protocol.TaskState, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed && !force {
		return t.cur, false
	}
	// 阶段只对进行中的任务有意义：终结态与 idle 一律清空。
	// 先归一化再比对，避免"内容相同但表示不同"导致的重复广播。
	if state.Terminal() || state == protocol.StateIdle {
		phase = ""
	}
	if t.cur.State == state && t.cur.Phase == phase && t.cur.Detail == detail {
		return t.cur, false
	}
	next := t.cur
	next.PrevState = t.cur.State
	next.State = state
	next.Phase = phase
	next.Detail = detail
	next.Seq = t.cur.Seq + 1
	next.Since = time.Now().UnixMilli()
	t.cur = next
	return next, true
}

// publish 广播一次状态变更：同步发协议消息（与工具/文本事件保序），
// 异步派发给 hook 与 Sink（不阻塞 Agent 循环）。
func (t *Tracker) publish(snap protocol.TaskState) {
	t.emit(snap.Message(protocol.TypeTaskState))
	t.enqueue(snap)
}

// Idle 迁移到空闲态（/new、/resume 之后）。
func (t *Tracker) Idle(detail string) protocol.TaskState {
	return t.Set(protocol.StateIdle, "", detail)
}

// Finish 迁移到终结态（done / cancelled / failed / interrupted）。
// detail 为可选的人类可读原因（错误文本、中断来源等）。
func (t *Tracker) Finish(state protocol.State, detail string) protocol.TaskState {
	if !state.Terminal() {
		// 编程错误：Finish 只接受终结态。降级为 failed 并记日志，
		// 不 panic——状态上报不该让 Agent 循环挂掉。
		t.logger.Printf("state: Finish called with non-terminal state %q, degraded to failed", state)
		state = protocol.StateFailed
	}
	return t.Set(state, "", detail)
}

// BeginTurn 开启新回合，返回从 1 开始递增的回合号。
func (t *Tracker) BeginTurn() int64 {
	id := t.turnSeq.Add(1)
	t.mu.Lock()
	t.cur.TurnID = id
	t.mu.Unlock()
	return id
}

// SetSession 更新快照中的会话 ID（/new、/resume 之后调用）。
// 只改数据不广播——会话切换本身会伴随一次 Idle 迁移。
func (t *Tracker) SetSession(id string) {
	t.mu.Lock()
	t.cur.SessionID = id
	t.mu.Unlock()
}

// Snapshot 返回当前状态快照（供 query_state 与心跳使用）。
func (t *Tracker) Snapshot() protocol.TaskState {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.cur
}

// OnChange 注册状态变更订阅回调。回调由后台 goroutine 串行调用，
// 必须非阻塞且不得反向调用 Tracker（否则死锁）。
func (t *Tracker) OnChange(hook func(protocol.TaskState)) {
	if hook == nil {
		return
	}
	t.mu.Lock()
	t.hooks = append(t.hooks, hook)
	cur := t.cur
	t.mu.Unlock()
	// 新订阅者立即收到当前状态：否则在两次变更之间挂载的消费者
	// 会一直处于"不知道现在什么状态"的盲区。
	t.enqueue(cur)
}

// AddSink 注册状态消费者；注册时立即推送当前状态。
func (t *Tracker) AddSink(s StateSink) {
	if s == nil {
		return
	}
	t.mu.Lock()
	t.sinks = append(t.sinks, s)
	cur := t.cur
	t.mu.Unlock()
	t.enqueue(cur)
}

// Dropped 返回因队列满而丢弃的状态数（仅用于诊断）。
func (t *Tracker) Dropped() int64 { return t.dropped.Load() }

// Close 关闭追踪器：若仍处于非终结态，先迁移到 interrupted
// （会话在任务进行中被关闭，不是用户主动取消），
// 再刷出残留快照并关闭所有 Sink。可重复调用。
func (t *Tracker) Close() {
	t.mu.Lock()
	if t.closed {
		t.mu.Unlock()
		return
	}
	// 关闭前先落到终结态：任务仍在进行时被关闭属于"意外中断",
	// 而非用户主动取消。这一步必须先于置 closed 完成——走 Set 路径
	// 会被"关闭后早退"拦掉，导致自动中断静默失效。
	needInterrupt := !t.cur.State.Terminal() && t.cur.State != protocol.StateIdle
	t.mu.Unlock()

	if needInterrupt {
		if snap, changed := t.apply(protocol.StateInterrupted, "",
			"session closed while a task was in progress", true); changed {
			t.publish(snap)
		}
	}

	t.mu.Lock()
	if t.closed {
		// 并发 Close：另一路已经完成收尾。
		t.mu.Unlock()
		return
	}
	t.closed = true
	t.mu.Unlock()

	close(t.stop)
	<-t.done

	// 刷出队列残留：close(stop) 与待处理消息同时就绪时 select 随机选，
	// 派发循环可能先退出，故此处同步补发，确保最终快照一定到达 Sink。
flush:
	for {
		select {
		case ts := <-t.queue:
			t.dispatch(ts)
		default:
			break flush
		}
	}

	t.mu.Lock()
	sinks := append([]StateSink(nil), t.sinks...)
	t.sinks = nil
	t.hooks = nil
	t.mu.Unlock()
	for _, s := range sinks {
		if err := s.Close(); err != nil {
			t.logger.Printf("state: sink %T close failed: %v", s, err)
		}
	}
}

// enqueue 非阻塞入队；队列满时丢弃并计数。
func (t *Tracker) enqueue(ts protocol.TaskState) {
	select {
	case t.queue <- ts:
	default:
		if n := t.dropped.Add(1); n == 1 || n%100 == 0 {
			t.logger.Printf("state: dispatch queue full, %d updates dropped", n)
		}
	}
}

func (t *Tracker) dispatchLoop() {
	defer close(t.done)
	for {
		select {
		case <-t.stop:
			return
		case ts := <-t.queue:
			t.dispatch(ts)
		}
	}
}

// dispatch 串行调用所有 hook 与 Sink。单个消费者 panic 不影响其余。
func (t *Tracker) dispatch(ts protocol.TaskState) {
	t.mu.Lock()
	// 拷贝而非共享底层数组：注册方可能在迭代期间 append 导致扩容。
	hooks := append([]func(protocol.TaskState){}, t.hooks...)
	sinks := append([]StateSink(nil), t.sinks...)
	t.mu.Unlock()

	for _, h := range hooks {
		func() {
			defer func() {
				if r := recover(); r != nil {
					t.logger.Printf("state: hook panicked: %v", r)
				}
			}()
			h(ts)
		}()
	}
	for _, s := range sinks {
		func() {
			defer func() {
				if r := recover(); r != nil {
					t.logger.Printf("state: sink %T panicked: %v", s, r)
				}
			}()
			if err := s.Write(ts); err != nil {
				t.logger.Printf("state: sink %T write failed: %v", s, err)
			}
		}()
	}
}
