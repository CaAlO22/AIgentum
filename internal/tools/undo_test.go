package tools

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func undoTestDispatcher(t *testing.T) (*Dispatcher, string) {
	t.Helper()
	root := t.TempDir()
	return NewDispatcher(&Scope{Root: root}), root
}

func mustExec(t *testing.T, d *Dispatcher, name, args string) {
	t.Helper()
	if _, err := d.Execute(name, args); err != nil {
		t.Fatalf("%s failed: %v", name, err)
	}
}

func readIn(t *testing.T, path string) (string, bool) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		return "", false
	}
	return string(data), true
}

// writeJSONArgs 构造工具参数 JSON 字符串。
func writeJSONArgs(path, content string) string {
	return `{"path":` + quoteJSON(path) + `,"content":` + quoteJSON(content) + `}`
}

func editJSONArgs(path, old, new string) string {
	return `{"path":` + quoteJSON(path) + `,"old_str":` + quoteJSON(old) + `,"new_str":` + quoteJSON(new) + `}`
}

func quoteJSON(s string) string {
	b, err := json.Marshal(s)
	if err != nil {
		panic(err)
	}
	return string(b)
}

// TestUndoRedoBasic 覆盖：新建/覆写/编辑的撤销与重做、多轮栈、重做栈失效。
func TestUndoRedoBasic(t *testing.T) {
	d, root := undoTestDispatcher(t)
	a := filepath.Join(root, "a.txt")
	b := filepath.Join(root, "sub", "b.txt")

	// 第 1 轮：新建 a + 新建 b
	d.BeginTurn()
	mustExec(t, d, ToolWriteFile, writeJSONArgs("a.txt", "v1"))
	mustExec(t, d, ToolWriteFile, writeJSONArgs("sub/b.txt", "hello"))
	d.EndTurn()

	// 第 2 轮：覆写 a，编辑 b
	d.BeginTurn()
	mustExec(t, d, ToolWriteFile, writeJSONArgs("a.txt", "v2"))
	mustExec(t, d, ToolEditFile, editJSONArgs("sub/b.txt", "hello", "hi"))
	d.EndTurn()

	// 撤销第 2 轮：a -> v1, b -> hello
	applied, summary, err := d.Undo()
	if err != nil || !applied {
		t.Fatalf("undo round2: applied=%v err=%v summary=%s", applied, err, summary)
	}
	if got, _ := readIn(t, a); got != "v1" {
		t.Fatalf("a after undo round2 = %q, want %q", got, "v1")
	}
	if got, _ := readIn(t, b); got != "hello" {
		t.Fatalf("b after undo round2 = %q, want %q", got, "hello")
	}

	// 重做第 2 轮：a -> v2, b -> hi
	applied, _, err = d.Redo()
	if err != nil || !applied {
		t.Fatalf("redo round2: applied=%v err=%v", applied, err)
	}
	if got, _ := readIn(t, a); got != "v2" {
		t.Fatalf("a after redo = %q, want %q", got, "v2")
	}
	if got, _ := readIn(t, b); got != "hi" {
		t.Fatalf("b after redo = %q, want %q", got, "hi")
	}

	// 撤销两轮后：新建的文件应被删除
	if _, _, err := d.Undo(); err != nil {
		t.Fatalf("undo round1: %v", err)
	}
	if _, _, err := d.Undo(); err != nil {
		t.Fatalf("undo round0: %v", err)
	}
	if _, ok := readIn(t, a); ok {
		t.Fatal("a should be removed after undoing its creation")
	}
	if _, ok := readIn(t, b); ok {
		t.Fatal("b should be removed after undoing its creation")
	}

	// 撤销栈空（重做栈仍保留被撤销的两轮）
	if applied, summary, _ := d.Undo(); applied || summary != "nothing to undo" {
		t.Fatalf("expected nothing to undo, got applied=%v summary=%s", applied, summary)
	}

	// 重做两轮：先恢复创建（round1），再恢复修改（round2）
	if _, _, err := d.Redo(); err != nil {
		t.Fatalf("redo round1: %v", err)
	}
	if got, _ := readIn(t, a); got != "v1" {
		t.Fatalf("a after redo round1 = %q, want %q", got, "v1")
	}
	if got, _ := readIn(t, b); got != "hello" {
		t.Fatalf("b after redo round1 = %q, want %q", got, "hello")
	}
	if _, _, err := d.Redo(); err != nil {
		t.Fatalf("redo round2: %v", err)
	}
	if got, _ := readIn(t, a); got != "v2" {
		t.Fatalf("a after full redo = %q, want %q", got, "v2")
	}
	if got, _ := readIn(t, b); got != "hi" {
		t.Fatalf("b after full redo = %q, want %q", got, "hi")
	}

	// 重做栈空
	if applied, summary, _ := d.Redo(); applied || summary != "nothing to redo" {
		t.Fatalf("expected nothing to redo, got applied=%v summary=%s", applied, summary)
	}
}

// TestRedoInvalidatedByNewChange 新修改应使重做栈失效。
func TestRedoInvalidatedByNewChange(t *testing.T) {
	d, root := undoTestDispatcher(t)
	a := filepath.Join(root, "a.txt")

	d.BeginTurn()
	mustExec(t, d, ToolWriteFile, writeJSONArgs("a.txt", "one"))
	d.EndTurn()

	if _, _, err := d.Undo(); err != nil {
		t.Fatalf("undo: %v", err)
	}
	// 新一轮写入后，重做栈应被清空
	d.BeginTurn()
	mustExec(t, d, ToolWriteFile, writeJSONArgs("a.txt", "two"))
	d.EndTurn()
	if applied, summary, _ := d.Redo(); applied || summary != "nothing to redo" {
		t.Fatalf("redo should be empty, got applied=%v summary=%s", applied, summary)
	}
	if got, _ := readIn(t, a); got != "two" {
		t.Fatalf("a = %q, want %q", got, "two")
	}
}

// TestEmptyTurnNotRecorded 无文件修改的轮不应进入撤销栈。
func TestEmptyTurnNotRecorded(t *testing.T) {
	d, _ := undoTestDispatcher(t)
	d.BeginTurn()
	d.EndTurn()
	if applied, summary, _ := d.Undo(); applied || summary != "nothing to undo" {
		t.Fatalf("empty turn should not be undoable, got applied=%v summary=%s", applied, summary)
	}
}

// TestFailedWriteNotRecorded 写入失败不应记录撤销项。
func TestFailedWriteNotRecorded(t *testing.T) {
	d, root := undoTestDispatcher(t)
	// 用目录路径当写入目标必然失败
	bad := filepath.Join(root, "dir")
	if err := os.Mkdir(bad, 0o755); err != nil {
		t.Fatal(err)
	}
	d.BeginTurn()
	if _, err := d.Execute(ToolWriteFile, writeJSONArgs("dir", "x")); err == nil {
		t.Fatal("expected write error")
	}
	d.EndTurn()
	if applied, _, _ := d.Undo(); applied {
		t.Fatal("failed write must not be recorded")
	}
}
