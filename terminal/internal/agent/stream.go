package agent

import (
	"strings"
	"unicode/utf8"

	"aigentum/terminal/internal/redact"
)

type streamCleaner struct {
	pending string
	out     func(string)
}

func newStreamCleaner(out func(string)) *streamCleaner {
	return &streamCleaner{out: out}
}

func (c *streamCleaner) feed(s string) {
	if c.out == nil {
		return
	}
	data := c.pending + s
	c.pending = ""
	if idx := strings.LastIndexByte(data, 0x1b); idx >= 0 {
		tail := data[idx:]
		if !escapeComplete(tail) {
			c.pending = tail
			data = data[:idx]
		}
	}
	if len(data) > 0 {
		for back := 1; back <= 3 && back <= len(data); back++ {
			i := len(data) - back
			if !utf8.RuneStart(data[i]) {
				continue
			}
			r, size := utf8.DecodeRuneInString(data[i:])
			if r == utf8.RuneError && size == 1 {
				c.pending = data[i:] + c.pending
				data = data[:i]
			}
			break
		}
	}
	clean := redact.StripANSI(data)
	clean = strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' || r >= 32 {
			return r
		}
		return -1
	}, clean)
	c.out(clean)
}

func (c *streamCleaner) flush() { c.pending = "" }

func escapeComplete(s string) bool {
	if len(s) < 2 {
		return false
	}
	switch s[1] {
	case '[':
		for i := 2; i < len(s); i++ {
			b := s[i]
			if b >= 0x40 && b <= 0x7e {
				return true
			}
		}
		return false
	case ']':
		return strings.IndexByte(s[2:], 0x07) >= 0 || strings.Contains(s[2:], "\x1b\\")
	default:
		return true
	}
}
