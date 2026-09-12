package protocol

import (
	"bytes"
	"encoding/json"
	"testing"
)

func TestStateClassification(t *testing.T) {
	terminal := []State{StateDone, StateCancelled, StateFailed, StateInterrupted}
	for _, s := range terminal {
		if !s.Terminal() {
			t.Errorf("%q should be terminal", s)
		}
		if s.Succeeded() != (s == StateDone) {
			t.Errorf("%q Succeeded() = %v", s, s.Succeeded())
		}
	}
	nonTerminal := []State{StateIdle, StateRunning, StateAwaitUser}
	for _, s := range nonTerminal {
		if s.Terminal() {
			t.Errorf("%q should not be terminal", s)
		}
	}
	// 只有 awaiting_user 表示"卡住等人类"，其余状态都不该被判定为阻塞。
	for _, s := range terminal {
		if s.Blocks() {
			t.Errorf("%q should not block", s)
		}
	}
	if !StateAwaitUser.Blocks() {
		t.Error("awaiting_user should block")
	}
}

func TestStateValid(t *testing.T) {
	known := []string{
		"idle", "running", "awaiting_user",
		"done", "cancelled", "failed", "interrupted",
	}
	for _, s := range known {
		if !State(s).Valid() {
			t.Errorf("%q should be valid", s)
		}
	}
	for _, s := range []string{"", "RUNNING", "thinking", "pending"} {
		if State(s).Valid() {
			t.Errorf("%q should be invalid", s)
		}
	}
}

func TestTaskStateMessageRoundTrip(t *testing.T) {
	in := TaskState{
		State:     StateRunning,
		PrevState: StateAwaitUser,
		Phase:     PhaseTool,
		Detail:    "write_file",
		Seq:       7,
		TurnID:    3,
		Since:     1700000000123,
		SessionID: "sess-abc",
		PID:       4242,
	}
	m := in.Message(TypeTaskState)
	if m.Type != TypeTaskState {
		t.Fatalf("type = %q, want %q", m.Type, TypeTaskState)
	}
	got := TaskStateOf(m)
	if got != in {
		t.Fatalf("round trip mismatch:\n got %+v\nwant %+v", got, in)
	}
}

// TestTaskStateJSON 状态文件与 HTTP 端点都直接序列化 TaskState，
// 字段名与 omitempty 行为是外部消费方的契约，不能随意改。
func TestTaskStateJSON(t *testing.T) {
	data, err := json.Marshal(TaskState{State: StateDone, Seq: 2})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var m map[string]any
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	// state 与 seq 必须始终出现；空值字段不应出现。
	for _, k := range []string{"state", "seq"} {
		if _, ok := m[k]; !ok {
			t.Errorf("missing required field %q in %s", k, data)
		}
	}
	for _, k := range []string{"phase", "detail", "prev_state", "session_id", "pid"} {
		if _, ok := m[k]; ok {
			t.Errorf("empty field %q should be omitted in %s", k, data)
		}
	}
	if m["state"] != "done" {
		t.Errorf("state = %v, want done", m["state"])
	}
}

// TestTaskStateOnTheWire 状态消息经 JSON-Line 管道传输后仍可还原，
// 这是前端与外部集成消费状态的唯一路径。
func TestTaskStateOnTheWire(t *testing.T) {
	var buf bytes.Buffer
	w := NewWriter(&buf)
	want := TaskState{State: StateAwaitUser, Phase: PhaseApproval, Detail: "shell", Seq: 5, TurnID: 1}
	if err := w.Write(want.Message(TypeTaskState)); err != nil {
		t.Fatalf("write: %v", err)
	}
	if err := w.Write(want.Message(TypeHeartbeat)); err != nil {
		t.Fatalf("write: %v", err)
	}

	var got []TaskState
	for m := range NewReader(&buf).Messages() {
		got = append(got, TaskStateOf(m))
	}
	if len(got) != 2 {
		t.Fatalf("got %d messages, want 2", len(got))
	}
	for i, g := range got {
		if g.State != want.State || g.Phase != want.Phase || g.Detail != want.Detail || g.Seq != want.Seq {
			t.Fatalf("msg[%d] = %+v, want %+v", i, g, want)
		}
	}
}
