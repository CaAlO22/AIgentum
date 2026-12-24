//go:build windows

package main

import (
	"os/exec"
	"syscall"
)

func isWindows() bool { return true }

func applyHiddenChildSysProc(cmd *exec.Cmd) {
	// CREATE_NO_WINDOW：子进程 ag.exe 是无窗口后台启动器，不分配控制台宿主窗口。
	cmd.SysProcAttr = &syscall.SysProcAttr{
		CreationFlags: 0x08000000,
		HideWindow:    true,
	}
}
