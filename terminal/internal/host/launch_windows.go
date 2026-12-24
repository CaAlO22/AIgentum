//go:build windows

package host

import (
	"os/exec"
	"syscall"
)

func applyLaunchSysProc(cmd *exec.Cmd, wait bool) {
	// wezterm-gui.exe 是 GUI 子系统程序，不会创建新控制台窗口。
	// CREATE_NEW_PROCESS_GROUP 使其与调用方 Ctrl+C 信号隔离。
	cmd.SysProcAttr = &syscall.SysProcAttr{
		CreationFlags: syscall.CREATE_NEW_PROCESS_GROUP,
	}
}

func applyNoWindowSysProc(cmd *exec.Cmd) {
	// CREATE_NO_WINDOW 防止无控制台父进程拉起控制台子系统程序时弹出独立终端窗口。
	const createNoWindow = 0x08000000
	cmd.SysProcAttr = &syscall.SysProcAttr{
		CreationFlags: createNoWindow,
		HideWindow:    true,
	}
}
