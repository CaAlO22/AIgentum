// Package cui 提供 ag-cui 前端的终端渲染组件：
// ANSI 样式（ansi.go）、显示宽度与文本格式化（text.go）、
// 滑动窗口速率计（meter.go）、瞬态状态行（statusline.go）、
// 两行滚动思考窗口（zone.go）、流式 Markdown 渲染器（markdown.go）
// 与事件提示音（sound.go）。
//
// 组件均为无锁设计，由上层 ui 状态机串行调用（持锁）。
package cui

import "strconv"

// ANSI 转义序列与样式常量。
const (
	Reset     = "\x1b[0m"
	Bold      = "\x1b[1m"
	Dim       = "\x1b[2m"
	Italic    = "\x1b[3m"
	Underline = "\x1b[4m"
	Strike    = "\x1b[9m"
	Red       = "\x1b[31m"
	Green     = "\x1b[32m"
	Yellow    = "\x1b[33m"
	Magenta   = "\x1b[35m"
	Cyan      = "\x1b[36m"

	EraseLine  = "\x1b[2K" // 擦除整行
	EraseBelow = "\x1b[J"  // 擦除光标至屏幕末尾
)

// CursorUp 返回光标上移 n 行的转义序列。
func CursorUp(n int) string {
	if n <= 0 {
		return ""
	}
	return "\x1b[" + strconv.Itoa(n) + "A"
}

// CursorDown 返回光标下移 n 行的转义序列（屏幕底端不滚动）。
func CursorDown(n int) string {
	if n <= 0 {
		return ""
	}
	return "\x1b[" + strconv.Itoa(n) + "B"
}
