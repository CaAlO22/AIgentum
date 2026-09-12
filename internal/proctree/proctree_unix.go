//go:build !windows

package proctree

import (
	"fmt"
	"os"
	"syscall"
)

// killTree Unix 实现：向进程组发送 SIGKILL。
// 配合 SysProcAttr 的 Setpgid，子进程自成进程组，pgid == pid，
// 因此 kill(-pid) 会覆盖它启动的全部后代。
func killTree(pid int) error {
	if err := syscall.Kill(-pid, syscall.SIGKILL); err != nil {
		// 未成组（errno ESRCH 等）时回退到单进程终止。
		if proc, pErr := os.FindProcess(pid); pErr == nil {
			if kErr := proc.Kill(); kErr == nil {
				return nil
			}
		}
		return fmt.Errorf("proctree: kill process group %d: %v", -pid, err)
	}
	return nil
}

// SysProcAttr 子进程属性：独立进程组，隔离终端 SIGINT 并支持整组终止。
func SysProcAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Setpgid: true}
}
