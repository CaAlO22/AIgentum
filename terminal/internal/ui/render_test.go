package ui

import (
	"bytes"
	"strings"
	"testing"
)

func TestRendererDrawCursorBoundaries(t *testing.T) {
	cases := []struct {
		name       string
		body       string
		cursorByte int
	}{
		{"empty", "", 0},
		{"cjk end cursor", "为什么失败", len("为什么失败")},
		{"cjk middle rune byte", "为什么失败", 2},
		{"cjk boundary", "为什么失败", 3},
		{"negative cursor", "abc", -5},
		{"overflow cursor", "中文", 99},
		{"long wrapping line", strings.Repeat("中文测试abc", 40), len(strings.Repeat("中文测试abc", 40))},
		{"long ascii", strings.Repeat("abcdef", 50), 17},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var buf bytes.Buffer
			r := newRenderer(&buf, "#7dcfff", 80)
			r.draw("？", tc.body, tc.cursorByte, "提示信息", []rowItem{{text: "候选", sel: true}})
			if buf.Len() == 0 {
				t.Fatal("expected output")
			}
			// Redraw narrower to exercise horizontal window shifting
			r.setCols(20)
			r.draw("？", tc.body, tc.cursorByte, "提示信息", []rowItem{{text: "候选", sel: false}})
		})
	}
}

func TestByteOffsetOfRuneIndex(t *testing.T) {
	s := "？中文ab"
	if byteOffsetOfRuneIndex(s, 0) != 0 {
		t.Fatal("0 should map to 0")
	}
	if byteOffsetOfRuneIndex(s, 2) != 6 {
		t.Fatalf("rune index 2 expected byte 6, got %d", byteOffsetOfRuneIndex(s, 2))
	}
	if byteOffsetOfRuneIndex(s, 999) != len(s) {
		t.Fatal("overflow rune index should map to len")
	}
}
