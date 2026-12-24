package ui

import (
	"bytes"
	"context"
	"io"
	"time"
	"unicode/utf8"
)

type EventKind int

const (
	EvRune EventKind = iota
	EvEnter
	EvTab
	EvBackspace
	EvEsc
	EvUp
	EvDown
	EvLeft
	EvRight
	EvHome
	EvEnd
	EvDelete
	EvCtrlC
	EvCtrlU
	EvPaste
	EvEOF
)

type Event struct {
	Kind EventKind
	Rune rune
	Text string
}

// Reader 在后台读取字节流并解码为按键/括号粘贴事件。
type Reader struct {
	raw    chan []byte
	events chan Event
	done   chan struct{}
}

func NewReader(r io.Reader) *Reader {
	rd := &Reader{
		raw:    make(chan []byte, 32),
		events: make(chan Event, 64),
		done:   make(chan struct{}),
	}
	go func() {
		buf := make([]byte, 4096)
		for {
			n, err := r.Read(buf)
			if n > 0 {
				cp := append([]byte(nil), buf[:n]...)
				select {
				case rd.raw <- cp:
				case <-rd.done:
					return
				}
			}
			if err != nil {
				close(rd.raw)
				return
			}
		}
	}()
	go rd.parseLoop()
	return rd
}

func (rd *Reader) Close() {
	if rd.done == nil {
		return
	}
	select {
	case <-rd.done:
	default:
		close(rd.done)
	}
}

func (rd *Reader) Next(ctx context.Context) Event {
	select {
	case ev, ok := <-rd.events:
		if !ok {
			return Event{Kind: EvEOF}
		}
		return ev
	case <-ctx.Done():
		return Event{Kind: EvCtrlC}
	}
}

func (rd *Reader) Events() <-chan Event { return rd.events }

func (rd *Reader) Drain() {
	for {
		select {
		case _, ok := <-rd.events:
			if !ok {
				return
			}
		default:
			return
		}
	}
}

func (rd *Reader) emit(ev Event) bool {
	select {
	case rd.events <- ev:
		return true
	case <-rd.done:
		return false
	}
}

var csiMap = map[string]EventKind{
	"A": EvUp, "B": EvDown, "C": EvRight, "D": EvLeft,
	"H": EvHome, "F": EvEnd, "1~": EvHome, "7~": EvHome,
	"4~": EvEnd, "8~": EvEnd, "3~": EvDelete, "Z": EvTab,
}

func (rd *Reader) parseLoop() {
	defer close(rd.events)
	var buf []byte
	eof := false

	for {
		for len(buf) > 0 {
			// 括号粘贴整体解析
			if len(buf) >= 6 && bytes.HasPrefix(buf, []byte("\x1b[200~")) {
				end := bytes.Index(buf[6:], []byte("\x1b[201~"))
				if end >= 0 {
					content := buf[6 : 6+end]
					if len(content) > 256<<10 {
						content = content[:256<<10]
					}
					// 粘贴内容中的 \r\n 统一为 \n，绝不拆成 Enter 事件
					clean := bytes.ReplaceAll(content, []byte("\r\n"), []byte("\n"))
					clean = bytes.ReplaceAll(clean, []byte("\r"), []byte("\n"))
					if !rd.emit(Event{Kind: EvPaste, Text: string(clean)}) {
						return
					}
					buf = buf[6+end+6:]
					continue
				}
				if len(buf) > 512<<10 {
					// 超长未闭合粘贴：截断并丢弃，等待闭合标记
					buf = buf[len(buf)-16:]
					continue
				}
				if eof {
					buf = nil
					break
				}
				break // 等待更多字节
			}

			b := buf[0]
			if b == 0x1b {
				if len(buf) == 1 {
					if eof {
						rd.emit(Event{Kind: EvEsc})
						buf = buf[1:]
						continue
					}
					break
				}
				switch buf[1] {
				case '[':
					// CSI：找 final 字节 0x40..0x7E
					j := 2
					for j < len(buf) && !(buf[j] >= 0x40 && buf[j] <= 0x7E) {
						if buf[j] == '\n' || j > 64 {
							break
						}
						j++
					}
					if j < len(buf) && buf[j] >= 0x40 && buf[j] <= 0x7E {
						final := string(buf[j])
						if kind, ok := csiMap[final]; ok {
							rd.emit(Event{Kind: kind})
						}
						// 焦点报告 I/O 及其他 CSI 序列直接忽略
						buf = buf[j+1:]
						continue
					}
					if eof || len(buf) > 64 {
						buf = buf[1:] // 丢弃孤立的 ESC
						continue
					}
					break
				case 'O':
					if len(buf) < 3 {
						if eof {
							buf = buf[2:]
							continue
						}
						break
					}
					final := string(buf[2])
					if kind, ok := csiMap[final]; ok {
						rd.emit(Event{Kind: kind})
					}
					buf = buf[3:]
					continue
				case ']':
					// 忽略 OSC 查询响应
					endB := bytes.IndexByte(buf[2:], 0x07)
					endST := bytes.Index(buf[2:], []byte("\x1b\\"))
					cut := -1
					if endB >= 0 {
						cut = 2 + endB + 1
					}
					if endST >= 0 && (cut < 0 || 2+endST+2 < cut) {
						cut = 2 + endST + 2
					}
					if cut >= 0 {
						buf = buf[cut:]
						continue
					}
					if eof || len(buf) > 4096 {
						buf = buf[2:]
						continue
					}
					break
				default:
					// Alt+键或其他 ESC 序列：忽略两个字节
					if len(buf) >= 2 {
						buf = buf[2:]
						continue
					}
					buf = buf[1:]
					continue
				}
			}

			// 非 ESC 分支：检查是否因不完整序列需要 break 外层内循环
			if b == 0x1b {
				break
			}
			switch b {
			case '\r':
				consume := 1
				if len(buf) >= 2 && buf[1] == '\n' {
					consume = 2
				}
				rd.emit(Event{Kind: EvEnter})
				buf = buf[consume:]
			case '\n':
				rd.emit(Event{Kind: EvEnter})
				buf = buf[1:]
			case '\t':
				rd.emit(Event{Kind: EvTab})
				buf = buf[1:]
			case 0x7f, 0x08:
				rd.emit(Event{Kind: EvBackspace})
				buf = buf[1:]
			case 0x03, 0x04:
				rd.emit(Event{Kind: EvCtrlC})
				buf = buf[1:]
			case 0x15:
				rd.emit(Event{Kind: EvCtrlU})
				buf = buf[1:]
			case 0x01:
				rd.emit(Event{Kind: EvHome})
				buf = buf[1:]
			case 0x05:
				rd.emit(Event{Kind: EvEnd})
				buf = buf[1:]
			default:
				if b < 0x20 {
					buf = buf[1:]
					continue
				}
				if !utf8.FullRune(buf) {
					if eof {
						buf = buf[1:]
						continue
					}
					goto needMore
				}
				r, size := utf8.DecodeRune(buf)
				if r == utf8.RuneError && size == 1 {
					buf = buf[1:]
					continue
				}
				rd.emit(Event{Kind: EvRune, Rune: r})
				buf = buf[size:]
			}
		}

		if eof {
			rd.emit(Event{Kind: EvEOF})
			return
		}

	needMore:
		var timer *time.Timer
		var timeoutC <-chan time.Time
		if len(buf) > 0 {
			timer = time.NewTimer(35 * time.Millisecond)
			timeoutC = timer.C
		}
		select {
		case chunk, ok := <-rd.raw:
			if timer != nil {
				timer.Stop()
			}
			if !ok {
				eof = true
				continue
			}
			buf = append(buf, chunk...)
		case <-timeoutC:
			// 超时后孤立的 ESC（或残留前缀）当作 Esc 键
			if len(buf) > 0 && buf[0] == 0x1b {
				rd.emit(Event{Kind: EvEsc})
				buf = buf[1:]
			}
		case <-rd.done:
			if timer != nil {
				timer.Stop()
			}
			return
		}
	}
}
