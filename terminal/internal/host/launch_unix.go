//go:build !windows

package host

import (
	"os/exec"
	"syscall"
)

func applyLaunchSysProc(cmd *exec.Cmd, wait bool) {
	if !wait {
		cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	}
}

func applyNoWindowSysProc(cmd *exec.Cmd) {}
