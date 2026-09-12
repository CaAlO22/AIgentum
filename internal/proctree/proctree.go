// Package proctree 提供进程树终止能力。
//
// 场景：子代理通过 shell 工具启动构建/测试进程，超时或取消时需要连孙进程
// 一起终止。Go 的 Process.Kill() 只杀直接子进程，被启动的 cmd.exe / sh
// 及其孙进程会变成孤儿，继续运行并继续写文件。
package proctree

import (
	"fmt"
	"os/exec"
	"time"
)

// KillTree 终止指定 pid 及其所有后代进程。
//
// 策略：
//   - Windows：taskkill /T /F（递归杀进程树），失败时回退到单进程 Kill。
//   - Unix：把进程放进独立进程组后 kill(-pgid)（见 SysProcAttr）；
//     未成组时回退到单进程 Kill。
func KillTree(pid int) error {
	if pid <= 0 {
		return fmt.Errorf("proctree: invalid pid %d", pid)
	}
	return killTree(pid)
}

// NewCancel 返回一个 exec.Cmd 的 Cancel 钩子，用于 CommandContext：
// 上下文取消时连进程树一起终止，而不是只杀顶层进程。
func NewCancel(cmd *exec.Cmd) func() error {
	return func() error {
		if cmd.Process == nil {
			return nil
		}
		return KillTree(cmd.Process.Pid)
	}
}

// WaitDelay 进程树收到终止信号后，等待其退出的宽限时间。
// 超过则关闭与被杀进程通信的管道句柄，让 Wait 返回。
const WaitDelay = 5 * time.Second
