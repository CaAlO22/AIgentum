// fusion 包的子代理进程管理：以 --pipe --scoped 模式拉起子 ag-core 进程，
// 通过 JSON-Line 管道下发任务并等待完成。
package fusion

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"aigentum/internal/proctree"
	"aigentum/internal/protocol"
)

// SubProcess 描述一个运行中的子代理进程。
type SubProcess struct {
	Model     string
	Workdir   string
	ScopeFile string

	cmd        *exec.Cmd
	stdin      *protocol.Writer
	stdinPipe  io.Closer
	msgs       <-chan protocol.Message
	done       chan struct{}
	stderrPath string
}

// coreExecutable 定位当前 ag-core 可执行文件（子代理与主进程同源）。
func coreExecutable() (string, error) {
	self, err := os.Executable()
	if err != nil {
		return "", fmt.Errorf("fusion: resolve executable: %w", err)
	}
	return self, nil
}

// newSubLinkID 生成子代理 link id。
func newSubLinkID() string {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return fmt.Sprintf("sub-%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(b)
}

// LaunchSubCore 启动一个子 ag-core 进程。
// mode 为 SubModeSingle（无沙箱文件）或 SubModeFusion（强制沙箱）。
func LaunchSubCore(ctx context.Context, model, workdir string, mode SubMode, scopeFile string) (*SubProcess, error) {
	exe, err := coreExecutable()
	if err != nil {
		return nil, err
	}

	linkID := newSubLinkID()
	args := []string{"--pipe", "--link", linkID, "--scoped", "--model", model}
	cmd := exec.CommandContext(ctx, exe, args...)
	cmd.Dir = workdir
	cmd.SysProcAttr = sysProcAttr()
	// ctx 取消时连进程树一起终止（而非只杀顶层 ag-core），
	// 并给进程留出退出宽限，避免 Wait 卡在被杀进程持有的管道上。
	cmd.Cancel = proctree.NewCancel(cmd)
	cmd.WaitDelay = proctree.WaitDelay
	cmd.Env = append(os.Environ(), "AIGENTUM_SUB_MODE="+string(mode))
	if scopeFile != "" {
		cmd.Env = append(cmd.Env, "AIGENTUM_SCOPE_FILE="+scopeFile)
	}

	stdinPipe, err := cmd.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("fusion: sub stdin pipe: %w", err)
	}
	stdoutPipe, err := cmd.StdoutPipe()
	if err != nil {
		return nil, fmt.Errorf("fusion: sub stdout pipe: %w", err)
	}
	stderrPath := filepath.Join(os.TempDir(), fmt.Sprintf("aigentum-sub-%s.log", linkID))
	if f, err := os.Create(stderrPath); err == nil {
		cmd.Stderr = f
		// 文件句柄由子进程继承使用；父进程侧句柄可在进程结束后关闭
		defer f.Close()
	}

	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("fusion: start sub-core for %s: %w", model, err)
	}

	sp := &SubProcess{
		Model:      model,
		Workdir:    workdir,
		ScopeFile:  scopeFile,
		cmd:        cmd,
		stdin:      protocol.NewWriter(stdinPipe),
		stdinPipe:  stdinPipe,
		msgs:       protocol.NewReader(stdoutPipe).Messages(),
		done:       make(chan struct{}),
		stderrPath: stderrPath,
	}
	go func() {
		defer close(sp.done)
		_ = cmd.Wait()
	}()
	return sp, nil
}

// SendMission 下发任务。
func (sp *SubProcess) SendMission(mission string) error {
	return sp.stdin.Write(protocol.Message{
		Type: protocol.TypeUserInput, Content: "MISSION:\n" + mission, Timestamp: time.Now().UnixMilli(),
	})
}

// Stream 持续消费子代理消息直到 session_end / ctx 超时 / 进程退出。
// 返回最后一条完整助手消息（即子代理的总结报告）。
func (sp *SubProcess) Stream(ctx context.Context, timeout time.Duration, logger *log.Logger, onEvent func(protocol.Message)) (string, error) {
	deadline := time.After(timeout)
	var lastAssistant string
	var loopErr error

	for {
		select {
		case <-ctx.Done():
			loopErr = fmt.Errorf("cancelled")
			goto FINISH
		case <-deadline:
			loopErr = fmt.Errorf("timeout after %s", timeout)
			goto FINISH
		case <-sp.done:
			loopErr = fmt.Errorf("sub-core process exited unexpectedly")
			goto FINISH
		case m, ok := <-sp.msgs:
			if !ok {
				// 管道关闭：等待进程退出并检查退出码
				select {
				case <-sp.done:
				case <-time.After(5 * time.Second):
				}
				if sp.cmd.ProcessState != nil && sp.cmd.ProcessState.ExitCode() != 0 {
					loopErr = fmt.Errorf("sub-core exited with code %d", sp.cmd.ProcessState.ExitCode())
				}
				goto FINISH
			}
			if onEvent != nil {
				onEvent(m)
			}
			switch m.Type {
			case protocol.TypeAssistantMsg:
				if m.Content != "" {
					lastAssistant = m.Content
				}
			case protocol.TypeSessionEnd:
				goto FINISH
			case protocol.TypeError:
				loopErr = fmt.Errorf("sub-core error: %s", m.Content)
				goto FINISH
			}
		}
	}

FINISH:
	if loopErr != nil {
		return lastAssistant, fmt.Errorf("sub-agent[%s]: %w", sp.Model, loopErr)
	}
	return lastAssistant, nil
}

// Stop 终止子进程及其所有后代，并关闭 stdin 管道。
//
// 只调用 Process.Kill() 是不够的：子代理通过 shell 工具启动的构建/测试
// 进程会变成孤儿，继续运行并继续写文件——包括写到 worktree 之外。
func (sp *SubProcess) Stop() {
	if sp.cmd != nil && sp.cmd.Process != nil {
		_ = proctree.KillTree(sp.cmd.Process.Pid)
		// 兜底：进程树终止失败时，至少确保顶层进程被杀。
		_ = sp.cmd.Process.Kill()
	}
	if sp.stdinPipe != nil {
		_ = sp.stdinPipe.Close()
		sp.stdinPipe = nil
	}
}

// summarizeEvents 将子代理事件流压缩成简短 transcript（供主代理审查）。
func summarizeEvents(events []protocol.Message) string {
	var sb strings.Builder
	for _, m := range events {
		switch m.Type {
		case protocol.TypeToolCall:
			fmt.Fprintf(&sb, "[tool] %s %s\n", m.Name, truncateFor(m.Arguments, 200))
		case protocol.TypeToolResult:
			if m.IsError {
				fmt.Fprintf(&sb, "      -> ERROR: %s\n", truncateFor(m.Content, 300))
			}
		}
	}
	if sb.Len() == 0 {
		return "(no tool activity)"
	}
	return sb.String()
}

func truncateFor(s string, n int) string {
	s = strings.ReplaceAll(s, "\n", " ")
	if len(s) > n {
		return s[:n] + "..."
	}
	return s
}
