package status

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"aigentum/internal/protocol"
)

func TestNewFileRejectsEmptyPath(t *testing.T) {
	if _, err := NewFile(""); err == nil {
		t.Fatal("empty path should be rejected")
	}
}

func TestNewFileCreatesParentDir(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "a", "b")
	f, err := NewFile(filepath.Join(dir, "status.json"))
	if err != nil {
		t.Fatalf("NewFile: %v", err)
	}
	if _, err := os.Stat(dir); err != nil {
		t.Errorf("parent dir not created: %v", err)
	}
	if !filepath.IsAbs(f.Path()) {
		t.Errorf("Path() = %q, want absolute", f.Path())
	}
}

// TestFileWriteAtomicReplace 写入必须是原子替换：读方永远不该看到半截 JSON。
// 连续快速写入并同步读取，任何一次读到解析失败都说明存在撕裂窗口。
func TestFileWriteAtomicReplace(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "status.json")
	f, err := NewFile(path)
	if err != nil {
		t.Fatalf("NewFile: %v", err)
	}

	for i := 1; i <= 50; i++ {
		st := protocol.TaskState{State: protocol.StateRunning, Seq: int64(i)}
		if err := f.Write(st); err != nil {
			t.Fatalf("write %d: %v", i, err)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read after write %d: %v", i, err)
		}
		var got protocol.TaskState
		if err := json.Unmarshal(data, &got); err != nil {
			t.Fatalf("write %d produced unparseable file: %v\n%s", i, err, data)
		}
		if got.Seq != int64(i) {
			t.Fatalf("seq = %d, want %d", got.Seq, i)
		}
	}

	// 临时文件不应残留。
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("readdir: %v", err)
	}
	if len(entries) != 1 {
		t.Errorf("dir has %d entries, want 1 (no .tmp leftovers)", len(entries))
	}
}

// TestFileSurvivesClose 进程退出后文件必须保留——这是事后排查
// "任务意外中断"唯一的现场证据。
func TestFileSurvivesClose(t *testing.T) {
	path := filepath.Join(t.TempDir(), "status.json")
	f, err := NewFile(path)
	if err != nil {
		t.Fatalf("NewFile: %v", err)
	}
	st := protocol.TaskState{State: protocol.StateInterrupted, Phase: "", Detail: "crash", Seq: 9}
	if err := f.Write(st); err != nil {
		t.Fatalf("write: %v", err)
	}
	if err := f.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("file removed by Close: %v", err)
	}
	var got protocol.TaskState
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if got.State != protocol.StateInterrupted || got.Detail != "crash" {
		t.Errorf("persisted state = %+v, want interrupted/crash", got)
	}

	// Last() 反映最后一次提交，供诊断使用。
	if f.Last().Seq != 9 {
		t.Errorf("Last().Seq = %d, want 9", f.Last().Seq)
	}
}

// TestFileOverwritesPreviousContent rename 替换必须完整覆盖旧内容，
// 不能出现新旧 JSON 拼接（WriteFile 未 truncate 的典型症状）。
func TestFileOverwritesPreviousContent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "status.json")
	f, err := NewFile(path)
	if err != nil {
		t.Fatalf("NewFile: %v", err)
	}
	long := protocol.TaskState{State: protocol.StateRunning, Detail: string(make([]byte, 0))}
	for i := 0; i < 4096; i++ {
		long.Detail += "x"
	}
	if err := f.Write(long); err != nil {
		t.Fatalf("write long: %v", err)
	}
	short := protocol.TaskState{State: protocol.StateDone, Seq: 1}
	if err := f.Write(short); err != nil {
		t.Fatalf("write short: %v", err)
	}

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	var got protocol.TaskState
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatalf("unmarshal after overwrite: %v\n%d bytes", err, len(data))
	}
	if got.State != protocol.StateDone || got.Detail != "" {
		t.Errorf("state = %q detail=%q, want done/empty", got.State, got.Detail)
	}
}
