package tools

import (
	"encoding/json"
	"fmt"
	"strings"

	"aigentum/internal/mem"
)

// 记忆工具：分层记忆机制的读写入口。
//   - edit_memory：修改记忆（项目记忆 .aigentum/memory.md 或用户级持久记忆）
//   - search_memory：RAG 检索持久记忆（TF-IDF + 余弦相似度，返回 Top-N）
//
// 记忆属于 agent 自管理状态（类似 todo），不纳入用户审批流程。

// 工具名常量。
const (
	ToolEditMemory   = "edit_memory"
	ToolSearchMemory = "search_memory"
)

// memoryDefinitions 返回记忆工具的 Function Calling 定义。
func memoryDefinitions() []RawTool {
	return []RawTool{
		{
			Type: "function",
			Function: RawFunction{
				Name: ToolEditMemory,
				Description: "Edit the layered memory. Two scopes: " +
					"\"project\" (<repo>/.aigentum/memory.md, always injected into the system prompt; actions: append/overwrite/read) " +
					"and \"persistent\" (user-level store shared across projects; actions: add/update/delete/list). " +
					"Save durable facts about the user (preferences, habits, environment quirks) to persistent memory with kind \"fact\" or \"preference\"; " +
					"save project conventions/lessons to project memory. Do not store secrets.",
				Parameters: map[string]any{
					"type":     "object",
					"required": []string{"action", "scope"},
					"properties": map[string]any{
						"action": map[string]any{
							"type":        "string",
							"enum":        []string{"append", "overwrite", "read", "add", "update", "delete", "list"},
							"description": "project scope: append|overwrite|read; persistent scope: add|update|delete|list",
						},
						"scope": map[string]any{
							"type":        "string",
							"enum":        []string{"project", "persistent"},
							"description": "project memory lives in .aigentum/memory.md; persistent memory lives in the user-level aigentum directory",
						},
						"id":      map[string]any{"type": "string", "description": "Entry id (persistent update/delete only)"},
						"kind":    map[string]any{"type": "string", "enum": []string{mem.KindEnvironment, mem.KindFact, mem.KindPreference}, "description": "Entry kind for persistent add/update (default fact)"},
						"content": map[string]any{"type": "string", "description": "Memory content (append/overwrite/add/update)"},
					},
				},
			},
		},
		{
			Type: "function",
			Function: RawFunction{
				Name: ToolSearchMemory,
				Description: "Search the user-level persistent memory with RAG (TF-IDF cosine similarity). " +
					"Use it when the user asks about their own preferences, past choices or environment details. " +
					"Returns the top matches with entry ids.",
				Parameters: map[string]any{
					"type":     "object",
					"required": []string{"query"},
					"properties": map[string]any{
						"query": map[string]any{"type": "string", "description": "Search query (natural language, Chinese or English)"},
						"limit": map[string]any{"type": "integer", "description": "Max results (default 3, max 10)"},
					},
				},
			},
		},
	}
}

// EnableMemory 启用记忆工具（仅主代理调用）。store 为 nil 时仅项目记忆可用。
func (d *Dispatcher) EnableMemory(workDir string, store *mem.Store) {
	d.memWorkDir = workDir
	d.memStore = store
}

// editMemory 执行 edit_memory 工具。
func (d *Dispatcher) editMemory(argsJSON string) (string, error) {
	var args struct {
		Action  string `json:"action"`
		Scope   string `json:"scope"`
		ID      string `json:"id"`
		Kind    string `json:"kind"`
		Content string `json:"content"`
	}
	if err := json.Unmarshal([]byte(argsJSON), &args); err != nil {
		return "", fmt.Errorf("invalid edit_memory arguments JSON: %v", err)
	}

	switch args.Scope {
	case "project":
		return d.editProjectMemory(args.Action, args.Content)
	case "persistent":
		return d.editPersistentMemory(args.Action, args.ID, args.Kind, args.Content)
	case "":
		return "", fmt.Errorf("edit_memory: scope is required (project|persistent)")
	default:
		return "", fmt.Errorf("edit_memory: invalid scope %q (project|persistent)", args.Scope)
	}
}

// editProjectMemory 项目记忆操作（.aigentum/memory.md）。
func (d *Dispatcher) editProjectMemory(action, content string) (string, error) {
	switch action {
	case "append":
		if err := mem.AppendProjectMemory(d.memWorkDir, content); err != nil {
			return "", fmt.Errorf("edit_memory append: %w", err)
		}
		return "OK: appended to project memory (.aigentum/memory.md)", nil
	case "overwrite":
		if err := mem.OverwriteProjectMemory(d.memWorkDir, content); err != nil {
			return "", fmt.Errorf("edit_memory overwrite: %w", err)
		}
		return "OK: project memory overwritten (.aigentum/memory.md)", nil
	case "read", "list":
		text := mem.LoadProjectMemory(d.memWorkDir)
		if text == "" {
			return "project memory is empty (.aigentum/memory.md)", nil
		}
		return "project memory (.aigentum/memory.md):\n" + text, nil
	case "":
		return "", fmt.Errorf("edit_memory: action is required (append|overwrite|read)")
	default:
		return "", fmt.Errorf("edit_memory: invalid action %q for project scope (append|overwrite|read)", action)
	}
}

// editPersistentMemory 持久记忆操作（用户级记忆库）。
func (d *Dispatcher) editPersistentMemory(action, id, kind, content string) (string, error) {
	if d.memStore == nil {
		return "", fmt.Errorf("edit_memory: persistent memory store is unavailable")
	}
	switch action {
	case "add":
		e, err := d.memStore.Add(kind, content)
		if err != nil {
			return "", fmt.Errorf("edit_memory add: %w", err)
		}
		return fmt.Sprintf("OK: added persistent memory %s (kind=%s)", e.ID, e.Kind), nil
	case "update":
		e, err := d.memStore.Update(id, kind, content)
		if err != nil {
			return "", fmt.Errorf("edit_memory update: %w", err)
		}
		return fmt.Sprintf("OK: updated persistent memory %s", e.ID), nil
	case "delete":
		deleted, err := d.memStore.Delete(id)
		if err != nil {
			return "", fmt.Errorf("edit_memory delete: %w", err)
		}
		if !deleted {
			return "", fmt.Errorf("edit_memory delete: entry %q not found", id)
		}
		return fmt.Sprintf("OK: deleted persistent memory %s", id), nil
	case "list":
		entries := d.memStore.List()
		if len(entries) == 0 {
			return "persistent memory is empty", nil
		}
		return renderEntries(entries), nil
	case "":
		return "", fmt.Errorf("edit_memory: action is required (add|update|delete|list)")
	default:
		return "", fmt.Errorf("edit_memory: invalid action %q for persistent scope (add|update|delete|list)", action)
	}
}

// renderEntries 渲染记忆条目列表。
func renderEntries(entries []mem.Entry) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "persistent memory (%d entries):\n", len(entries))
	for _, e := range entries {
		updated := e.UpdatedAt.Format("2006-01-02")
		content := strings.ReplaceAll(e.Content, "\n", " ")
		fmt.Fprintf(&sb, "- %s [%s] %s (updated %s)\n", e.ID, e.Kind, content, updated)
	}
	return strings.TrimRight(sb.String(), "\n")
}

// searchMemory 执行 search_memory 工具（RAG 检索持久记忆）。
func (d *Dispatcher) searchMemory(argsJSON string) (string, error) {
	if d.memStore == nil {
		return "", fmt.Errorf("search_memory: persistent memory store is unavailable")
	}
	var args struct {
		Query string `json:"query"`
		Limit int    `json:"limit"`
	}
	if err := json.Unmarshal([]byte(argsJSON), &args); err != nil {
		return "", fmt.Errorf("invalid search_memory arguments JSON: %v", err)
	}
	query := strings.TrimSpace(args.Query)
	if query == "" {
		return "", fmt.Errorf("search_memory: query is required")
	}
	limit := args.Limit
	if limit <= 0 {
		limit = 3
	}
	if limit > 10 {
		limit = 10
	}
	hits := d.memStore.Search(query, limit)
	if len(hits) == 0 {
		return "no relevant memories found for: " + query, nil
	}
	return renderEntries(hits), nil
}
