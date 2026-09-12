//go:build !windows

package ipc

import "syscall"

// sysProcAttr 让子进程独享进程组，避免终端 Ctrl+C 信号直接传导到 ag-core。
func sysProcAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Setpgid: true}
}
