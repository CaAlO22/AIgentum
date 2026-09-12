package tools

import (
	"encoding/json"
	"fmt"
	"strings"
)

// TODO 工具：agent 自管理任务清单（整表替换语义），状态存于 Dispatcher，
// 随会话持久化。复杂多步任务下先规划再执行可显著提升完成率。

// ToolTodo 工具名。
const ToolTodo = "todo"

// TODO 状态常量。
const (
	TodoPending    = "pending"
	TodoInProgress = "in_progress"
	TodoCompleted  = "completed"
)

// TodoItem 一条任务项。
type TodoItem struct {
	ID      string `json:"id"`
	Content string `json:"content"`
	Status  string `json:"status"` // pending | in_progress | completed
}

// todoDefinition 返回 todo 工具的 Function Calling 定义。
func todoDefinition() RawTool {
	return RawTool{
		Type: "function",
		Function: RawFunction{
			Name: ToolTodo,
			Description: "Manage a task list for this session (full-replace semantics). " +
				"Use it to plan and track multi-step work: create the list before starting, " +
				"mark exactly one item in_progress while working on it, and mark items completed " +
				"as soon as they are done.",
			Parameters: map[string]any{
				"type":     "object",
				"required": []string{"items"},
				"properties": map[string]any{
					"items": map[string]any{
						"type":        "array",
						"description": "The complete new task list (replaces the existing one)",
						"items": map[string]any{
							"type":     "object",
							"required": []string{"id", "content", "status"},
							"properties": map[string]any{
								"id":      map[string]any{"type": "string", "description": "Stable task id"},
								"content": map[string]any{"type": "string", "description": "Task description"},
								"status":  map[string]any{"type": "string", "enum": []string{TodoPending, TodoInProgress, TodoCompleted}},
							},
						},
					},
				},
			},
		},
	}
}

// setTodos 校验并整表替换 TODO 列表，返回渲染后的清单文本。
func (d *Dispatcher) setTodos(argsJSON string) (string, error) {
	var args struct {
		Items []TodoItem `json:"items"`
	}
	if err := json.Unmarshal([]byte(argsJSON), &args); err != nil {
		return "", fmt.Errorf("invalid todo arguments JSON: %v", err)
	}
	seen := map[string]bool{}
	inProgress := 0
	for i, it := range args.Items {
		if strings.TrimSpace(it.ID) == "" {
			return "", fmt.Errorf("todo item #%d: id must not be empty", i+1)
		}
		if seen[it.ID] {
			return "", fmt.Errorf("todo item %q: duplicate id", it.ID)
		}
		seen[it.ID] = true
		if strings.TrimSpace(it.Content) == "" {
			return "", fmt.Errorf("todo item %q: content must not be empty", it.ID)
		}
		switch it.Status {
		case TodoPending, TodoCompleted:
		case TodoInProgress:
			inProgress++
		default:
			return "", fmt.Errorf("todo item %q: invalid status %q (pending|in_progress|completed)", it.ID, it.Status)
		}
	}
	if inProgress > 1 {
		return "", fmt.Errorf("at most one item may be in_progress (got %d)", inProgress)
	}
	d.todos = args.Items
	return RenderTodos(d.todos), nil
}

// Todos 返回当前 TODO 列表副本。
func (d *Dispatcher) Todos() []TodoItem {
	out := make([]TodoItem, len(d.todos))
	copy(out, d.todos)
	return out
}

// SetTodos 直接设置 TODO 列表（会话恢复时用）。
func (d *Dispatcher) SetTodos(items []TodoItem) { d.todos = items }

// RenderTodos 渲染 TODO 清单为紧凑文本。
func RenderTodos(items []TodoItem) string {
	if len(items) == 0 {
		return "TODO list cleared."
	}
	var sb strings.Builder
	done := 0
	for _, it := range items {
		mark := "[ ]"
		switch it.Status {
		case TodoInProgress:
			mark = "[>]"
		case TodoCompleted:
			mark = "[x]"
			done++
		}
		fmt.Fprintf(&sb, "%s %s. %s\n", mark, it.ID, it.Content)
	}
	fmt.Fprintf(&sb, "(%d/%d completed)", done, len(items))
	return sb.String()
}
