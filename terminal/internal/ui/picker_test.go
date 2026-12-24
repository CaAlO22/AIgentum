package ui

import (
	"context"
	"strings"
	"testing"

	"github.com/mattn/go-runewidth"
)

func TestPickerFitsCells(t *testing.T) {
	items := []pickRow{{"1", "第一项很长的中文描述\t测试"}, {"2", "other 说明🙂\n换行"}}
	for _, cols := range []int{1, 3, 9, 16, 24, 42, 80} {
		for _, rows := range []int{1, 2, 3, 9, 24} {
			lines := pickerLines("选择全局 Skill", "很长的查询", items, 1, cols, rows)
			if len(lines) > rows {
				t.Fatalf("%dx%d: %v", cols, rows, lines)
			}
			for _, line := range lines {
				if runewidth.StringWidth(line) > max(1, cols-1) || strings.ContainsAny(line, "\t\r\n") {
					t.Fatalf("%dx%d: %q", cols, rows, line)
				}
			}
		}
	}
}

// Feed keys after the initial paint, exactly when they can affect the UI.
type pickerWriter struct {
	strings.Builder
	keys chan Event
}

func (w *pickerWriter) WriteString(s string) (int, error) {
	n, err := w.Builder.WriteString(s)
	if strings.Contains(s, "匹配 2") {
		w.keys <- Event{Kind: EvDown}
		w.keys <- Event{Kind: EvUp}
		w.keys <- Event{Kind: EvEsc}
	}
	return n, err
}
func TestNarrowPickerArrows(t *testing.T) {
	out := &pickerWriter{keys: make(chan Event, 16)}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ui := &sessionUI{ctx: ctx, out: out, rd: &Reader{events: out.keys}, r: newRenderer(out, "", 18)}
	calls := 0
	_, ok := ui.pickListOnce("选择全局 Skill", "", true, func(string) []pickRow {
		calls++
		return []pickRow{{"1", "brief-output 中文摘要"}, {"2", "log-digest 中文摘要"}}
	})
	s := out.String()
	if ok || calls != 1 || strings.Count(s, "匹配 2") != 1 || strings.ContainsAny(s, "\r\n") || strings.Count(s, "> brief-output") != 2 || strings.Count(s, "> log-digest") != 1 || !strings.HasSuffix(s, "\x1b[?7h\x1b[?25h\x1b[?1049l") {
		t.Fatalf("calls=%d: %q", calls, s)
	}
}
