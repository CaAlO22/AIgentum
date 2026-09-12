//go:build !windows

package fusion

import (
	"syscall"

	"aigentum/internal/proctree"
)

// sysProcAttr 子代理进程独享进程组：既隔离终端 SIGINT，
// 也让 proctree 能够用 kill(-pgid) 一次性终止整棵进程树。
func sysProcAttr() *syscall.SysProcAttr {
	return proctree.SysProcAttr()
}
