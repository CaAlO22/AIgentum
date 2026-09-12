//go:build !windows

package main

// initTerminal 非 Windows 平台无需额外初始化（终端默认支持 ANSI）。
func initTerminal() {}

// terminalWidth 返回终端宽度；无依赖实现回落 80。
func terminalWidth() int  { return 80 }
func terminalHeight() int { return 24 }
