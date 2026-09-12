//go:build windows

package main

import (
	"os"
	"syscall"
	"unsafe"
)

var (
	kernel32                       = syscall.NewLazyDLL("kernel32.dll")
	procGetConsoleMode             = kernel32.NewProc("GetConsoleMode")
	procSetConsoleMode             = kernel32.NewProc("SetConsoleMode")
	procGetConsoleScreenBufferInfo = kernel32.NewProc("GetConsoleScreenBufferInfo")
)

// enableVirtualTerminalProcessing 启用 VT100 转义序列解析。
const enableVirtualTerminalProcessing = 0x0004

type coordT struct{ X, Y int16 }
type smallRectT struct{ Left, Top, Right, Bottom int16 }

type consoleScreenBufferInfoT struct {
	Size              coordT
	CursorPosition    coordT
	Attributes        uint16
	Window            smallRectT
	MaximumWindowSize coordT
}

// initTerminal 启用 Windows 控制台的 VT 处理，保证 ANSI 颜色与光标控制生效。
func initTerminal() {
	h := os.Stdout.Fd()
	var mode uint32
	if r, _, _ := procGetConsoleMode.Call(h, uintptr(unsafe.Pointer(&mode))); r != 0 {
		mode |= enableVirtualTerminalProcessing
		procSetConsoleMode.Call(h, uintptr(mode))
	}
}

// terminalWidth 返回控制台可见宽度（列数），失败时回落 80。
func terminalWidth() int {
	h := os.Stdout.Fd()
	var info consoleScreenBufferInfoT
	if r, _, _ := procGetConsoleScreenBufferInfo.Call(h, uintptr(unsafe.Pointer(&info))); r != 0 {
		if w := int(info.Window.Right - info.Window.Left + 1); w > 0 {
			return w
		}
	}
	return 80
}

// terminalHeight 返回控制台可见高度（行数），失败时回落 24。
func terminalHeight() int {
	h := os.Stdout.Fd()
	var info consoleScreenBufferInfoT
	if r, _, _ := procGetConsoleScreenBufferInfo.Call(h, uintptr(unsafe.Pointer(&info))); r != 0 {
		if ht := int(info.Window.Bottom - info.Window.Top + 1); ht > 0 {
			return ht
		}
	}
	return 24
}
