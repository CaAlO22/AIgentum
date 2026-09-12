//go:build windows

package fusion

import (
	"syscall"

	"aigentum/internal/proctree"
)

// sysProcAttr 子代理进程独享进程组，隔离终端 Ctrl+C 事件。
func sysProcAttr() *syscall.SysProcAttr {
	return proctree.SysProcAttr()
}
