package ui

import (
	"fmt"
	"io"
	"strings"

	"github.com/mattn/go-runewidth"
)

type rowItem struct {
	text string
	sel  bool
}

type renderer struct {
	out      io.Writer
	accent   string
	cols     int
	prevRows int
	maxRows  int
}

func accentSeqFor(accent string) string {
	if len(accent) != 7 || accent[0] != '#' {
		accent = "#7dcfff"
	}
	var r, g, b int
	fmt.Sscanf(accent[1:3], "%x", &r)
	fmt.Sscanf(accent[3:5], "%x", &g)
	fmt.Sscanf(accent[5:7], "%x", &b)
	return fmt.Sprintf("\x1b[38;2;%d;%d;%dm", r, g, b)
}

func newRenderer(out io.Writer, accent string, cols int) *renderer {
	if cols < 1 {
		cols = 80
	}
	return &renderer{out: out, accent: accentSeqFor(accent), cols: cols, maxRows: 24}
}

func (r *renderer) setAccent(accent string) { r.accent = accentSeqFor(accent) }

func (r *renderer) setCols(cols int) {
	if cols >= 20 {
		r.cols = cols
	}
}

func (r *renderer) setRows(rows int) {
	if rows > 0 {
		r.maxRows = rows
	}
}

func (r *renderer) maxWidth() int {
	w := r.cols - 1 // 避免最后一列自动折行导致行数统计偏差
	if w < 12 {
		w = 12
	}
	return w
}

func (r *renderer) clearFrame() {
	fmt.Fprint(r.out, "\r")
	if r.prevRows > 1 {
		fmt.Fprintf(r.out, "\x1b[%dB", r.prevRows-1)
		fmt.Fprintf(r.out, "\r\x1b[%dA", r.prevRows-1)
	}
	fmt.Fprint(r.out, "\x1b[J")
	r.prevRows = 0
}

// draw 重绘输入块并把光标放回到 prefix+body[:cursorByte] 之后的位置。
func (r *renderer) draw(prefix, body string, cursorByte int, hint string, rows []rowItem) {
	r.clearFrame()
	maxW := r.maxWidth()
	if cursorByte < 0 {
		cursorByte = 0
	}
	if cursorByte > len(body) {
		cursorByte = len(body)
	}
	for cursorByte > 0 && cursorByte < len(body) && (body[cursorByte]&0xC0) == 0x80 {
		cursorByte-- // 对齐 UTF-8 边界
	}
	prefW := runewidth.StringWidth(prefix)
	before := body[:cursorByte]
	after := body[cursorByte:]
	availBefore := maxW - prefW - 1
	if availBefore < 4 {
		availBefore = maxW / 2
	}
	visBefore := before
	offsetLeft := 0
	if runewidth.StringWidth(before) > availBefore {
		runes := []rune(before)
		acc := 0
		start := len(runes)
		for start > 0 && acc+runewidth.RuneWidth(runes[start-1]) <= availBefore-1 {
			start--
			acc += runewidth.RuneWidth(runes[start])
		}
		offsetLeft = 1
		visBefore = string(runes[start:])
	}
	afterBudget := maxW - prefW - runewidth.StringWidth(visBefore) - offsetLeft
	visAfter := runewidth.Truncate(after, afterBudget, "")
	visBeforePart := ""
	if offsetLeft > 0 {
		visBeforePart = runewidth.Truncate(visBefore, availBefore, "")
	} else {
		visBeforePart = visBefore
	}

	outLines := make([]string, 0, 1+len(rows)+1)
	outLines = append(outLines, r.accent+prefix+"\x1b[0m"+visBeforePart+visAfter)
	if hint != "" {
		outLines = append(outLines, "\x1b[2m"+runewidth.Truncate(hint, maxW, "…")+"\x1b[0m")
	}
	for _, row := range rows {
		if row.sel {
			outLines = append(outLines, r.accent+"› \x1b[7m"+runewidth.Truncate(row.text, maxW-2, "…")+"\x1b[0m")
		} else {
			outLines = append(outLines, "  "+runewidth.Truncate(row.text, maxW-2, "…"))
		}
	}

	for i, ln := range outLines {
		if i > 0 {
			fmt.Fprint(r.out, "\r\n")
		}
		fmt.Fprint(r.out, ln)
	}
	r.prevRows = len(outLines)

	up := r.prevRows - 1
	if up > 0 {
		fmt.Fprintf(r.out, "\x1b[%dA", up)
	}
	cursorCol := prefW + offsetLeft + runewidth.StringWidth(visBeforePart)
	if cursorCol > maxW-1 {
		cursorCol = maxW - 1
	}
	fmt.Fprintf(r.out, "\r\x1b[%dG", cursorCol+1)
}

// byteOffsetOfRuneIndex 返回 rune 下标对应的字节偏移。
func byteOffsetOfRuneIndex(s string, runeIdx int) int {
	if runeIdx <= 0 {
		return 0
	}
	cnt := 0
	for i := range s {
		if cnt == runeIdx {
			return i
		}
		cnt++
	}
	return len(s)
}

func plainSingleLine(s string) string {
	return strings.Map(func(r rune) rune {
		if r < 32 || r == 127 {
			return ' '
		}
		return r
	}, s)
}
