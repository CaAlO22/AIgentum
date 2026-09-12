//go:build windows

package proctree

import (
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"syscall"
)

// killTree Windows 实现：taskkill /T /F 递归终止进程树。
// 这是不引入 cgo 的前提下，唯一可靠的杀树方式（Job Object 需要在
// 进程创建时绑定，而 exec.Cmd 的 SysProcAttr 不暴露该能力）。
func killTree(pid int) error {
	cmd := exec.Command("taskkill", "/PID", strconv.Itoa(pid), "/T", "/F")
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	if out, err := cmd.CombinedOutput(); err != nil {
		// taskkill 对已退出的进程会报错，此时无需再处理；
		// 其它情况回退到单进程 Kill，至少保证顶层进程被终止。
		if proc, pErr := os.FindProcess(pid); pErr == nil {
			if kErr := proc.Kill(); kErr == nil {
				return nil
			}
		}
		return fmt.Errorf("proctree: taskkill %d: %v (%s)", pid, err, string(out))
	}
	return nil
}

// SysProcAttr 子进程属性：独立进程组，隔离终端 Ctrl+C 事件。
func SysProcAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{CreationFlags: syscall.CREATE_NEW_PROCESS_GROUP}
}
