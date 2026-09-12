// Package status 提供任务状态的对外消费者（engine.StateSink）实现。
//
// 状态模型本身定义在 internal/protocol（TaskState / State / Phase），
// 由 internal/engine 的 Tracker 广播。本包只负责"往哪儿送"：
// 目前提供状态文件；未来的 HTTP 端点、webhook 等也放在这里。
package status

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"

	"aigentum/internal/protocol"
)

// File 把任务状态原子写入 JSON 文件，供外部进程 / 脚本轮询。
//
// 写入策略：先写同目录临时文件再 rename。POSIX 与 Windows（Go 的
// os.Rename 使用 MOVEFILE_REPLACE_EXISTING）都能原子替换，
// 读取方永远不会看到写了一半的 JSON。
//
// 进程退出后文件保留——这是排查"任务意外中断"的关键证据：
// 外部可以在事后读到中断前最后的状态与阶段。
type File struct {
	path string

	mu   sync.Mutex
	last protocol.TaskState
}

// NewFile 创建状态文件 Sink。父目录不存在时自动创建。
// path 为空是编程错误，返回 error 而非静默降级。
func NewFile(path string) (*File, error) {
	if path == "" {
		return nil, fmt.Errorf("status: empty status file path")
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, fmt.Errorf("status: resolve %q: %w", path, err)
	}
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		return nil, fmt.Errorf("status: create dir for %q: %w", abs, err)
	}
	return &File{path: abs}, nil
}

// Path 返回状态文件的绝对路径。
func (f *File) Path() string { return f.path }

// Write 原子写入最新状态。
func (f *File) Write(st protocol.TaskState) error {
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return fmt.Errorf("status: marshal state: %w", err)
	}
	data = append(data, '\n')

	f.mu.Lock()
	defer f.mu.Unlock()
	// 先记录再落盘：即使落盘失败，Last() 也反映"引擎认为的当前状态"。
	f.last = st

	tmp := f.path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return fmt.Errorf("status: write %q: %w", tmp, err)
	}
	if err := os.Rename(tmp, f.path); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("status: rename %q -> %q: %w", tmp, f.path, err)
	}
	return nil
}

// Close 实现 StateSink。刻意不删除文件：进程退出后仍需可被外部读取。
func (f *File) Close() error { return nil }

// Last 返回最后一次成功提交的状态（测试与诊断用）。
func (f *File) Last() protocol.TaskState {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.last
}

// 编译期断言：File 必须满足 engine.StateSink。
// 断言放在这里（而不是 engine 侧），保证新增 Sink 实现时不会漏接口。
var _ interface {
	Write(protocol.TaskState) error
	Close() error
} = (*File)(nil)
