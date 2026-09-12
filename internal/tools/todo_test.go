package tools

import (
	"strings"
	"testing"
)

func TestTodoSetAndRender(t *testing.T) {
	d := NewDispatcher(nil)
	out, err := d.Execute(ToolTodo, `{"items":[
		{"id":"1","content":"read code","status":"completed"},
		{"id":"2","content":"edit file","status":"in_progress"},
		{"id":"3","content":"run tests","status":"pending"}
	]}`)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "[x] 1. read code") || !strings.Contains(out, "[>] 2. edit file") {
		t.Fatalf("render mismatch:\n%s", out)
	}
	if !strings.Contains(out, "(1/3 completed)") {
		t.Fatalf("progress mismatch:\n%s", out)
	}

	items := d.Todos()
	if len(items) != 3 || items[1].Status != TodoInProgress {
		t.Fatalf("todos mismatch: %+v", items)
	}

	// 整表替换
	if _, err := d.Execute(ToolTodo, `{"items":[{"id":"9","content":"only","status":"pending"}]}`); err != nil {
		t.Fatal(err)
	}
	if len(d.Todos()) != 1 || d.Todos()[0].ID != "9" {
		t.Fatalf("replace failed: %+v", d.Todos())
	}
}

func TestTodoValidation(t *testing.T) {
	d := NewDispatcher(nil)
	cases := []string{
		`{"items":[{"id":"","content":"x","status":"pending"}]}`,                                              // 空 id
		`{"items":[{"id":"1","content":"","status":"pending"}]}`,                                              // 空 content
		`{"items":[{"id":"1","content":"x","status":"doing"}]}`,                                               // 非法状态
		`{"items":[{"id":"1","content":"x","status":"pending"},{"id":"1","content":"y","status":"pending"}]}`, // 重复 id
		`{"items":[
			{"id":"1","content":"a","status":"in_progress"},
			{"id":"2","content":"b","status":"in_progress"}]}`, // 多个 in_progress
	}
	for _, c := range cases {
		if _, err := d.Execute(ToolTodo, c); err == nil {
			t.Fatalf("expected error for %s", c)
		}
	}
	if _, err := d.Execute(ToolTodo, `not json`); err == nil {
		t.Fatal("expected error for invalid JSON")
	}
}
