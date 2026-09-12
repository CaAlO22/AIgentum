// markdown.go：流式 Markdown → ANSI 终端渲染器（活动行模式）。
//
// 目标是"真流式"：任何时刻屏幕上都能看到最新内容，而不是等换行
// 或整段结束才输出。为此把输出分为两类：
//
//   - 落定行（commit）：完整行按块级/行内规则渲染后立即输出并换行，
//     之后不再改动；
//   - 活动区（live）：尚未完成的行（尾部增量、行内标记未闭合而
//     挂起的段落行）实时"原位重绘"——光标上移到活动区顶部，逐行
//     擦写；行完成后擦除活动区、以最终样式落定。活动区末尾拼接
//     瞬态状态行（实时速度/上下文），随重绘一并刷新。
//
// 活动区行数受终端高度限制，超出时只显示尾部（顶部 "…" 提示行）；
// 落定时输出完整内容，因此截断纯视觉、不丢字。
//
// 流式安全：渲染永远不超前于已到达的内容；行内标记（**、` 等）
// 未闭合时挂起该行并与后续行合并重试（软换行按 CommonMark 视为
// 空格），段落结束（空行）或 Flush 时按原文兜底，不重复、不丢失。
//
// 支持的块级语法：标题、代码围栏、引用、无序/有序/任务列表、
// 分隔线、表格行（原样透传）；行内语法：粗体、斜体、删除线、
// 行内代码、链接与反斜杠转义。
package cui

import (
	"fmt"
	"io"
	"strings"
	"time"
	"unicode"
)

// livePaintInterval 活动区重绘节流（约 25fps，避免高频增量全量重绘）。
const livePaintInterval = 40 * time.Millisecond

// fallbackLiveRows 终端高度不可用时活动区的最大行数。
const fallbackLiveRows = 22

// MarkdownRenderer 流式 Markdown 渲染器。非并发安全，由上层串行调用。
type MarkdownRenderer struct {
	w      io.Writer
	width  func() int    // 终端宽度（列），可为 nil
	height func() int    // 终端高度（行），可为 nil
	status func() string // 活动区末尾的瞬态状态文本（实时速度等），可为 nil

	buf     string   // 未完成行的原始文本（不含换行）
	held    []string // 行内标记未闭合而挂起的段落行
	inFence bool     // 代码围栏内
	fenceCh rune     // 围栏字符（'`' 或 '~'）
	wrote   bool     // 是否已产生任何输出

	liveRows  int       // 屏幕上活动区占用的可视行数（0 = 无）
	lastPaint time.Time // 活动区重绘节流基准
}

// NewMarkdownRenderer 创建渲染器。width/height/status 均可为 nil。
func NewMarkdownRenderer(w io.Writer, width, height func() int, status func() string) *MarkdownRenderer {
	return &MarkdownRenderer{w: w, width: width, height: height, status: status}
}

// WroteAny 返回是否已输出过内容（区分“无输出消息”与流式消息）。
func (r *MarkdownRenderer) WroteAny() bool { return r.wrote }

// Write 追加一段流式增量：完成行立即落定，尾部增量进入活动区。
func (r *MarkdownRenderer) Write(delta string) {
	r.buf += delta
	Debugf("md: write %d bytes (buf=%d, held=%d, liveRows=%d)", len(delta), len(r.buf), len(r.held), r.liveRows)
	for {
		i := strings.IndexByte(r.buf, '\n')
		if i < 0 {
			break
		}
		line := strings.TrimRight(r.buf[:i], " \t\r")
		r.buf = r.buf[i+1:]
		r.line(line)
	}
	if r.buf != "" {
		r.renderLive(false)
	}
}

// RefreshLive 强制重绘活动区（tick 刷新速度等瞬态状态用）。
func (r *MarkdownRenderer) RefreshLive() {
	Debugf("md: refreshLive (tick, liveRows=%d)", r.liveRows)
	r.renderLive(true)
}

// Flush 结束当前消息：残余缓冲与挂起行按原文兜底输出，擦除活动区。
func (r *MarkdownRenderer) Flush() {
	Debugf("md: flush (buf=%d, held=%d, liveRows=%d)", len(r.buf), len(r.held), r.liveRows)
	if r.buf != "" {
		line := strings.TrimRight(r.buf, " \t\r")
		r.buf = ""
		r.line(line)
	}
	r.flushHeld()
	r.inFence = false
	r.eraseLive()
}

func (r *MarkdownRenderer) out(s string) { fmt.Fprint(r.w, s) }

// commit 落定一行：擦除活动区后输出最终样式并换行。
// 先回行首擦整行再写内容（先擦后写），避免 EraseLine 抹掉刚写的内容。
func (r *MarkdownRenderer) commit(styled string) {
	r.eraseLive()
	Debugf("md: commit %q", truncatePlain(styled, 60))
	if styled != "" {
		r.wrote = true
	}
	r.out("\r" + EraseLine + styled + "\n")
}

// line 处理一条完整行（不含换行符）。
func (r *MarkdownRenderer) line(line string) {
	if r.inFence {
		if isFenceClose(line, r.fenceCh) {
			r.inFence = false
			r.commit("") // 围栏结束，空行落定
			return
		}
		r.commit(Cyan + line + Reset) // 围栏内容原样落定
		return
	}
	if line == "" {
		r.flushHeld()
		r.commit("") // 段落分隔
		return
	}
	if ch, ok := fenceOpen(line); ok {
		r.flushHeld()
		r.inFence = true
		r.fenceCh = ch
		r.commit("") // 围栏起始行留空
		return
	}
	if t, ok := headingText(line); ok {
		r.flushHeld()
		styled, _ := renderInline(t, styleState{})
		r.commit(Bold + Cyan + styled + Reset)
		return
	}
	if isHr(line) {
		r.flushHeld()
		w := 40
		if r.width != nil {
			w = r.width() - 2
			if w > 60 {
				w = 60
			}
			if w < 20 {
				w = 20
			}
		}
		r.commit(Dim + strings.Repeat("─", w) + Reset)
		return
	}
	if level, text, ok := quoteText(line); ok {
		r.flushHeld()
		styled, _ := renderInline(text, styleState{dim: true})
		r.commit(Dim + strings.Repeat("│ ", level) + styled + Reset)
		return
	}
	if ind, ordered, marker, text, ok := listParts(line); ok {
		r.flushHeld()
		var bullet string
		if task, t, isTask := taskText(text); isTask {
			text = t
			bullet = Dim + "[" + task + "]" + Reset + " "
		} else if ordered {
			bullet = marker + " "
		} else {
			bullet = Cyan + "•" + Reset + " "
		}
		styled, _ := renderInline(text, styleState{})
		r.commit(strings.Repeat("  ", ind) + bullet + styled)
		return
	}
	if strings.HasPrefix(line, "|") {
		r.flushHeld()
		r.commit(line) // 表格行原样输出，保持对齐
		return
	}
	r.paragraph(line)
}

// paragraph 处理段落行：行内标记闭合则落定，否则挂起并进入活动区。
func (r *MarkdownRenderer) paragraph(line string) {
	if len(r.held) == 0 {
		if styled, ok := renderInline(line, styleState{}); ok {
			r.commit(styled)
			return
		}
		r.held = []string{line}
	} else {
		cand := strings.Join(r.held, " ") + " " + line
		if styled, ok := renderInline(cand, styleState{}); ok {
			r.held = nil
			r.commit(styled)
			return
		}
		r.held = append(r.held, line)
	}
	r.renderLive(false)
}

// flushHeld 按原文落定挂起行（未闭合标记不做样式渲染，避免丢字）。
func (r *MarkdownRenderer) flushHeld() {
	if len(r.held) == 0 {
		return
	}
	r.commit(strings.Join(r.held, " "))
	r.held = nil
}

// ---- 活动区（live-line）渲染 ----

// renderLive 原位重绘活动区。force 为 true 时跳过节流。
func (r *MarkdownRenderer) renderLive(force bool) {
	cols := r.cols()
	rows := r.pendingRows(cols)
	if s := r.statusText(cols); s != "" {
		rows = append(rows, s)
	}
	if len(rows) == 0 && r.liveRows == 0 {
		Debugf("md: live skip (no rows)")
		return
	}
	now := time.Now()
	if !force && now.Sub(r.lastPaint) < livePaintInterval {
		Debugf("md: live throttled (rows=%d, liveRows=%d)", len(rows), r.liveRows)
		return
	}
	r.lastPaint = now

	// 超出活动区容量：只保留尾部，顶部以 "…" 提示行占位（纯视觉截断）。
	capped := false
	if max := r.maxLiveRows(); len(rows) > max {
		capped = true
		rows = append([]string{Dim + "…" + Reset}, rows[len(rows)-max+1:]...)
	}

	Debugf("md: live PAINT rows=%d capped=%v liveRows(before)=%d first=%q last=%q",
		len(rows), capped, r.liveRows, truncatePlain(rows[0], 30), truncatePlain(rows[len(rows)-1], 30))
	r.eraseLive()
	for i, row := range rows {
		// 先擦后写：EraseLine 擦整行，必须放在内容之前，否则抹掉刚写的内容
		r.out("\r" + EraseLine + row)
		if i < len(rows)-1 {
			r.out("\r\n")
		}
	}
	r.liveRows = len(rows)
	if len(rows) > 0 {
		r.wrote = true
	}
}

// eraseLive 擦除屏幕上的活动区，光标回到活动区首行行首。
func (r *MarkdownRenderer) eraseLive() {
	if r.liveRows == 0 {
		return
	}
	Debugf("md: ERASE %d rows (cursor up %d)", r.liveRows, r.liveRows-1)
	r.out("\r" + CursorUp(r.liveRows-1))
	for i := 0; i < r.liveRows; i++ {
		r.out(EraseLine)
		if i < r.liveRows-1 {
			r.out(CursorDown(1)) // 不用 \n，避免在屏幕底端触发滚动
		}
	}
	r.out("\r" + CursorUp(r.liveRows-1))
	r.liveRows = 0
}

// truncatePlain 截断文本用于日志输出（转义序列替换为占位符）。
func truncatePlain(s string, max int) string {
	clean := strings.ReplaceAll(s, "\x1b", "<E>")
	r := []rune(clean)
	if len(r) > max {
		return string(r[:max]) + "…"
	}
	return s
}

// pendingRows 计算活动区当前应显示的可视行（挂起行 + 尾部增量，按宽度折行）。
func (r *MarkdownRenderer) pendingRows(cols int) []string {
	var lines []string
	if r.inFence {
		if r.buf != "" {
			lines = append(lines, Cyan+r.buf+Reset)
		}
		return wrapAll(lines, cols)
	}
	for _, h := range r.held {
		styled, _ := renderInline(h, styleState{})
		lines = append(lines, styled)
	}
	if r.buf != "" {
		styled, _ := renderInline(r.buf, styleState{})
		lines = append(lines, styled)
	}
	return wrapAll(lines, cols)
}

// statusText 生成瞬态状态行（截断到单行宽度），无内容时返回空。
func (r *MarkdownRenderer) statusText(cols int) string {
	if r.status == nil {
		return ""
	}
	s := r.status()
	if s == "" {
		return ""
	}
	return Dim + truncateStyled(s, cols-1) + Reset
}

func (r *MarkdownRenderer) cols() int {
	if r.width != nil {
		if w := r.width(); w >= 20 {
			return w
		}
	}
	return 80
}

func (r *MarkdownRenderer) maxLiveRows() int {
	if r.height != nil {
		if h := r.height(); h >= 4 {
			if n := h - 2; n >= 2 {
				return n
			}
			return 2
		}
	}
	return fallbackLiveRows
}

// ---- 折行与截断 ----

// wrapAll 将多条（可能含 ANSI 样式的）逻辑行按显示宽度折为可视行。
func wrapAll(lines []string, cols int) []string {
	var rows []string
	for _, l := range lines {
		rows = append(rows, wrapStyled(l, cols)...)
	}
	return rows
}

// wrapStyled 将单条含 ANSI 样式的文本按显示宽度折行。
// 转义序列不占宽度且不会被折断；超长不可断词在列边界硬折。
func wrapStyled(s string, cols int) []string {
	if cols < 4 {
		cols = 4
	}
	var rows []string
	var cur strings.Builder
	w := 0
	esc := false
	for _, c := range s {
		if esc {
			cur.WriteRune(c)
			if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') {
				esc = false
			}
			continue
		}
		if c == 0x1b {
			esc = true
			cur.WriteRune(c)
			continue
		}
		cw := runeWidth(c)
		if w+cw > cols {
			rows = append(rows, cur.String())
			cur.Reset()
			w = 0
		}
		cur.WriteRune(c)
		w += cw
	}
	if cur.Len() > 0 || len(rows) == 0 {
		rows = append(rows, cur.String())
	}
	return rows
}

// truncateStyled 将含 ANSI 样式的文本截断到指定显示宽度（追加省略号）。
func truncateStyled(s string, maxw int) string {
	if maxw < 4 {
		maxw = 4
	}
	if StringWidth(s) <= maxw {
		return s
	}
	var b strings.Builder
	w := 0
	esc := false
	for _, c := range s {
		if esc {
			b.WriteRune(c)
			if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') {
				esc = false
			}
			continue
		}
		if c == 0x1b {
			esc = true
			b.WriteRune(c)
			continue
		}
		cw := runeWidth(c)
		if w+cw > maxw-1 {
			b.WriteString("…" + Reset)
			return b.String()
		}
		b.WriteRune(c)
		w += cw
	}
	return b.String()
}

// ---- 块级语法识别 ----

// fenceOpen 识别代码围栏起始行（``` 或 ~~~，至少三个）。
func fenceOpen(line string) (rune, bool) {
	t := strings.TrimSpace(line)
	if len(t) < 3 {
		return 0, false
	}
	ch := rune(t[0])
	if ch != '`' && ch != '~' {
		return 0, false
	}
	n := 0
	for _, c := range t {
		if c != ch {
			break
		}
		n++
	}
	if n >= 3 {
		return ch, true
	}
	return 0, false
}

// isFenceClose 判断行是否为与 ch 匹配的围栏闭合标记。
func isFenceClose(line string, ch rune) bool {
	t := strings.TrimSpace(line)
	n := 0
	for _, c := range t {
		if c != ch {
			break
		}
		n++
	}
	return n >= 3
}

// headingText 识别 ATX 标题（#..######），返回标题文本。
func headingText(line string) (string, bool) {
	t := strings.TrimLeft(line, " ")
	n := 0
	for n < len(t) && t[n] == '#' {
		n++
	}
	if n == 0 || n > 6 || n >= len(t) || (t[n] != ' ' && t[n] != '\t') {
		return "", false
	}
	return strings.TrimSpace(strings.TrimRight(strings.TrimSpace(t[n:]), "#")), true
}

// isHr 判断分隔线（三个及以上相同的 -、*、_）。
func isHr(line string) bool {
	t := strings.TrimSpace(line)
	if len(t) < 3 {
		return false
	}
	first := rune(t[0])
	if first != '-' && first != '*' && first != '_' {
		return false
	}
	for _, c := range t {
		if c != first {
			return false
		}
	}
	return true
}

// quoteText 识别引用行（可嵌套 >），返回层级与内容。
func quoteText(line string) (int, string, bool) {
	t := strings.TrimLeft(line, " ")
	level := 0
	for strings.HasPrefix(t, ">") {
		t = t[1:]
		level++
		t = strings.TrimPrefix(t, " ")
	}
	if level == 0 {
		return 0, "", false
	}
	return level, strings.TrimSpace(t), true
}

// listParts 识别列表项，返回（缩进层级、是否有序、有序标记、内容）。
// 前导空格每 2 列计一层；4 列及以上缩进视为普通文本（缩进代码）。
func listParts(line string) (ind int, ordered bool, marker, text string, ok bool) {
	lead := 0
	for lead < len(line) && line[lead] == ' ' {
		lead++
	}
	if lead >= 4 {
		return 0, false, "", "", false
	}
	rest := line[lead:]
	if rest == "" {
		return 0, false, "", "", false
	}
	// 无序列表：- / * / +
	if c := rest[0]; c == '-' || c == '*' || c == '+' {
		if len(rest) > 1 && (rest[1] == ' ' || rest[1] == '\t') {
			return lead / 2, false, "", strings.TrimSpace(rest[2:]), true
		}
		return 0, false, "", "", false
	}
	// 有序列表：1. / 1)
	i := 0
	for i < len(rest) && rest[i] >= '0' && rest[i] <= '9' {
		i++
	}
	if i > 0 && i <= 9 && i < len(rest) && (rest[i] == '.' || rest[i] == ')') &&
		i+1 < len(rest) && rest[i+1] == ' ' {
		return lead / 2, true, rest[:i+1], strings.TrimSpace(rest[i+2:]), true
	}
	return 0, false, "", "", false
}

// taskText 识别任务列表标记 [ ] / [x]。
func taskText(text string) (string, string, bool) {
	switch {
	case strings.HasPrefix(text, "[ ] "):
		return " ", text[4:], true
	case strings.HasPrefix(text, "[x] "), strings.HasPrefix(text, "[X] "):
		return "x", text[4:], true
	}
	return "", text, false
}

// ---- 行内渲染 ----

// styleState 行内样式状态。
type styleState struct {
	bold, italic, dim, strike, underline, code bool
}

// seq 返回进入该样式的转义序列（先复位再叠加，保证嵌套正确）。
func (s styleState) seq() string {
	if s == (styleState{}) {
		return Reset
	}
	codes := []string{"0"}
	if s.bold {
		codes = append(codes, "1")
	}
	if s.dim {
		codes = append(codes, "2")
	}
	if s.italic {
		codes = append(codes, "3")
	}
	if s.underline {
		codes = append(codes, "4")
	}
	if s.strike {
		codes = append(codes, "9")
	}
	if s.code {
		codes = append(codes, "36")
	}
	return "\x1b[" + strings.Join(codes, ";") + "m"
}

func (s styleState) withBold() styleState      { s.bold = true; return s }
func (s styleState) withoutBold() styleState   { s.bold = false; return s }
func (s styleState) withItalic() styleState    { s.italic = true; return s }
func (s styleState) withoutItalic() styleState { s.italic = false; return s }
func (s styleState) withDim() styleState       { s.dim = true; return s }
func (s styleState) withoutDim() styleState    { s.dim = false; return s }
func (s styleState) withStrike() styleState    { s.strike = true; return s }
func (s styleState) withoutStrike() styleState { s.strike = false; return s }
func (s styleState) withUnderline() styleState { s.underline = true; return s }
func (s styleState) withCode() styleState      { s.code = true; return s }
func (s styleState) withoutCode() styleState   { s.code = false; return s }

// renderInline 渲染行内 Markdown。第二返回值表示行内标记是否全部闭合
// （可安全立即落定；未闭合时调用方应挂起或按原文兜底）。
func renderInline(s string, base styleState) (string, bool) {
	var out strings.Builder
	cur := base
	depth := 0 // 未闭合的样式标记数
	balanced := true
	runes := []rune(s)
	n := len(runes)

	style := func(next styleState) {
		if next != cur {
			out.WriteString(next.seq())
			cur = next
		}
	}
	// atBoundary 判断位置 i 的标记是否位于词边界（左侧为空白/标点/行首），
	// 避免 2**10、snake_case 之类被误判为样式标记。
	atBoundary := func(i int) bool {
		if i == 0 {
			return true
		}
		p := runes[i-1]
		return unicode.IsSpace(p) || unicode.IsPunct(p)
	}

	for i := 0; i < n; i++ {
		c := runes[i]
		switch {
		case c == '\\' && i+1 < n && strings.ContainsRune("\\`*_~[]()", runes[i+1]):
			out.WriteRune(runes[i+1])
			i++
		case c == '`':
			j := i + 1
			for j < n && runes[j] != '`' {
				j++
			}
			if j >= n { // 未闭合：剩余部分原文输出并标记不平衡
				out.WriteString(string(runes[i:]))
				balanced = false
				i = n
				continue
			}
			style(cur.withCode())
			out.WriteString(string(runes[i+1 : j]))
			style(cur.withoutCode())
			i = j
		case (c == '*' || c == '_') && i+1 < n && runes[i+1] == c: // ** / __
			if cur.bold {
				style(cur.withoutBold())
				depth--
			} else if atBoundary(i) && i+2 < n && !unicode.IsSpace(runes[i+2]) {
				style(cur.withBold())
				depth++
			} else {
				out.WriteRune(c)
				out.WriteRune(c)
			}
			i++
		case c == '*' || c == '_': // * / _
			if cur.italic {
				style(cur.withoutItalic())
				depth--
			} else if atBoundary(i) && i+1 < n && !unicode.IsSpace(runes[i+1]) {
				style(cur.withItalic())
				depth++
			} else {
				out.WriteRune(c)
			}
		case c == '~' && i+1 < n && runes[i+1] == '~': // ~~
			if cur.strike {
				style(cur.withoutStrike())
				depth--
			} else if atBoundary(i) && i+2 < n && !unicode.IsSpace(runes[i+2]) {
				style(cur.withStrike())
				depth++
			} else {
				out.WriteRune('~')
				out.WriteRune('~')
			}
			i++
		case c == '[':
			if text, url, end, ok := matchLink(runes, i); ok {
				prev := cur
				style(cur.withUnderline())
				out.WriteString(text)
				if url != "" && url != text {
					style(cur.withDim())
					out.WriteString(" (" + url + ")")
				}
				style(prev)
				i = end
			} else {
				out.WriteRune('[')
			}
		default:
			out.WriteRune(c)
		}
	}
	if cur != base {
		out.WriteString(base.seq()) // 还原基础样式
	}
	if depth > 0 || !balanced {
		out.WriteString(Reset)
		return out.String(), false
	}
	return out.String(), true
}

// matchLink 在 runes[i]（'['）处匹配 [text](url)，
// 返回文本、URL 与 ')' 的下标。
func matchLink(runes []rune, i int) (text, url string, end int, ok bool) {
	j := i + 1
	for j < len(runes) && runes[j] != ']' && runes[j] != '[' && runes[j] != '\n' {
		j++
	}
	if j >= len(runes) || runes[j] != ']' {
		return "", "", 0, false
	}
	if j+1 >= len(runes) || runes[j+1] != '(' {
		return "", "", 0, false
	}
	k := j + 2
	for k < len(runes) && runes[k] != ')' && !unicode.IsSpace(runes[k]) {
		k++
	}
	if k >= len(runes) || runes[k] != ')' {
		return "", "", 0, false
	}
	return string(runes[i+1 : j]), string(runes[j+2 : k]), k, true
}
