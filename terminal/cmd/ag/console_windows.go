//go:build windows

package main

import (
	"os"
	"os/exec"
	"syscall"
)

var (
	kernel32DLL          = syscall.NewLazyDLL("kernel32.dll")
	procAttachConsole    = kernel32DLL.NewProc("AttachConsole")
	procGetConsoleWindow = kernel32DLL.NewProc("GetConsoleWindow")
	procGetStdHandle     = kernel32DLL.NewProc("GetStdHandle")
)

// ag.exe 以 GUI 子系统构建（直接打开时不分配控制台窗口）。从 bash/cmd 等已有控制台的父进程
// 启动时，GUI 子系统不会自动附着父控制台，导致 __exec 无法用 raw 模式读取按键、控制台尺寸也拿不到；
// 这里仅在当前进程没有控制台且父进程有控制台时附着上去。从 Explorer/快捷方式启动时父进程没有控制台，
// AttachConsole 失败，保持无窗口、无控制台。
func ensureConsoleAttached() {
	if h, _, _ := procGetConsoleWindow.Call(); h != 0 {
		return
	}
	inOK := validStdHandle(0xFFFFFFF6)
	outOK := validStdHandle(0xFFFFFFF5)
	errOK := validStdHandle(0xFFFFFFF4)
	if r, _, _ := procAttachConsole.Call(0xFFFFFFFF); r == 0 {
		return
	}
	// Go 在进程启动时用当时（无效）的标准句柄初始化了 os.Stdin/Stdout/Stderr，
	// AttachConsole 更新的是进程级 GetStdHandle。必须用附着后的句柄重建 os.File，
	// 否则助手输出会写到无效句柄被丢弃、__exec 也无法以 raw 模式读取控制台输入。
	if !inOK {
		if h := stdHandleVal(0xFFFFFFF6); h != 0 && h != ^uintptr(0) {
			os.Stdin = os.NewFile(h, "CONIN$")
		}
	}
	if !outOK {
		if h := stdHandleVal(0xFFFFFFF5); h != 0 && h != ^uintptr(0) {
			os.Stdout = os.NewFile(h, "CONOUT$")
		}
	}
	if !errOK {
		if h := stdHandleVal(0xFFFFFFF4); h != 0 && h != ^uintptr(0) {
			os.Stderr = os.NewFile(h, "CONOUT$")
		}
	}
}

func stdHandleVal(which uintptr) uintptr {
	h, _, _ := procGetStdHandle.Call(which)
	return h
}

func validStdHandle(which uintptr) bool {
	h := stdHandleVal(which)
	return h != 0 && h != ^uintptr(0)
}

func freeConsole() {
	k32 := syscall.NewLazyDLL("kernel32.dll")
	p := k32.NewProc("FreeConsole")
	_, _, _ = p.Call()
}

func workerSysProc() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{CreationFlags: syscall.CREATE_NEW_PROCESS_GROUP}
}

func cleanupTempDirCmd(dir string) *exec.Cmd {
	cmd := exec.Command("cmd.exe", "/d", "/c",
		`ping -n 3 127.0.0.1 >nul 2>&1 & rmdir /s /q "`+dir+`"`)
	cmd.SysProcAttr = &syscall.SysProcAttr{
		CreationFlags: syscall.CREATE_NEW_PROCESS_GROUP | 0x00000008, // DETACHED_PROCESS
	}
	return cmd
}
