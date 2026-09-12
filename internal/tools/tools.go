// Package tools 实现标准工具集（shell/read_file/write_file/edit_file/list_directory）
// 以及 Scope 安全拦截（路径限制 + 危险命令黑名单 + 可选命令白名单）。
package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"aigentum/internal/browser"
	"aigentum/internal/mem"
	"aigentum/internal/proctree"
)

// 工具名常量。
const (
	ToolShell         = "shell"
	ToolReadFile      = "read_file"
	ToolWriteFile     = "write_file"
	ToolEditFile      = "edit_file"
	ToolListDirectory = "list_directory"
	// ToolTodo 定义于 todo.go；ToolBrowser 定义于 browser_tool.go；
	// ToolEditMemory/ToolSearchMemory 定义于 memory_tool.go
)

// maxOutputLen 单个工具结果的最大输出长度（超出则头尾截断）。
const maxOutputLen = 60_000

// Scope 定义工具的安全边界。
//   - Root 非空时：所有文件操作必须落在 Root 内；shell 的 cwd 固定为 Root。
//   - AllowCommands 非空时：仅允许执行白名单中的首命令（scoped 子代理模式）。
//   - DenyPatterns：始终生效的硬黑名单。
type Scope struct {
	Root          string   `json:"root,omitempty"`
	AllowCommands []string `json:"allow_commands,omitempty"`
	DenyCommands  []string `json:"deny_commands,omitempty"`
}

// LoadScope 从 JSON 文件加载 Scope（Fusion 为每个子 Agent 写入）。
func LoadScope(path string) (*Scope, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var s Scope
	if err := json.Unmarshal(data, &s); err != nil {
		return nil, err
	}
	return &s, nil
}

// checkShell 校验 shell 命令是否在 Scope 允许范围内。
// 危险命令判定见 blacklist.go：先分词再按程序名/flag/操作数匹配，
// 而不是对整条字符串做子串匹配（后者加个空格就能绕过）。
func (s *Scope) checkShell(command string) error {
	if reason := dangerousCommand(command); reason != "" {
		return fmt.Errorf("SCOPE VIOLATION: command rejected by safety blacklist (%s): %q", reason, command)
	}
	// 沙箱模式下禁止通过相对路径逃逸（如 "cd ../.. && ..."、"cp ../x ."）
	if s.Root != "" && escapesSandbox(command) {
		return fmt.Errorf(
			"SCOPE VIOLATION: command references parent paths (\"..\") outside the sandbox %q. Stay inside the sandbox.",
			s.Root)
	}
	if len(s.AllowCommands) > 0 {
		first := firstToken(command)
		base := filepath.Base(first)
		allowed := false
		for _, a := range s.AllowCommands {
			if strings.EqualFold(base, a) || strings.EqualFold(first, a) {
				allowed = true
				break
			}
		}
		if !allowed {
			return fmt.Errorf(
				"SCOPE VIOLATION: command %q is not in the shell whitelist %v. Only whitelisted commands may be executed in this sandbox.",
				first, s.AllowCommands)
		}
	}
	return nil
}

// escapesSandbox 检测命令中的 .. 相对路径逃逸。
func escapesSandbox(command string) bool {
	return parentPathPattern.MatchString(command)
}

var parentPathPattern = regexp.MustCompile(`(^|[\s="'])\.\.([/\\]|\.\.)`)

func firstToken(command string) string {
	fields := strings.Fields(command)
	if len(fields) == 0 {
		return ""
	}
	return fields[0]
}

// resolve 校验并解析路径：必须位于 Scope.Root（若设置）内。
func (s *Scope) resolve(path string) (string, error) {
	if path == "" {
		path = "."
	}
	var abs string
	var err error
	if s.Root == "" {
		abs, err = filepath.Abs(path)
		if err != nil {
			return "", fmt.Errorf("invalid path %q: %w", path, err)
		}
		return abs, nil
	}

	rootAbs, err := filepath.Abs(s.Root)
	if err != nil {
		return "", err
	}
	// 先解析沙箱根的真实路径，后续一切以它为基准。
	// 这一步不能省：Windows 上 EvalSymlinks 会把 8.3 短名（ADMINI~1）
	// 展开为长名，若两边解析深度不一致会误判为越界。
	rootReal := resolveSymlinks(rootAbs)

	if filepath.IsAbs(path) {
		abs, err = filepath.Abs(path)
	} else {
		abs, err = filepath.Abs(filepath.Join(rootReal, path))
	}
	if err != nil {
		return "", fmt.Errorf("invalid path %q: %w", path, err)
	}
	// 解析目标路径中的符号链接：沙箱内的软链可以指向 /etc 或 ~/.ssh，
	// 只做文本比较的话会被穿过（CWE-59）。
	absReal := resolveSymlinks(abs)
	if !withinDir(absReal, rootReal) {
		return "", fmt.Errorf(
			"SCOPE VIOLATION: path %q is outside the allowed sandbox %q. All file operations must stay inside the sandbox.",
			path, rootAbs)
	}
	// 返回真实路径，避免检查与实际读写之间被替换（TOCTOU）。
	return absReal, nil
}

// resolveSymlinks 解析路径中的符号链接。
// 路径尚不存在时（write_file 新建文件）退化为解析父目录再拼回文件名；
// 仍失败则原样返回，由 withinDir 兜底判定。
func resolveSymlinks(path string) string {
	if r, err := filepath.EvalSymlinks(path); err == nil {
		return r
	}
	dir, base := filepath.Split(path)
	if dir == "" {
		return path
	}
	r, err := filepath.EvalSymlinks(filepath.Clean(dir))
	if err != nil {
		return path
	}
	return filepath.Join(r, base)
}

// withinDir 判断 target 是否等于或位于 root 目录内（大小写按平台处理）。
func withinDir(target, root string) bool {
	rel, err := filepath.Rel(root, target)
	if err != nil {
		return false
	}
	rel = filepath.ToSlash(rel)
	return rel == "." || (!strings.HasPrefix(rel, "../") && rel != ".." && !strings.HasPrefix(rel, "/"))
}

// Dispatcher 工具分发器。
type Dispatcher struct {
	scope *Scope
	undo  undoState
	todos []TodoItem

	browserOpts *browser.Options // 非 nil 表示启用 browser 工具
	browserMgr  *browser.Manager

	memStore   *mem.Store // 持久记忆库（nil 时 persistent 记忆操作不可用）
	memWorkDir string     // 项目记忆的解析根目录
}

// NewDispatcher 创建分发器。scope 可为 nil（表示不受限的主代理模式，但仍受硬黑名单约束）。
func NewDispatcher(scope *Scope) *Dispatcher {
	if scope == nil {
		scope = &Scope{}
	}
	return &Dispatcher{scope: scope}
}

// Scope 返回当前作用域。
func (d *Dispatcher) Scope() *Scope { return d.scope }

// Definitions 返回 OpenAI Function Calling 规范的工具定义。
func Definitions() []RawTool {
	defs := []RawTool{
		{
			Type: "function",
			Function: RawFunction{
				Name:        ToolShell,
				Description: "Execute a shell command in the working directory. Returns stdout, stderr and exit code. Dangerous commands are blocked by scope.",
				Parameters: map[string]any{
					"type":     "object",
					"required": []string{"command"},
					"properties": map[string]any{
						"command": map[string]any{"type": "string", "description": "The shell command to execute"},
					},
				},
			},
		},
		{
			Type: "function",
			Function: RawFunction{
				Name:        ToolReadFile,
				Description: "Read the content of a file with 1-based line numbers. Supports offset/limit pagination.",
				Parameters: map[string]any{
					"type":     "object",
					"required": []string{"path"},
					"properties": map[string]any{
						"path":   map[string]any{"type": "string", "description": "File path (absolute or relative to working directory)"},
						"offset": map[string]any{"type": "integer", "description": "1-based line number to start reading from"},
						"limit":  map[string]any{"type": "integer", "description": "Maximum number of lines to read"},
					},
				},
			},
		},
		{
			Type: "function",
			Function: RawFunction{
				Name:        ToolWriteFile,
				Description: "Create a new file or fully overwrite an existing file with the given content.",
				Parameters: map[string]any{
					"type":     "object",
					"required": []string{"path", "content"},
					"properties": map[string]any{
						"path":    map[string]any{"type": "string", "description": "File path to write"},
						"content": map[string]any{"type": "string", "description": "Full file content to write"},
					},
				},
			},
		},
		{
			Type: "function",
			Function: RawFunction{
				Name:        ToolEditFile,
				Description: "Edit a file by exactly matching old_str and replacing it with new_str. old_str MUST be unique in the file; include surrounding context lines to guarantee uniqueness.",
				Parameters: map[string]any{
					"type":     "object",
					"required": []string{"path", "old_str", "new_str"},
					"properties": map[string]any{
						"path":    map[string]any{"type": "string", "description": "File path to edit"},
						"old_str": map[string]any{"type": "string", "description": "Exact text to find (must be unique in file)"},
						"new_str": map[string]any{"type": "string", "description": "Replacement text"},
					},
				},
			},
		},
		{
			Type: "function",
			Function: RawFunction{
				Name:        ToolListDirectory,
				Description: "List files and subdirectories under a directory, helping to build a picture of the project layout.",
				Parameters: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"path":      map[string]any{"type": "string", "description": "Directory path, defaults to current directory"},
						"recursive": map[string]any{"type": "boolean", "description": "If true, walk recursively (default false)"},
					},
				},
			},
		},
		todoDefinition(),
		browserDefinition(),
	}
	return append(defs, memoryDefinitions()...)
}

// RawTool/RawFunction 与 llm.Tool 结构一致的 JSON 形态；
// 为避免包循环依赖（tools 不 import llm），由 engine 负责转换。
type RawTool struct {
	Type     string      `json:"type"`
	Function RawFunction `json:"function"`
}

type RawFunction struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	Parameters  map[string]any `json:"parameters"`
}

// KnownStandardTools 标准工具名集合。
var KnownStandardTools = map[string]bool{
	ToolShell: true, ToolReadFile: true, ToolWriteFile: true,
	ToolEditFile: true, ToolListDirectory: true, ToolTodo: true, ToolBrowser: true,
	ToolEditMemory: true, ToolSearchMemory: true,
}

// MutatingTools 具有副作用、需要用户审批的工具名集合。
var MutatingTools = map[string]bool{
	ToolShell: true, ToolWriteFile: true, ToolEditFile: true,
}

// Execute 按名称执行标准工具。argsJSON 为调用参数 JSON 字符串。
func (d *Dispatcher) Execute(name, argsJSON string) (string, error) {
	var args map[string]any
	if argsJSON != "" {
		if err := json.Unmarshal([]byte(argsJSON), &args); err != nil {
			return "", fmt.Errorf("invalid tool arguments JSON for %s: %v", name, err)
		}
	}
	str := func(k string) string {
		if v, ok := args[k].(string); ok {
			return v
		}
		return ""
	}
	num := func(k string) int {
		if v, ok := args[k].(float64); ok {
			return int(v)
		}
		return 0
	}

	switch name {
	case ToolShell:
		return d.runShell(str("command"))
	case ToolReadFile:
		return d.readFile(str("path"), num("offset"), num("limit"))
	case ToolWriteFile:
		return d.writeFile(str("path"), str("content"))
	case ToolEditFile:
		return d.editFile(str("path"), str("old_str"), str("new_str"))
	case ToolListDirectory:
		return d.listDirectory(str("path"), truthy(args["recursive"]))
	case ToolTodo:
		return d.setTodos(argsJSON)
	case ToolBrowser:
		return d.browserAction(argsJSON)
	case ToolEditMemory:
		return d.editMemory(argsJSON)
	case ToolSearchMemory:
		return d.searchMemory(argsJSON)
	default:
		return "", fmt.Errorf("unknown tool: %s", name)
	}
}

func truthy(v any) bool {
	b, ok := v.(bool)
	return ok && b
}

// truncate 截断过长输出：保留头尾。
func truncate(s string) string {
	if len(s) <= maxOutputLen {
		return s
	}
	head := s[:maxOutputLen*2/3]
	tail := s[len(s)-maxOutputLen/3:]
	return head + "\n\n... [output truncated: " + fmt.Sprint(len(s)) + " bytes total] ...\n\n" + tail
}

// ---- shell ----

// ShellTimeout 单条 shell 命令的执行上限。超时后连进程树一起终止。
var ShellTimeout = 5 * time.Minute

// maxShellOutput 单条命令的输出捕获上限。超出部分丢弃，
// 但仍持续排空管道，避免子进程卡在写阻塞上。
const maxShellOutput = 4 * 1024 * 1024

func (d *Dispatcher) runShell(command string) (string, error) {
	command = strings.TrimSpace(command)
	if command == "" {
		return "", fmt.Errorf("shell: empty command")
	}
	if err := d.scope.checkShell(command); err != nil {
		return "", err
	}

	dir := d.scope.Root
	if dir == "" {
		dir, _ = os.Getwd()
	}

	ctx, cancel := context.WithTimeout(context.Background(), ShellTimeout)
	defer cancel()

	var cmd *exec.Cmd
	if runtime.GOOS == "windows" {
		cmd = exec.CommandContext(ctx, "cmd.exe", "/c", command)
	} else {
		cmd = exec.CommandContext(ctx, "sh", "-c", command)
	}
	cmd.Dir = dir
	// 超时时杀整棵树（shell 及其孙进程），而非只杀顶层 shell；
	// 并给进程留出退出宽限，避免 Wait 无限阻塞在被杀进程持有的管道上。
	cmd.Cancel = proctree.NewCancel(cmd)
	cmd.WaitDelay = proctree.WaitDelay

	var out cappedBuffer
	out.limit = maxShellOutput
	cmd.Stdout = &out
	cmd.Stderr = &out // 与 Stdout 同一对象，保持交错顺序（等同 CombinedOutput）

	err := cmd.Run()
	timedOut := ctx.Err() != nil

	var sb strings.Builder
	if timedOut {
		fmt.Fprintf(&sb, "exit_code: -1\n--- output ---\n")
	} else {
		fmt.Fprintf(&sb, "exit_code: %d\n--- output ---\n", exitCode(err))
	}
	sb.Write(out.Bytes())
	if out.truncated {
		sb.WriteString("\n[output truncated: exceeded the capture limit]\n")
	}
	switch {
	case timedOut:
		fmt.Fprintf(&sb, "\n--- error: command timed out after %s and was terminated ---\n", ShellTimeout)
	case err != nil:
		if ee, ok := err.(*exec.ExitError); ok {
			sb.WriteString(fmt.Sprintf("\n--- process error: %s ---\n", ee.String()))
		} else {
			sb.WriteString(fmt.Sprintf("\n--- error: %v ---\n", err))
		}
	}
	return truncate(sb.String()), nil
}

// cappedBuffer 捕获子进程输出，最多保留 limit 字节。
//
// 关键点：达到上限后必须对写入方继续报告"全部写入成功"。
// 若返回短写或错误，exec 的拷贝 goroutine 会停止排空管道，
// 子进程随即阻塞在写操作上，Wait 永远不返回（直到超时）。
type cappedBuffer struct {
	mu        sync.Mutex
	buf       bytes.Buffer
	limit     int
	truncated bool
}

func (b *cappedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	orig := len(p)
	remain := b.limit - b.buf.Len()
	if remain <= 0 {
		b.truncated = true
		return orig, nil
	}
	if len(p) > remain {
		b.truncated = true
		p = p[:remain]
	}
	if _, err := b.buf.Write(p); err != nil {
		return 0, err
	}
	return orig, nil
}

// Bytes 返回已捕获内容的副本。
func (b *cappedBuffer) Bytes() []byte {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]byte(nil), b.buf.Bytes()...)
}

func exitCode(err error) int {
	if err == nil {
		return 0
	}
	if ee, ok := err.(*exec.ExitError); ok {
		return ee.ExitCode()
	}
	return -1
}

// ---- read_file ----

func (d *Dispatcher) readFile(path string, offset, limit int) (string, error) {
	abs, err := d.scope.resolve(path)
	if err != nil {
		return "", err
	}
	data, err := os.ReadFile(abs)
	if err != nil {
		return "", fmt.Errorf("read_file %s: %w", path, err)
	}
	lines := strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n")
	total := len(lines)

	start := 1
	if offset > 0 {
		start = offset
	}
	if start > total {
		start = total
	}
	end := total
	if limit > 0 && start+limit-1 < end {
		end = start + limit - 1
	}

	var sb strings.Builder
	fmt.Fprintf(&sb, "file: %s (lines %d-%d of %d)\n", path, start, end, total)
	for i := start; i <= end; i++ {
		fmt.Fprintf(&sb, "%5d->%s\n", i, lines[i-1])
	}
	return truncate(sb.String()), nil
}

// ---- write_file ----

func (d *Dispatcher) writeFile(path, content string) (string, error) {
	abs, err := d.scope.resolve(path)
	if err != nil {
		return "", err
	}
	snap, trackable := snapshotBefore(abs)
	if dir := filepath.Dir(abs); dir != "" {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return "", fmt.Errorf("write_file %s: %w", path, err)
		}
	}
	if err := os.WriteFile(abs, []byte(content), 0o644); err != nil {
		return "", fmt.Errorf("write_file %s: %w", path, err)
	}
	if trackable {
		snap.after = []byte(content)
		d.recordChange(snap)
	}
	return fmt.Sprintf("OK: wrote %d bytes to %s", len(content), path), nil
}

// ---- edit_file ----

func (d *Dispatcher) editFile(path, oldStr, newStr string) (string, error) {
	abs, err := d.scope.resolve(path)
	if err != nil {
		return "", err
	}
	data, err := os.ReadFile(abs)
	if err != nil {
		return "", fmt.Errorf("edit_file %s: %w", path, err)
	}
	if oldStr == "" {
		return "", fmt.Errorf("edit_file: old_str must not be empty")
	}
	if oldStr == newStr {
		return "", fmt.Errorf("edit_file: old_str and new_str are identical, nothing to do")
	}
	content := string(data)
	// 统一处理换行符，避免 CRLF/LF 差异导致匹配失败
	normalized := strings.ReplaceAll(content, "\r\n", "\n")
	normOld := strings.ReplaceAll(oldStr, "\r\n", "\n")
	normNew := strings.ReplaceAll(newStr, "\r\n", "\n")

	count := strings.Count(normalized, normOld)
	switch count {
	case 0:
		return "", fmt.Errorf(
			"edit_file %s: old_str not found in file. Make sure old_str exactly matches the file content (copy it from read_file output).", path)
	case 1:
		// ok
	default:
		return "", fmt.Errorf(
			"edit_file %s: old_str appears %d times; it must be unique. Add surrounding context lines to disambiguate.", path, count)
	}
	updated := strings.Replace(normalized, normOld, normNew, 1)
	if err := os.WriteFile(abs, []byte(updated), 0o644); err != nil {
		return "", fmt.Errorf("edit_file %s: %w", path, err)
	}
	d.recordChange(fileChange{
		path: abs, existed: true,
		before: data, after: []byte(updated), mode: filePerm(abs),
	})
	return fmt.Sprintf("OK: edited %s (replaced 1 occurrence, %d -> %d bytes)", path, len(content), len(updated)), nil
}

// ---- list_directory ----

func (d *Dispatcher) listDirectory(path string, recursive bool) (string, error) {
	if path == "" {
		path = "."
	}
	abs, err := d.scope.resolve(path)
	if err != nil {
		return "", err
	}
	st, err := os.Stat(abs)
	if err != nil {
		return "", fmt.Errorf("list_directory %s: %w", path, err)
	}
	if !st.IsDir() {
		return "", fmt.Errorf("list_directory %s: not a directory", path)
	}

	var entries []string
	if recursive {
		const maxEntries = 2000
		err = filepath.WalkDir(abs, func(p string, e os.DirEntry, err error) error {
			if err != nil {
				return nil // 跳过无法访问的目录
			}
			if p == abs {
				return nil
			}
			rel, rerr := filepath.Rel(abs, p)
			if rerr != nil {
				return nil
			}
			if e.IsDir() {
				entries = append(entries, rel+string(filepath.Separator))
			} else {
				entries = append(entries, rel)
			}
			if len(entries) >= maxEntries {
				return filepath.SkipAll
			}
			return nil
		})
		if err != nil {
			return "", fmt.Errorf("list_directory %s: %w", path, err)
		}
	} else {
		dirEntries, err := os.ReadDir(abs)
		if err != nil {
			return "", fmt.Errorf("list_directory %s: %w", path, err)
		}
		for _, e := range dirEntries {
			name := e.Name()
			if e.IsDir() {
				name += string(filepath.Separator)
			}
			entries = append(entries, name)
		}
	}
	sort.Strings(entries)

	var sb strings.Builder
	fmt.Fprintf(&sb, "directory: %s (%d entries)\n", path, len(entries))
	for _, e := range entries {
		sb.WriteString(e)
		sb.WriteByte('\n')
	}
	return truncate(sb.String()), nil
}
