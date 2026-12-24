//go:build windows

package bridge

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

func TestSubmitRetriesTransientSharingViolation(t *testing.T) {
	b, err := New(filepath.Join(t.TempDir(), "bridge"), "inst1234")
	if err != nil {
		t.Fatal(err)
	}
	b.Timeout = 2 * time.Second
	ec := 2
	base := Record{V: 1, SessionID: "sess1234", PaneID: "7", Seq: 12, Shell: "bash", CWD: "C:/", Command: "ls ./missing", ExitCode: &ec, Capture: CaptureComplete}

	rec, err := b.Submit(context.Background(), base, func(id string) error {
		resPath := b.resPath(id)
		p16, perr := windows.UTF16PtrFromString(resPath)
		if perr != nil {
			return perr
		}
		h, herr := windows.CreateFile(p16, windows.GENERIC_READ|windows.GENERIC_WRITE, 0, nil, windows.CREATE_NEW, windows.FILE_ATTRIBUTE_NORMAL, 0)
		if herr != nil {
			return herr
		}
		resp := CaptureResponse{RequestID: id, InstanceID: b.InstanceID, PaneID: base.PaneID, SessionID: base.SessionID, Seq: base.Seq, Output: "not found", Capture: CaptureComplete}
		data, _ := json.Marshal(resp)
		written := uint32(0)
		if werr := windows.WriteFile(h, data, &written, nil); werr != nil {
			_ = windows.CloseHandle(h)
			return werr
		}
		go func() {
			time.Sleep(150 * time.Millisecond)
			_ = windows.CloseHandle(h)
		}()
		return nil
	})
	if err != nil || rec.Output != "not found" || rec.Capture != CaptureComplete {
		t.Fatalf("Submit should retry transient sharing violation and return served response: rec=%+v err=%v", rec, err)
	}
}
