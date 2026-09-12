//go:build windows

// raw_windows.go：Windows 控制台的原始输入模式与系统集成：
// 行编辑所需的 raw 模式（关闭行缓冲/回显，保留 Ctrl+C 信号路径）、
// 剪贴板图像/文本读取与系统文件选择对话框（经 PowerShell 承载）。
package main

import (
	"fmt"
	"os"
	"os/exec"
	"strings"
	"unsafe"
)

// 输入模式标志（GetConsoleMode/SetConsoleMode，stdin 句柄）。
const (
	enableLineInput = 0x0002
	enableEchoInput = 0x0004
	enableVTInput   = 0x0200 // ENABLE_VIRTUAL_TERMINAL_INPUT
)

// makeRaw 把控制台输入切换为原始模式：关闭行缓冲与本地回显
// （由行编辑器自行回显），关闭 VT 输入（方向键以 0xE0 前缀送达，
// 与 ESC 键明确区分，双击 ESC 打断才不会被误触发）。
// 保留 ENABLE_PROCESSED_INPUT：Ctrl+C 仍走信号路径（取消/退出）。
// 返回恢复函数；stdin 不是控制台（管道/重定向）时返回错误。
func makeRaw() (func(), error) {
	h := os.Stdin.Fd()
	var mode uint32
	if r, _, _ := procGetConsoleMode.Call(h, uintptr(unsafe.Pointer(&mode))); r == 0 {
		return nil, fmt.Errorf("stdin is not an interactive console")
	}
	old := mode
	mode &^= enableLineInput | enableEchoInput | enableVTInput
	if r, _, _ := procSetConsoleMode.Call(h, uintptr(mode)); r == 0 {
		return nil, fmt.Errorf("SetConsoleMode failed")
	}
	return func() { procSetConsoleMode.Call(h, uintptr(old)) }, nil
}

// runPS 执行一段 PowerShell 脚本并返回 stdout（强制 UTF-8 编码，
// 避免中文经重定向管道时按本地代码页乱码）。
func runPS(script string) (string, error) {
	cmd := exec.Command("powershell.exe", "-STA", "-NoProfile", "-Command",
		"[Console]::OutputEncoding=[System.Text.Encoding]::UTF8; "+script)
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("powershell failed: %w", err)
	}
	return string(out), nil
}

// clipboardImage 读取剪贴板图像，保存为临时 PNG 文件。
// 返回 (png 字节, 尺寸描述 "WxH", 是否成功)。
func clipboardImage() ([]byte, string, bool) {
	out, err := runPS(
		`Add-Type -AssemblyName System.Windows.Forms;` +
			`$i = [System.Windows.Forms.Clipboard]::GetImage();` +
			`if ($i -ne $null) {` +
			`  $f = [System.IO.Path]::Combine([System.IO.Path]::GetTempPath(), "aigentum-clip.png");` +
			`  $i.Save($f, [System.Drawing.Imaging.ImageFormat]::Png);` +
			`  Write-Output "$f|$($i.Width)x$($i.Height)"` +
			`} else { Write-Output "" }`)
	if err != nil {
		return nil, "", false
	}
	out = strings.TrimRight(out, "\r\n")
	if out == "" || !strings.Contains(out, "|") {
		return nil, "", false
	}
	path, dims, _ := strings.Cut(out, "|")
	data, err := os.ReadFile(path)
	if err != nil || len(data) == 0 {
		return nil, "", false
	}
	_ = os.Remove(path)
	return data, dims, true
}

// clipboardText 读取剪贴板文本。
func clipboardText() (string, bool) {
	out, err := runPS(`$t = Get-Clipboard -Raw; if ($t) { Write-Output $t } else { Write-Output "" }`)
	if err != nil {
		return "", false
	}
	return strings.TrimRight(out, "\r\n"), true
}

// pickFile 弹出系统文件选择对话框，返回所选路径（空串=取消）。
func pickFile() (string, error) {
	out, err := runPS(
		`Add-Type -AssemblyName System.Windows.Forms;` +
			`$d = New-Object System.Windows.Forms.OpenFileDialog;` +
			`if ($d.ShowDialog() -eq [System.Windows.Forms.DialogResult]::OK) { [Console]::Out.Write($d.FileName) }`)
	if err != nil {
		return "", fmt.Errorf("open dialog failed: %w", err)
	}
	return strings.TrimSpace(out), nil
}
