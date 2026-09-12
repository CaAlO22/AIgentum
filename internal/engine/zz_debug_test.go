package engine

import (
	"testing"
	"time"

	"aigentum/internal/protocol"
)

func TestDebugDispatch(t *testing.T) {
	tr := NewTracker(nil, nil, "")
	defer tr.Close()
	s := &memSink{}
	tr.AddSink(s)
	time.Sleep(200 * time.Millisecond)
	t.Logf("started=%d got=%v dropped=%d", s.startCount(), s.states(), tr.Dropped())
	t.Logf("snapshot=%+v", tr.Snapshot())
	_ = protocol.StateIdle
}
