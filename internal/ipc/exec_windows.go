//go:build windows

package ipc

import "syscall"

// sysProcAttr 让子进程独享进程组：控制台 Ctrl+C 事件不会直接杀死 ag-core，
// 由 ag-cui 通过协议发送 cancel 实现优雅取消。
func sysProcAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{CreationFlags: syscall.CREATE_NEW_PROCESS_GROUP}
}
