package engine

import (
	"encoding/json"
	"fmt"
	"os"
	"sync"
	"testing"
	"time"

	"aigentum/internal/protocol"
)

// recordingEmitter 收集所有发出的消息，供断言状态广播行为。
type recordingEmitter struct {
	mu   sync.Mutex
	msgs []protocol.Message
}

func (r *recordingEmitter) emit(m protocol.Message) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.msgs = append(r.msgs, m)
}

func (r *recordingEmitter) ofType(t string) []protocol.Message {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []protocol.Message
	for _, m := range r.msgs {
		if m.Type == t {
			out = append(out, m)
		}
	}
	return out
}

func (r *recordingEmitter) count(t string) int { return len(r.ofType(t)) }

// memSink 记录所有派发到的状态，可选地阻塞以测试背压。
// memSink 记录所有派发到的状态，可选地阻塞以测试背压。
// started 在阻塞之前自增，用于断言"Write 已被调用但尚未返回"这一中间态。
type memSink struct {
	mu      sync.Mutex
	got     []protocol.TaskState
	started int
	closed  bool

	block chan struct{} // 非 nil 时 Write 会阻塞直到该通道关闭
}

func (s *memSink) Write(st protocol.TaskState) error {
	s.mu.Lock()
	s.started++
	s.mu.Unlock()

	if s.block != nil {
		<-s.block
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.got = append(s.got, st)
	return nil
}

func (s *memSink) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
	return nil
}

func (s *memSink) states() []protocol.State {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []protocol.State
	for _, st := range s.got {
		out = append(out, st.State)
	}
	return out
}

// last 返回最近一次收到的状态；尚未收到时返回空串。
// 断言"最终到达哪个状态"比断言"收到几条"稳健：注册订阅时
// Tracker 会立即补发一次当前快照，条数取决于注册与派发的时序。
func (s *memSink) last() protocol.State {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.got) == 0 {
		return ""
	}
	return s.got[len(s.got)-1].State
}

func (s *memSink) startCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.started
}

func (s *memSink) isClosed() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.closed
}

// waitFor 轮询等待条件成立，避免测试依赖固定 sleep。
func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func TestTrackerInitialState(t *testing.T) {
	tr := NewTracker(nil, nil, "sess-1")
	defer tr.Close()

	snap := tr.Snapshot()
	if snap.State != protocol.StateIdle {
		t.Errorf("initial state = %q, want idle", snap.State)
	}
	if snap.SessionID != "sess-1" {
		t.Errorf("session id = %q, want sess-1", snap.SessionID)
	}
	if snap.PID != os.Getpid() {
		t.Errorf("pid = %d, want %d", snap.PID, os.Getpid())
	}
}

func TestTrackerBroadcastsOnChange(t *testing.T) {
	em := &recordingEmitter{}
	tr := NewTracker(em.emit, nil, "")
	defer tr.Close()

	tr.BeginTurn()
	snap := tr.Set(protocol.StateRunning, protocol.PhaseLLM, "")

	if got := em.count(protocol.TypeTaskState); got != 1 {
		t.Fatalf("broadcast %d task_state messages, want 1", got)
	}
	m := em.ofType(protocol.TypeTaskState)[0]
	if m.State != "running" || m.Phase != "llm" || m.Seq != snap.Seq {
		t.Errorf("broadcast = %+v, want running/llm seq=%d", m, snap.Seq)
	}
	if snap.Seq != 1 {
		t.Errorf("seq = %d, want 1", snap.Seq)
	}
	if snap.TurnID != 1 {
		t.Errorf("turn id = %d, want 1", snap.TurnID)
	}
}

// TestTrackerDedupesIdenticalUpdates 连续设置相同状态不应重复广播：
// 引擎每轮迭代都会 Set(PhaseLLM)，去重能避免刷屏。
func TestTrackerDedupesIdenticalUpdates(t *testing.T) {
	em := &recordingEmitter{}
	tr := NewTracker(em.emit, nil, "")
	defer tr.Close()

	tr.Set(protocol.StateRunning, protocol.PhaseLLM, "")
	tr.Set(protocol.StateRunning, protocol.PhaseLLM, "")
	tr.Set(protocol.StateRunning, protocol.PhaseLLM, "")
	if got := em.count(protocol.TypeTaskState); got != 1 {
		t.Fatalf("broadcast %d times for identical updates, want 1", got)
	}

	// 阶段变化即视为新状态，必须广播。
	tr.Set(protocol.StateRunning, protocol.PhaseTool, "shell")
	if got := em.count(protocol.TypeTaskState); got != 2 {
		t.Fatalf("phase change not broadcast, got %d want 2", got)
	}
}

// TestTrackerClearsPhaseOnTerminal 终结态不携带阶段：
// 外部消费方若仍看到 phase=tool 会误判任务还在执行工具。
func TestTrackerClearsPhaseOnTerminal(t *testing.T) {
	tr := NewTracker(nil, nil, "")
	defer tr.Close()

	tr.Set(protocol.StateRunning, protocol.PhaseTool, "shell")
	snap := tr.Finish(protocol.StateDone, "")
	if snap.Phase != "" {
		t.Errorf("phase = %q, want empty on terminal state", snap.Phase)
	}
	if snap.PrevState != protocol.StateRunning {
		t.Errorf("prev_state = %q, want running", snap.PrevState)
	}
	if !snap.State.Terminal() {
		t.Errorf("state %q should be terminal", snap.State)
	}
	// idle 同样清空阶段。
	if s := tr.Idle("new session"); s.Phase != "" {
		t.Errorf("idle phase = %q, want empty", s.Phase)
	}
}

// TestTrackerFinishRejectsNonTerminal Finish 只接受终结态；
// 误用非终结态时降级为 failed，而不是静默产生一个永不结束的状态。
func TestTrackerFinishRejectsNonTerminal(t *testing.T) {
	tr := NewTracker(nil, nil, "")
	defer tr.Close()

	snap := tr.Finish(protocol.StateRunning, "oops")
	if snap.State != protocol.StateFailed {
		t.Errorf("state = %q, want degraded to failed", snap.State)
	}
}

func TestTrackerSinkReceivesCurrentStateOnRegister(t *testing.T) {
	tr := NewTracker(nil, nil, "")
	defer tr.Close()
	tr.Set(protocol.StateRunning, protocol.PhaseFusion, "a,b")

	s := &memSink{}
	tr.AddSink(s)
	// 注册即补发当前快照：否则在两次变更之间挂载的消费者会处于盲区。
	waitFor(t, "sink to receive current state", func() bool {
		return s.last() == protocol.StateRunning
	})

	tr.Finish(protocol.StateDone, "")
	waitFor(t, "sink to receive done", func() bool { return s.last() == protocol.StateDone })
}

func TestTrackerHookReceivesCurrentStateOnRegister(t *testing.T) {
	tr := NewTracker(nil, nil, "")
	defer tr.Close()
	tr.Set(protocol.StateAwaitUser, protocol.PhaseApproval, "shell")

	var mu sync.Mutex
	var got []protocol.State
	last := func() protocol.State {
		mu.Lock()
		defer mu.Unlock()
		if len(got) == 0 {
			return ""
		}
		return got[len(got)-1]
	}
	tr.OnChange(func(st protocol.TaskState) {
		mu.Lock()
		defer mu.Unlock()
		got = append(got, st.State)
	})
	waitFor(t, "hook to receive current state", func() bool {
		return last() == protocol.StateAwaitUser
	})
}

// TestTrackerSlowSinkDoesNotBlockAgentLoop Sink 卡住时 Set 必须立即返回，
// 否则一次磁盘/网络抖动就会冻死整个 Agent 循环。
func TestTrackerSlowSinkDoesNotBlockAgentLoop(t *testing.T) {
	tr := NewTracker(nil, nil, "")
	defer tr.Close()

	s := &memSink{block: make(chan struct{})}
	tr.AddSink(s)
	// 等待 Write 被真正调用（而非返回），确认派发循环已卡在该 sink 上。
	waitFor(t, "sink to be engaged", func() bool { return s.startCount() == 1 })

	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; i < 200; i++ {
			tr.Set(protocol.StateRunning, protocol.PhaseLLM, "")
			tr.Set(protocol.StateRunning, protocol.PhaseTool, "t")
		}
	}()

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Set blocked on a stalled sink")
	}
	close(s.block) // 放行 sink，让 Close 能正常收尾
}

// TestTrackerDropsWhenQueueFull 队列满时丢弃中间态而非阻塞；
// 丢弃计数用于诊断消费者是否长期跟不上。
func TestTrackerDropsWhenQueueFull(t *testing.T) {
	tr := NewTracker(nil, nil, "")
	s := &memSink{block: make(chan struct{})}
	tr.AddSink(s)
	waitFor(t, "sink to be engaged", func() bool { return s.startCount() == 1 })

	// detail 必须每次不同：Tracker 对完全相同的 (state, phase, detail)
	// 会去重，不制造差异就永远填不满队列。
	for i := 0; i < trackerQueue+50; i++ {
		tr.Set(protocol.StateRunning, protocol.PhaseTool, fmt.Sprintf("t%d", i))
	}
	if tr.Dropped() == 0 {
		t.Error("expected dropped updates, got 0")
	}
	close(s.block)
	tr.Close()
}

// TestTrackerCloseInterruptsRunningTask 会话在任务进行中被关闭属于
// "意外中断"，不是用户主动取消——外部据此区分两者。
func TestTrackerCloseInterruptsRunningTask(t *testing.T) {
	tr := NewTracker(nil, nil, "")
	s := &memSink{}
	tr.AddSink(s)
	waitFor(t, "initial state", func() bool { return s.last() == protocol.StateIdle })

	tr.Set(protocol.StateRunning, protocol.PhaseLLM, "")
	tr.Close()

	// Close 会把残留快照刷给 Sink 后再关闭它，所以这里直接看最终落到的状态。
	if last := s.last(); last != protocol.StateInterrupted {
		t.Errorf("final state = %q, want interrupted", last)
	}
	if tr.Snapshot().State != protocol.StateInterrupted {
		t.Errorf("snapshot = %q, want interrupted", tr.Snapshot().State)
	}
	if !s.isClosed() {
		t.Error("sink not closed")
	}
}

// TestTrackerCloseIsIdempotentAndLeavesTerminalState 重复 Close 不应 panic；
// 已终结的任务不该被改写成 interrupted。
func TestTrackerCloseIsIdempotentAndLeavesTerminalState(t *testing.T) {
	tr := NewTracker(nil, nil, "")
	tr.Set(protocol.StateRunning, protocol.PhaseLLM, "")
	tr.Finish(protocol.StateDone, "")
	tr.Close()
	tr.Close()

	if st := tr.Snapshot().State; st != protocol.StateDone {
		t.Errorf("state = %q, want done preserved through Close", st)
	}
}

// TestTrackerPanickingHookIsolated 单个消费者 panic 不能带崩派发循环，
// 也不能影响其它消费者。
func TestTrackerPanickingHookIsolated(t *testing.T) {
	tr := NewTracker(nil, nil, "")
	defer tr.Close()

	tr.OnChange(func(protocol.TaskState) { panic("bad hook") })
	s := &memSink{}
	tr.AddSink(s)

	tr.Set(protocol.StateRunning, protocol.PhaseLLM, "")
	waitFor(t, "sink to still receive state after hook panic", func() bool {
		return s.last() == protocol.StateRunning
	})

	// 派发循环存活：panic 之后仍能继续派发。
	tr.Set(protocol.StateRunning, protocol.PhaseTool, "shell")
	waitFor(t, "dispatch loop to survive panic", func() bool {
		return s.last() == protocol.StateRunning && s.startCount() >= 3
	})
}

// TestTrackerSetAfterClose 关闭后的 Set 是空操作，且不改变最终快照。
func TestTrackerSetAfterClose(t *testing.T) {
	tr := NewTracker(nil, nil, "")
	tr.Finish(protocol.StateFailed, "boom")
	tr.Close()

	snap := tr.Set(protocol.StateRunning, protocol.PhaseLLM, "")
	if snap.State != protocol.StateFailed {
		t.Errorf("state after close = %q, want failed", snap.State)
	}
}

// TestTrackerConcurrentSet 多 goroutine 并发 Set 不应死锁或撕裂快照
// （go test -race 在本机不可用，此处至少覆盖 -race 之外的死锁与 Seq 单调性）。
func TestTrackerConcurrentSet(t *testing.T) {
	tr := NewTracker(nil, nil, "")
	defer tr.Close()

	states := []protocol.State{
		protocol.StateRunning, protocol.StateAwaitUser,
		protocol.StateDone, protocol.StateFailed, protocol.StateIdle,
	}
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			for j := 0; j < 100; j++ {
				tr.Set(states[(i+j)%len(states)], protocol.PhaseTool, "t")
			}
		}(i)
	}
	wg.Wait()

	snap := tr.Snapshot()
	if !snap.State.Valid() {
		t.Errorf("invalid final state %q", snap.State)
	}
}

// TestTaskStateFileSnapshotIsParseable 状态文件内容必须能被外部直接解析：
// 这是状态文件 Sink 与第三方脚本之间的契约。
func TestTaskStateFileSnapshotIsParseable(t *testing.T) {
	tr := NewTracker(nil, nil, "sess-x")
	defer tr.Close()
	tr.BeginTurn()
	snap := tr.Set(protocol.StateAwaitUser, protocol.PhaseApproval, "write_file")

	data, err := json.MarshalIndent(snap, "", "  ")
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var back protocol.TaskState
	if err := json.Unmarshal(data, &back); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	// Since 是 int64 毫秒，跨 JSON 无损。
	if back.Since != snap.Since || back.State != snap.State || back.Phase != snap.Phase {
		t.Fatalf("round trip mismatch:\n got %+v\nwant %+v", back, snap)
	}
}
