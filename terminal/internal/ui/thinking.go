package ui

import (
	"fmt"
	"strings"
	"time"
	"unicode"

	"aigentum/terminal/internal/redact"
	"github.com/mattn/go-runewidth"
)

// Only the UI event loop owns this transient line. Once a response starts,
// late progress deltas must never overwrite answer text or an approval prompt.
type thinkingLine struct {
	ui      *sessionUI
	cleaner streamCleaner
	tail    string
	started time.Time
	secrets []string
}

func (l *thinkingLine) start(ui *sessionUI) {
	*l = thinkingLine{ui: ui, started: time.Now(), secrets: ui.secretValues()}
	l.draw()
}

func (l *thinkingLine) append(chunk string) {
	if l.ui == nil {
		return
	}
	first := l.tail == ""
	l.cleaner.Write([]byte(chunk))
	l.tail += strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) {
			return ' '
		}
		if unicode.IsControl(r) || r == 0x061c {
			return -1
		}
		return r
	}, l.cleaner.Flush(false))
	if len(l.tail) > 4096 {
		l.tail = strings.ToValidUTF8(l.tail[len(l.tail)-4096:], "")
	}
	if first && l.tail != "" {
		l.draw()
	}
}

func (l *thinkingLine) draw() {
	if l.ui == nil {
		return
	}
	width, _ := terminalSize(l.ui.in, l.ui.out, l.ui.r.cols, l.ui.r.maxRows)
	elapsed := time.Since(l.started)
	dots := strings.Repeat(".", 1+int(elapsed/(250*time.Millisecond))%3)
	label := fmt.Sprintf("思考中%-3s %ds ", dots, int(elapsed.Seconds()))
	text, _ := redact.Secrets(strings.TrimSpace(l.tail), l.secrets...)
	room := width - 1 - runewidth.StringWidth(label)
	if room < 1 {
		text = ""
		label = runewidth.Truncate(label, max(0, width-1), "")
	} else if runewidth.StringWidth(text) > room {
		rs := []rune(text)
		i := len(rs)
		for room > 1 && i > 0 {
			room -= runewidth.RuneWidth(rs[i-1])
			if room < 1 {
				break
			}
			i--
		}
		text = "…" + string(rs[i:])
	}
	l.ui.writeOut("\r\x1b[2K\x1b[38;2;136;136;136m" + label + text + "\x1b[0m")
}

func (l *thinkingLine) clear() {
	if l.ui != nil {
		l.ui.writeOut("\r\x1b[2K")
		*l = thinkingLine{}
	}
}
