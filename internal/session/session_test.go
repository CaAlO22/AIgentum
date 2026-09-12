package session

import (
	"testing"

	"aigentum/internal/llm"
	"aigentum/internal/tools"
)

func TestSaveLoadRoundtrip(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	sess := &Session{
		ID:      NewID(),
		Model:   "test-model",
		WorkDir: "/tmp/proj",
		Messages: []llm.Message{
			{Role: llm.RoleUser, Content: "hello"},
			{Role: llm.RoleAssistant, Content: "hi", ToolCalls: []llm.ToolCall{{
				ID: "c1", Type: "function",
				Function: llm.FunctionCall{Name: "shell", Arguments: `{"command":"ls"}`},
			}}},
			{Role: llm.RoleTool, ToolCallID: "c1", Name: "shell", Content: "ok"},
		},
		Todos: []tools.TodoItem{{ID: "1", Content: "task one", Status: tools.TodoPending}},
	}
	if err := store.Save(sess); err != nil {
		t.Fatal(err)
	}

	got, err := store.Load(sess.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.ID != sess.ID || got.Model != sess.Model {
		t.Fatalf("mismatch: %+v", got)
	}
	if len(got.Messages) != 3 || got.Messages[1].ToolCalls[0].Function.Name != "shell" {
		t.Fatalf("messages mismatch: %+v", got.Messages)
	}
	if len(got.Todos) != 1 || got.Todos[0].Status != tools.TodoPending {
		t.Fatalf("todos mismatch: %+v", got.Todos)
	}
}

func TestLoadLatestAndList(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s1 := &Session{ID: "20260101-000000-aaa", Messages: []llm.Message{{Role: llm.RoleUser, Content: "first"}}}
	s2 := &Session{ID: "20260102-000000-bbb", Messages: []llm.Message{{Role: llm.RoleUser, Content: "second"}}}
	if err := store.Save(s1); err != nil {
		t.Fatal(err)
	}
	if err := store.Save(s2); err != nil {
		t.Fatal(err)
	}

	infos, err := store.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(infos) != 2 {
		t.Fatalf("want 2 sessions, got %d", len(infos))
	}
	if infos[0].ID != s2.ID { // 最新在前
		t.Fatalf("want latest %s first, got %s", s2.ID, infos[0].ID)
	}
	if infos[0].Preview != "second" {
		t.Fatalf("preview mismatch: %q", infos[0].Preview)
	}

	latest, err := store.Load("")
	if err != nil {
		t.Fatal(err)
	}
	if latest.ID != s2.ID {
		t.Fatalf("want latest %s, got %s", s2.ID, latest.ID)
	}
}

func TestEmptySessionNotSaved(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Save(&Session{ID: NewID()}); err != nil {
		t.Fatal(err)
	}
	infos, err := store.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(infos) != 0 {
		t.Fatalf("empty session should not be saved, got %d", len(infos))
	}
	if _, err := store.Load(""); err == nil {
		t.Fatal("loading latest from empty store should fail")
	}
}
