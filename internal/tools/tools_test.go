package tools

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func newTestScope(t *testing.T) (*Dispatcher, string) {
	t.Helper()
	root := t.TempDir()
	return NewDispatcher(&Scope{Root: root}), root
}
func TestReadFileWithLineNumbersAndPagination(t *testing.T) {
	d, root := newTestScope(t)
	path := filepath.Join(root, "a.txt")
	if err := writeFileRaw(path, "l1\nl2\nl3\nl4\nl5"); err != nil {
		t.Fatal(err)
	}

	out, err := d.Execute(ToolReadFile, `{"path":"a.txt"}`)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "1->l1") || !strings.Contains(out, "5->l5") {
		t.Fatalf("unexpected output:\n%s", out)
	}

	out, err = d.Execute(ToolReadFile, `{"path":"a.txt","offset":2,"limit":2}`)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "2->l2") || !strings.Contains(out, "3->l3") || strings.Contains(out, "4->l4") {
		t.Fatalf("pagination failed:\n%s", out)
	}
}

func writeFileRaw(path, content string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, []byte(content), 0o644)
}

func TestWriteAndEditFile(t *testing.T) {
	d, _ := newTestScope(t)

	if _, err := d.Execute(ToolWriteFile, `{"path":"src/new.go","content":"package main\n"}`); err != nil {
		t.Fatal(err)
	}

	// 写入重复文本，验证 edit_file 的唯一性约束
	if _, err := d.Execute(ToolWriteFile,
		`{"path":"dup.txt","content":"alpha\nbeta\nalpha\n"}`); err != nil {
		t.Fatal(err)
	}
	_, err := d.Execute(ToolEditFile, `{"path":"dup.txt","old_str":"alpha","new_str":"gamma"}`)
	if err == nil || !strings.Contains(err.Error(), "appears 2 times") {
		t.Fatalf("expected uniqueness error, got: %v", err)
	}

	out, err := d.Execute(ToolEditFile, `{"path":"dup.txt","old_str":"beta","new_str":"beta2"}`)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "OK") {
		t.Fatalf("unexpected: %s", out)
	}
	got, _ := d.Execute(ToolReadFile, `{"path":"dup.txt"}`)
	if !strings.Contains(got, "beta2") {
		t.Fatalf("edit not applied:\n%s", got)
	}

	// old_str 不存在
	_, err = d.Execute(ToolEditFile, `{"path":"dup.txt","old_str":"nope","new_str":"x"}`)
	if err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("expected not-found error, got: %v", err)
	}
}

func TestScopeBlocksPathEscape(t *testing.T) {
	d, root := newTestScope(t)
	_ = root

	// 绝对路径逃逸
	_, err := d.Execute(ToolWriteFile, `{"path":"../outside.txt","content":"x"}`)
	if err == nil || !strings.Contains(err.Error(), "SCOPE VIOLATION") {
		t.Fatalf("expected scope violation, got: %v", err)
	}
	// 前缀伪造：/rootEvil 不在 /root 内
	_, err = d.Execute(ToolReadFile, `{"path":"/definitely/not/in/sandbox"}`)
	if err == nil {
		t.Fatal("expected scope violation for absolute path")
	}
}

func TestScopeShellBlacklist(t *testing.T) {
	d, _ := newTestScope(t)
	_, err := d.Execute(ToolShell, `{"command":"rm -rf /"}`)
	if err == nil || !strings.Contains(err.Error(), "blacklist") {
		t.Fatalf("expected blacklist rejection, got: %v", err)
	}
	_, err = d.Execute(ToolShell, `{"command":"git push --force origin main"}`)
	if err == nil || !strings.Contains(err.Error(), "blacklist") {
		t.Fatalf("expected blacklist rejection, got: %v", err)
	}
}

func TestScopeShellWhitelist(t *testing.T) {
	root := t.TempDir()
	d := NewDispatcher(&Scope{Root: root, AllowCommands: []string{"echo", "git"}})

	// 白名单内：可执行
	out, err := d.Execute(ToolShell, `{"command":"echo hello"}`)
	if err != nil {
		t.Fatalf("whitelisted command failed: %v", err)
	}
	if !strings.Contains(out, "hello") {
		t.Fatalf("unexpected output: %s", out)
	}

	// 白名单外：拦截
	_, err = d.Execute(ToolShell, `{"command":"whoami"}`)
	if err == nil || !strings.Contains(err.Error(), "whitelist") {
		t.Fatalf("expected whitelist rejection, got: %v", err)
	}

	// 相对路径逃逸：拦截
	_, err = d.Execute(ToolShell, `{"command":"echo x > ../escape.txt"}`)
	if err == nil || !strings.Contains(err.Error(), "SCOPE VIOLATION") {
		t.Fatalf("expected escape rejection, got: %v", err)
	}
}

func TestListDirectory(t *testing.T) {
	d, root := newTestScope(t)
	_ = writeFileRaw(filepath.Join(root, "sub", "inner.txt"), "x")
	_ = writeFileRaw(filepath.Join(root, "top.txt"), "y")

	out, err := d.Execute(ToolListDirectory, `{"path":"."}`)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "sub") || !strings.Contains(out, "top.txt") {
		t.Fatalf("flat listing failed:\n%s", out)
	}

	out, err = d.Execute(ToolListDirectory, `{"path":".","recursive":true}`)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, filepath.Join("sub", "inner.txt")) && !strings.Contains(out, "sub/inner.txt") &&
		!strings.Contains(out, `sub\inner.txt`) {
		t.Fatalf("recursive listing failed:\n%s", out)
	}
}

func TestUnknownTool(t *testing.T) {
	d := NewDispatcher(nil)
	if _, err := d.Execute("no_such_tool", `{}`); err == nil {
		t.Fatal("expected error")
	}
}
