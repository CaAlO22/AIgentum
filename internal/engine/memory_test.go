package engine

import (
	"path/filepath"
	"strings"
	"testing"

	"aigentum/internal/mem"
	"aigentum/internal/protocol"
)

// TestInjectMemoryContext 验证每轮 RAG 召回：命中时注入上下文前缀并广播召回条数；
// 未命中时原文透传且不产生状态消息。
func TestInjectMemoryContext(t *testing.T) {
	s, err := mem.OpenStore(filepath.Join(t.TempDir(), "memory.json"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	if _, err := s.Add(mem.KindPreference, "用户偏好使用 Go 语言开发"); err != nil {
		t.Fatalf("Add: %v", err)
	}

	var statuses []string
	e := &Engine{
		mem: s,
		emit: func(m protocol.Message) {
			if m.Type == protocol.TypeStatus {
				statuses = append(statuses, m.Content)
			}
		},
	}

	// 命中：注入前缀 + 广播召回条数
	out := e.injectMemoryContext("用户喜欢什么开发语言")
	if !strings.HasPrefix(out, "[Relevant memories") || !strings.Contains(out, "Go 语言") {
		t.Fatalf("memory context not injected:\n%s", out)
	}
	if len(statuses) != 1 || !strings.Contains(statuses[0], "1 条记忆") {
		t.Fatalf("recall status not emitted: %v", statuses)
	}

	// 未命中：原文透传，无状态消息
	statuses = nil
	out = e.injectMemoryContext("completely unrelated query xyz")
	if out != "completely unrelated query xyz" {
		t.Fatalf("input should pass through unchanged, got:\n%s", out)
	}
	if len(statuses) != 0 {
		t.Fatalf("no status expected on miss, got: %v", statuses)
	}

	// 无记忆库：直接透传
	e.mem = nil
	if got := e.injectMemoryContext("任意输入"); got != "任意输入" {
		t.Fatalf("nil store should pass through, got %q", got)
	}
}
