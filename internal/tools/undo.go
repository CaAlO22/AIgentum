// undo.go 实现基于内存快照的文件修改撤销/重做：
// write_file / edit_file 每次成功修改都会记录修改前后的完整内容，
// 以“轮”（一个用户回合）为粒度分组；/undo 整轮撤销，/redo 整轮重做。
// shell 命令的副作用无法追踪，不在撤销范围内。
package tools

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
)

// maxUndoGroups 撤销栈深度上限（防止内存无限增长）。
const maxUndoGroups = 50

// fileChange 记录一次文件修改的前后内容。
type fileChange struct {
	path    string // 绝对路径
	existed bool   // 修改前文件是否存在（false 表示本次为新建）
	before  []byte // 修改前内容
	after   []byte // 修改后内容
	mode    os.FileMode
}

// changeGroup 一轮对话内的全部文件修改。
type changeGroup struct {
	changes []fileChange
}

// undoState 撤销/重做状态，挂在 Dispatcher 上。
type undoState struct {
	mu        sync.Mutex
	current   *changeGroup
	undoStack []*changeGroup
	redoStack []*changeGroup
}

// BeginTurn 开始记录新一轮的文件修改（Engine.Run 入口调用）。
func (d *Dispatcher) BeginTurn() {
	d.undo.mu.Lock()
	defer d.undo.mu.Unlock()
	if d.undo.current != nil {
		// 上一轮未正常收尾（如异常退出 Run）：先落栈再开新轮
		d.finalizeGroupLocked()
	}
	d.undo.current = &changeGroup{}
}

// EndTurn 结束当前轮记录（Engine.Run 出口调用）。
func (d *Dispatcher) EndTurn() {
	d.undo.mu.Lock()
	defer d.undo.mu.Unlock()
	d.finalizeGroupLocked()
}

func (d *Dispatcher) finalizeGroupLocked() {
	g := d.undo.current
	d.undo.current = nil
	if g == nil || len(g.changes) == 0 {
		return
	}
	d.undo.undoStack = append(d.undo.undoStack, g)
	if len(d.undo.undoStack) > maxUndoGroups {
		d.undo.undoStack = d.undo.undoStack[1:]
	}
}

// recordChange 记录一次成功的文件修改。新一轮的实际修改会使重做栈失效。
func (d *Dispatcher) recordChange(c fileChange) {
	d.undo.mu.Lock()
	defer d.undo.mu.Unlock()
	if d.undo.current == nil {
		// 兜底：未经 BeginTurn 的修改也记录，待下一次 BeginTurn 收尾
		d.undo.current = &changeGroup{}
	}
	if len(d.undo.current.changes) == 0 {
		d.undo.redoStack = nil
	}
	d.undo.current.changes = append(d.undo.current.changes, c)
}

// Undo 撤销最近一轮文件修改。applied 表示确实发生了撤销。
func (d *Dispatcher) Undo() (applied bool, summary string, err error) {
	d.undo.mu.Lock()
	defer d.undo.mu.Unlock()
	d.finalizeGroupLocked()

	n := len(d.undo.undoStack)
	if n == 0 {
		return false, "nothing to undo", nil
	}
	g := d.undo.undoStack[n-1]
	d.undo.undoStack = d.undo.undoStack[:n-1]

	var reverted, failed []string
	for i := len(g.changes) - 1; i >= 0; i-- {
		c := g.changes[i]
		if err := restoreFile(c); err != nil {
			failed = append(failed, c.path)
			continue
		}
		reverted = append(reverted, c.path)
	}
	d.undo.redoStack = append(d.undo.redoStack, g)

	if len(reverted) == 0 {
		return false, "undo failed", fmt.Errorf("failed to restore: %s", joinDisplay(failed))
	}
	if len(failed) > 0 {
		return true, changeSummary("undo", "reverted", reverted),
			fmt.Errorf("failed to restore: %s", joinDisplay(failed))
	}
	return true, changeSummary("undo", "reverted", reverted), nil
}

// Redo 重新应用最近被撤销的一轮文件修改。applied 表示确实发生了重做。
func (d *Dispatcher) Redo() (applied bool, summary string, err error) {
	d.undo.mu.Lock()
	defer d.undo.mu.Unlock()

	n := len(d.undo.redoStack)
	if n == 0 {
		return false, "nothing to redo", nil
	}
	g := d.undo.redoStack[n-1]
	d.undo.redoStack = d.undo.redoStack[:n-1]

	var reapplied, failed []string
	for _, c := range g.changes {
		if err := os.MkdirAll(filepath.Dir(c.path), 0o755); err != nil {
			failed = append(failed, c.path)
			continue
		}
		if err := os.WriteFile(c.path, c.after, c.mode); err != nil {
			failed = append(failed, c.path)
			continue
		}
		reapplied = append(reapplied, c.path)
	}
	d.undo.undoStack = append(d.undo.undoStack, g)

	if len(reapplied) == 0 {
		return false, "redo failed", fmt.Errorf("failed to re-apply: %s", joinDisplay(failed))
	}
	if len(failed) > 0 {
		return true, changeSummary("redo", "re-applied", reapplied),
			fmt.Errorf("failed to re-apply: %s", joinDisplay(failed))
	}
	return true, changeSummary("redo", "re-applied", reapplied), nil
}

// restoreFile 将文件恢复到修改前状态（新建文件则删除）。
func restoreFile(c fileChange) error {
	if !c.existed {
		if err := os.Remove(c.path); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	}
	return os.WriteFile(c.path, c.before, c.mode)
}

// snapshotBefore 在写入前捕获文件现状。第二个返回值为 false 表示
// 文件存在但内容无法读取，此时放弃记录（撤销不覆盖该文件，避免破坏内容）。
func snapshotBefore(abs string) (fileChange, bool) {
	c := fileChange{path: abs, mode: 0o644}
	data, err := os.ReadFile(abs)
	if err == nil {
		c.existed, c.before = true, data
		c.mode = filePerm(abs)
		return c, true
	}
	if os.IsNotExist(err) {
		return c, true // 新建文件
	}
	return c, false
}

func filePerm(abs string) os.FileMode {
	if st, err := os.Stat(abs); err == nil {
		return st.Mode().Perm()
	}
	return 0o644
}

// changeSummary 生成 “undo: reverted 2 file(s): a, b” 形式的摘要。
func changeSummary(op, verb string, paths []string) string {
	return op + ": " + verb + " " + strconv.Itoa(len(paths)) + " file(s): " + joinDisplay(paths)
}

// joinDisplay 去重并转为相对当前目录的友好路径。
func joinDisplay(paths []string) string {
	seen := map[string]bool{}
	var out []string
	for _, p := range paths {
		dp := displayPath(p)
		if seen[dp] {
			continue
		}
		seen[dp] = true
		out = append(out, dp)
	}
	return strings.Join(out, ", ")
}

func displayPath(abs string) string {
	cwd, err := os.Getwd()
	if err == nil && cwd != "" {
		if rel, rerr := filepath.Rel(cwd, abs); rerr == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return filepath.ToSlash(rel)
		}
	}
	return abs
}
