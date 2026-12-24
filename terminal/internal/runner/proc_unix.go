//go:build !windows

package runner

import (
	"os/exec"
	"syscall"
)

func configureSysProc(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

func newTreeKiller(cmd *exec.Cmd) (kill func(), cleanup func()) {
	kill = func() {
		pid := cmd.Process.Pid
		// 仅杀本命令所在进程组，绝不按进程名全局结束其他实例
		_ = syscall.Kill(-pid, syscall.SIGKILL)
		_ = cmd.Process.Kill()
	}
	return kill, func() {}
}
