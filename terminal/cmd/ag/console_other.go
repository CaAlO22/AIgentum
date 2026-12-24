//go:build !windows

package main

import (
	"os/exec"
	"syscall"
)

func freeConsole() {}

func ensureConsoleAttached() {}

func workerSysProc() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Setsid: true}
}

func cleanupTempDirCmd(dir string) *exec.Cmd {
	cmd := exec.Command("sh", "-c", `sleep 2; rm -rf -- "$1"`, "sh", dir)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	return cmd
}
