// zone.go：思考窗口 —— 屏幕末尾固定两行的原地刷新区域。
// 两行均为思考文本的滚动尾部；速度/上下文/耗时状态拼接在第二行行尾，
// 整个窗口只占两行。Open 后立即显示占位与状态（默认打开），
// Collapse 折叠为一行耗时摘要。
package cui

import (
	"fmt"
	"io"
	"strings"
	"time"
)

// zoneRedrawInterval 思考区重绘节流间隔。
const zoneRedrawInterval = 80 * time.Millisecond

// zoneTrivialCollapse 无思考内容且耗时不足该值时，折叠不留摘要行。
const zoneTrivialCollapse = time.Second

// ThinkZone 思考窗口。非并发安全，由上层 ui 状态机串行调用。
type ThinkZone struct {
	w       io.Writer
	width   func() int    // 终端宽度（列），可为 nil（回落 80）
	meter   *Meter        // 思考输出速率
	ctxText func() string // 上下文占用文本，如 "41.3k/265k"

	opened   bool
	drawn    bool
	start    time.Time
	buf      strings.Builder
	lastDraw time.Time
}

// NewThinkZone 创建思考窗口。
func NewThinkZone(w io.Writer, width func() int, meter *Meter, ctxText func() string) *ThinkZone {
	return &ThinkZone{w: w, width: width, meter: meter, ctxText: ctxText}
}

// Opened 返回窗口是否处于打开状态。
func (z *ThinkZone) Opened() bool { return z.opened }

// Open 打开窗口（幂等）：重置计时与计数，并立即绘制占位。
func (z *ThinkZone) Open() {
	if z.opened {
		return
	}
	z.opened = true
	z.drawn = false
	z.start = time.Now()
	z.buf.Reset()
	z.meter.Reset()
	Debugf("zone: open (drawn=%v)", z.drawn)
	z.Draw(true)
}

// Feed 追加思考增量（节流重绘；首段内容强制绘制，
// 让占位状态立即被真实思考文本替换）。
func (z *ThinkZone) Feed(s string) {
	first := z.buf.Len() == 0
	z.buf.WriteString(s)
	z.meter.Add(len(s))
	Debugf("zone: feed %d bytes (total=%d, first=%v)", len(s), z.buf.Len(), first)
	z.Draw(first)
}

// Draw 重绘窗口。force 为 true 时跳过节流（计时/上下文刷新用）。
func (z *ThinkZone) Draw(force bool) {
	if !z.opened {
		return
	}
	now := time.Now()
	if !force && now.Sub(z.lastDraw) < zoneRedrawInterval {
		Debugf("zone: draw throttled (force=%v)", force)
		return
	}
	z.lastDraw = now
	z.draw(now)
}

// draw 实际绘制两行：先回到行首擦除旧行再写内容（先擦后写，
// 保证内容不被擦掉），光标停在第二行末尾，便于下一次上移重绘或折叠。
func (z *ThinkZone) draw(now time.Time) {
	cols := 76
	if z.width != nil {
		cols = z.width() - 4 // 左侧缩进与右侧安全余量
	}
	if cols < 30 {
		cols = 30
	}

	// 状态文本：速度 · 上下文 · 耗时（窄终端逐级降级）。
	speed := SpeedText(z.meter.Rate())
	dur := DurText(now.Sub(z.start))
	status := speed + " · ctx " + z.ctxText() + " · " + dur
	b2 := cols - StringWidth(status) - 4
	if b2 < 12 {
		status = speed + " · " + dur
		b2 = cols - StringWidth(status) - 4
	}
	if b2 < 12 {
		status = speed
		b2 = cols - StringWidth(status) - 4
	}
	if b2 < 8 {
		b2 = 8
	}

	l1, l2 := "", ""
	if text := z.buf.String(); text == "" {
		l1 = "thinking…" // 默认打开时的占位
	} else {
		var trunc bool
		l1, l2, trunc = splitTail(text, cols, b2)
		if trunc {
			l1 = "..." + l1
		}
	}
	sep := ""
	if l2 != "" {
		sep = " · "
	}

	if z.drawn {
		fmt.Fprint(z.w, CursorUp(1)+"\r")
	}
	Debugf("zone: draw l1=%q l2=%q status=%q (repaint=%v)", l1, l2, status, z.drawn)
	fmt.Fprint(z.w, Dim+
		"\r"+EraseLine+"  "+l1+"\r\n"+
		"\r"+EraseLine+"  "+l2+sep+status+Reset)
	z.drawn = true
}

// Collapse 折叠窗口：擦除两行，视情况留一行耗时摘要。
// 返回是否输出了摘要行（调用方据此决定正文前的空行）。
func (z *ThinkZone) Collapse() bool {
	if !z.opened {
		return false
	}
	elapsed := time.Since(z.start)
	Debugf("zone: collapse elapsed=%s buf=%d drawn=%v", elapsed.Round(time.Millisecond), z.buf.Len(), z.drawn)
	if z.drawn {
		fmt.Fprint(z.w, CursorUp(1)+"\r"+EraseBelow)
	}
	summary := false
	if z.buf.Len() > 0 || elapsed >= zoneTrivialCollapse {
		fmt.Fprintln(z.w, Dim+fmt.Sprintf("  ~ thought %.1fs", elapsed.Seconds())+Reset)
		summary = true
	}
	z.opened = false
	z.drawn = false
	z.buf.Reset()
	z.meter.Reset()
	return summary
}
