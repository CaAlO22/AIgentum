package bridge

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestSubmitRetriesPartialJSONUntilComplete(t *testing.T) {
	b, err := New(filepath.Join(t.TempDir(), "bridge"), "inst1234")
	if err != nil {
		t.Fatal(err)
	}
	b.Timeout = 2 * time.Second
	base := Record{V: 1, SessionID: "sess1234", PaneID: "7", Seq: 12, Shell: "bash", CWD: "/tmp", Command: "pwd", Capture: CaptureComplete}

	rec, err := b.Submit(context.Background(), base, func(id string) error {
		resPath := b.resPath(id)
		if werr := os.WriteFile(resPath, []byte(`{"request_id":"`), 0o600); werr != nil {
			return werr
		}
		go func() {
			time.Sleep(120 * time.Millisecond)
			resp := CaptureResponse{RequestID: id, InstanceID: b.InstanceID, PaneID: base.PaneID, SessionID: base.SessionID, Seq: base.Seq, Output: "done", Capture: CaptureComplete}
			data, _ := json.Marshal(resp)
			tmp := filepath.Join(b.Dir, "tmp_retry_"+id+".json")
			_ = os.WriteFile(tmp, data, 0o600)
			_ = os.Rename(tmp, resPath)
		}()
		return nil
	})
	if err != nil || rec.Output != "done" {
		t.Fatalf("Submit should retry partial JSON response: rec=%+v err=%v", rec, err)
	}
}
