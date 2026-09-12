// Package ipc 负责 ag-cui 与 ag-core 子进程之间的管道管理：
// 启动子进程、绑定 stdin/stdout 管道、stderr 日志隔离落盘。
package ipc

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"time"

	"aigentum/internal/protocol"
)

// Link 描述一条 CUI 与 Core 之间的管道连接。
type Link struct {
	CorePath  string
	LinkID    string
	ExtraArgs []string

	cmd        *exec.Cmd
	stdin      io.WriteCloser
	writer     *protocol.Writer
	reader     *protocol.Reader
	stderrFile *os.File

	closeOnce sync.Once
}

// GenerateLinkID 生成唯一的 link_id（16 字节随机 hex）。
func GenerateLinkID() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		// 极端情况下的兜底：基于 PID 与时间
		return fmt.Sprintf("link-%d-%d", os.Getpid(), time.Now().UnixNano())
	}
	return hex.EncodeToString(b)
}

// FindCoreBinary 定位 ag-core 可执行文件：优先与 ag-cui 同目录，其次 PATH。
func FindCoreBinary() (string, error) {
	exeName := "ag-core"
	if filepath.Separator == '\\' {
		exeName += ".exe"
	}
	// 1) 与当前可执行文件同目录
	if self, err := os.Executable(); err == nil {
		candidate := filepath.Join(filepath.Dir(self), exeName)
		if st, err := os.Stat(candidate); err == nil && !st.IsDir() {
			return candidate, nil
		}
	}
	// 2) PATH
	if p, err := exec.LookPath(exeName); err == nil {
		return p, nil
	}
	return "", fmt.Errorf("ag-core binary not found (looked beside ag-cui and in PATH)")
}

// Start 启动 ag-core 子进程并建立双向管道。
// stderr 重定向到临时日志文件，避免污染终端，同时保证协议输出只走 stdout。
func (l *Link) Start() error {
	args := []string{"--pipe", "--link", l.LinkID}
	args = append(args, l.ExtraArgs...)

	l.cmd = exec.Command(l.CorePath, args...)
	l.cmd.Dir, _ = os.Getwd()
	l.cmd.SysProcAttr = sysProcAttr()

	var err error
	l.stdin, err = l.cmd.StdinPipe()
	if err != nil {
		return fmt.Errorf("ipc: stdin pipe: %w", err)
	}
	stdout, err := l.cmd.StdoutPipe()
	if err != nil {
		return fmt.Errorf("ipc: stdout pipe: %w", err)
	}

	// stderr 隔离：写入日志文件
	logPath := filepath.Join(os.TempDir(), fmt.Sprintf("aigentum-core-%s.log", l.LinkID))
	l.stderrFile, err = os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		l.cmd.Stderr = io.Discard
	} else {
		l.cmd.Stderr = l.stderrFile
	}

	if err := l.cmd.Start(); err != nil {
		return fmt.Errorf("ipc: start ag-core: %w", err)
	}

	l.writer = protocol.NewWriter(l.stdin)
	l.reader = protocol.NewReader(stdout)
	return nil
}

// Send 向 Core 发送一条消息。
func (l *Link) Send(m protocol.Message) error { return l.writer.Write(m) }

// Messages 返回从 Core 读取的消息通道。
func (l *Link) Messages() <-chan protocol.Message { return l.reader.Messages() }

// StderrLogPath 返回 core stderr 日志路径（排障用）。
func (l *Link) StderrLogPath() string {
	if l.stderrFile != nil {
		return l.stderrFile.Name()
	}
	return ""
}

// Close 关闭管道并等待子进程退出。
func (l *Link) Close() error {
	var firstErr error
	l.closeOnce.Do(func() {
		if l.stdin != nil {
			if err := l.stdin.Close(); err != nil {
				firstErr = err
			}
		}
		if l.cmd != nil && l.cmd.Process != nil {
			_ = l.cmd.Process.Kill()
			_ = l.cmd.Wait()
		}
		if l.stderrFile != nil {
			_ = l.stderrFile.Close()
		}
	})
	return firstErr
}
