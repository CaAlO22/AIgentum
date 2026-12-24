package ui

import (
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"unicode/utf8"

	"golang.org/x/term"
)

// Windows GetConsoleScreenBufferInfo needs the output handle. Git Bash
// may instead give us two pipes, in which case keep the shell dimensions.
func terminalSize(in *os.File, out io.Writer, cols, rows int) (int, int) {
	stdout, _ := out.(*os.File)
	for _, f := range []*os.File{stdout, in} {
		if f != nil {
			if w, h, err := term.GetSize(int(f.Fd())); err == nil && w > 0 && h > 0 {
				return w, h
			}
		}
	}
	return cols, rows
}

func setupTerminal(in *os.File, out io.Writer) (restore func(), cols, rows int) {
	cols, rows = 80, 24
	if c, err := strconv.Atoi(strings.TrimSpace(os.Getenv("AIGENTUM_COLS"))); err == nil && c > 0 {
		cols = c
	}
	if r, err := strconv.Atoi(strings.TrimSpace(os.Getenv("AIGENTUM_ROWS"))); err == nil && r > 0 {
		rows = r
	}
	fd := int(in.Fd())
	restoreFn := func() {}
	if term.IsTerminal(fd) {
		if old, err := term.MakeRaw(fd); err == nil {
			restoreFn = func() { _ = term.Restore(fd, old) }
		}
	}
	cols, rows = terminalSize(in, out, cols, rows)
	fmt.Fprint(out, "\x1b[?2004h")
	return func() {
		fmt.Fprint(out, "\x1b[?2004l\x1b[?25h")
		restoreFn()
	}, cols, rows
}

// streamCleaner 状态机过滤流式文本中的 ANSI/OSC/DCS 序列与控制符，支持跨 chunk 序列。
type streamCleaner struct {
	state int // 0 normal, 1 esc, 2 csi, 3 osc, 4 osc-esc, 5 str (DCS/PM/APC), 6 str-esc, 7 charset
	out   []byte
	pend  []byte
}

func newStreamCleaner() *streamCleaner { return &streamCleaner{} }

func (s *streamCleaner) writeByte(b byte) {
	switch s.state {
	case 0:
		switch b {
		case 0x1b:
			s.state = 1
		case '\n':
			s.out = append(s.out, '\n')
		case '\t':
			s.out = append(s.out, '\t')
		case '\r':
			// 忽略行内回车覆盖控制
		default:
			if b >= 0x20 && b != 0x7f {
				s.out = append(s.out, b)
			}
		}
	case 1:
		switch b {
		case '[':
			s.state = 2
		case ']':
			s.state = 3
		case 'P', 'X', '^', '_':
			s.state = 5
		case '(', ')', '*', '+':
			s.state = 7
		default:
			s.state = 0
		}
	case 2:
		if b >= 0x40 && b <= 0x7e {
			s.state = 0
		} else if b == '\n' {
			s.state = 0
			s.out = append(s.out, '\n')
		}
	case 3:
		if b == 0x07 {
			s.state = 0
		} else if b == 0x1b {
			s.state = 4
		} else if b == '\n' {
			s.state = 0
			s.out = append(s.out, '\n')
		}
	case 4:
		if b == '\\' {
			s.state = 0
		} else {
			s.state = 3
		}
	case 5:
		if b == 0x1b {
			s.state = 6
		} else if b == 0x07 || b == '\n' {
			s.state = 0
		}
	case 6:
		if b == '\\' {
			s.state = 0
		} else {
			s.state = 5
		}
	case 7:
		s.state = 0
	}
}

func (s *streamCleaner) Write(p []byte) {
	for _, b := range p {
		s.writeByte(b)
	}
}

func (s *streamCleaner) Flush(final bool) string {
	data := append(append([]byte(nil), s.pend...), s.out...)
	s.out = s.out[:0]
	cut := len(data)
	if !final {
		start := len(data) - utf8.UTFMax
		if start < 0 {
			start = 0
		}
		for i := start; i < len(data); i++ {
			r, sz := utf8.DecodeRune(data[i:])
			if r == utf8.RuneError && sz == 1 && !utf8.FullRune(data[i:]) {
				cut = i
				break
			}
		}
		s.pend = append(s.pend[:0], data[cut:]...)
	} else {
		s.pend = s.pend[:0]
	}
	text := strings.ToValidUTF8(string(data[:cut]), "")
	return strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' || r >= 0x20 && r != 0x7f && !isBidiRune(r) {
			return r
		}
		return -1
	}, text)
}

func isBidiRune(r rune) bool {
	switch r {
	case 0x202A, 0x202B, 0x202C, 0x202D, 0x202E, 0x2066, 0x2067, 0x2068, 0x2069, 0x200E, 0x200F:
		return true
	}
	return false
}
