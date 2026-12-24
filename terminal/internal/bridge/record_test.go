package bridge

import (
	"runtime"
	"strings"
	"testing"
)

func TestFormatContextSameDirectoryAndExitStates(t *testing.T) {
	dir := t.TempDir()
	rc := 1
	r := Record{
		V: 1, SessionID: "sess1234", PaneID: "3", Seq: 2,
		Shell: "bash", CWD: dir, Command: "ls missing", ExitCode: &rc,
		Output: "missing line", Capture: CaptureComplete,
	}
	ctx := FormatContext(r, dir, 16384)
	if strings.Contains(ctx, "当前目录已变为") {
		t.Fatalf("same directory marked as changed: %s", ctx)
	}
	if !strings.Contains(ctx, "退出状态: 1") || !strings.Contains(ctx, "missing line") {
		t.Fatalf("context missing fields: %s", ctx)
	}
	// Equivalent slash form must not be reported as changed.
	slash := strings.ReplaceAll(dir, `\`, `/`)
	if slash != dir {
		if ctx2 := FormatContext(r, slash, 16384); strings.Contains(ctx2, "当前目录已变为") {
			t.Fatalf("equivalent path marked as changed: %s", ctx2)
		}
	}
	if runtime.GOOS == "windows" {
		upper := strings.ToUpper(dir[:1]) + dir[1:]
		if ctx3 := FormatContext(r, strings.ToUpper(upper), 16384); strings.Contains(ctx3, "当前目录已变为") {
			t.Fatalf("case variant on windows marked as changed: %s", ctx3)
		}
	}

	r.ExitCode = nil
	ctxNull := FormatContext(r, t.TempDir(), 16384)
	if !strings.Contains(ctxNull, "退出状态: unknown") || !strings.Contains(ctxNull, "当前目录已变为") {
		t.Fatalf("null exit or changed cwd not reflected: %s", ctxNull)
	}
}
