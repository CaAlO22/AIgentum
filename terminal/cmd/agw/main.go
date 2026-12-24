package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

func main() {
	os.Exit(run(os.Args[1:]))
}

func agBinaryName() string {
	if isWindows() {
		return "ag.exe"
	}
	return "ag"
}

func run(args []string) int {
	exe, err := os.Executable()
	if err != nil {
		fmt.Fprintf(os.Stderr, "无法定位 agw 可执行文件: %v\n", err)
		return 1
	}
	if real, err := filepath.EvalSymlinks(exe); err == nil {
		exe = real
	}
	agBin := filepath.Join(filepath.Dir(exe), agBinaryName())
	if _, err := os.Stat(agBin); err != nil {
		fmt.Fprintf(os.Stderr, "未找到同目录 ag 主程序: %s\n", agBin)
		return 1
	}

	cmd := exec.Command(agBin, args...)
	cmd.Dir, _ = os.Getwd()
	devNull, err := os.OpenFile(os.DevNull, os.O_RDWR, 0)
	if err != nil {
		fmt.Fprintf(os.Stderr, "打开空设备失败: %v\n", err)
		return 1
	}
	defer devNull.Close()
	cmd.Stdin = devNull
	cmd.Stdout = devNull
	cmd.Stderr = devNull
	applyHiddenChildSysProc(cmd)

	if err := cmd.Start(); err != nil {
		fmt.Fprintf(os.Stderr, "启动 ag 失败: %v\n", err)
		return 1
	}
	if hasWaitArg(args) {
		err := cmd.Wait()
		if err != nil {
			return 1
		}
		return 0
	}
	_ = cmd.Process.Release()
	return 0
}

func hasWaitArg(args []string) bool {
	for _, a := range args {
		if a == "--wait" || a == "-wait" || strings.HasPrefix(a, "--wait=") {
			return true
		}
	}
	return false
}
