//go:build !windows

package main

import (
	"os/exec"
	"syscall"
)

func isWindows() bool { return false }

func applyHiddenChildSysProc(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
}
