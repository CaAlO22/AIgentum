// text.go：终端显示宽度计算与 UI 文本格式化工具。
package cui

import (
	"fmt"
	"strings"
	"time"
)

// runeWidth 估算字符显示宽度（东亚全角字符占 2 列）。
func runeWidth(r rune) int {
	switch {
	case r >= 0x1100 && r <= 0x115F, // 谚文字母
		r >= 0x2E80 && r <= 0x303E, // CJK 部首与符号
		r >= 0x3041 && r <= 0x33FF, // 假名 / 注音 / CJK 补充
		r >= 0x3400 && r <= 0x4DBF, // CJK 扩展 A
		r >= 0x4E00 && r <= 0x9FFF, // CJK 统一表意
		r >= 0xA000 && r <= 0xA4CF,
		r >= 0xAC00 && r <= 0xD7A3, // 谚文音节
		r >= 0xF900 && r <= 0xFAFF, // CJK 兼容
		r >= 0xFE30 && r <= 0xFE4F,
		r >= 0xFF00 && r <= 0xFF60, // 全角形式
		r >= 0xFFE0 && r <= 0xFFE6:
		return 2
	default:
		return 1
	}
}

// StringWidth 返回去除 ANSI 转义序列后的显示宽度。
func StringWidth(s string) int {
	w := 0
	esc := false
	for _, r := range s {
		if esc {
			if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') {
				esc = false
			}
			continue
		}
		if r == 0x1b {
			esc = true
			continue
		}
		w += runeWidth(r)
	}
	return w
}

// SpeedText 格式化输出速度，未测得时显示占位符。
func SpeedText(v float64) string {
	if v < 0.05 {
		return "-- tok/s"
	}
	return fmt.Sprintf("%.1f tok/s", v)
}

// DurText 格式化耗时，如 "12s"、"3m5s"。
func DurText(d time.Duration) string {
	s := int(d.Seconds())
	if s < 60 {
		return fmt.Sprintf("%ds", s)
	}
	return fmt.Sprintf("%dm%ds", s/60, s%60)
}

// FmtTok 格式化 token 数：整千显示为整数 k，否则保留一位小数。
func FmtTok(n int) string {
	if n >= 1000 {
		if n%1000 == 0 {
			return fmt.Sprintf("%dk", n/1000)
		}
		return fmt.Sprintf("%.1fk", float64(n)/1000)
	}
	return fmt.Sprintf("%d", n)
}

// splitTail 将文本（空白折叠为单空格、剔除控制字符）截取为至多两行、
// 显示宽度分别不超过 w1/w2 的尾部片段，供两行滚动窗口使用。
// truncated 表示发生了截断（调用方需为第一行加 "..." 前缀）。
func splitTail(s string, w1, w2 int) (line1, line2 string, truncated bool) {
	if w1 < 4 {
		w1 = 4
	}
	if w2 < 4 {
		w2 = 4
	}
	var clean []rune
	for _, r := range strings.Join(strings.Fields(s), " ") {
		if r >= 0x20 && r != 0x7f {
			clean = append(clean, r)
		}
	}
	total := 0
	for _, r := range clean {
		total += runeWidth(r)
	}
	keep := w1 + w2
	if total > keep {
		truncated = true
		keep -= 3 // "..." 前缀占用第一行
	}
	if total > keep {
		drop := total - keep
		i := 0
		for drop > 0 && i < len(clean) {
			drop -= runeWidth(clean[i])
			i++
		}
		clean = clean[i:]
	}
	eff1 := w1
	if truncated {
		eff1 = w1 - 3 // 预留 "..." 前缀
	}
	w := 0
	split := len(clean)
	for i, r := range clean {
		rw := runeWidth(r)
		if w+rw > eff1 {
			split = i
			break
		}
		w += rw
	}
	return string(clean[:split]), string(clean[split:]), truncated
}
