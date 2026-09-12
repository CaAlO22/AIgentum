package cui

import (
	"strings"
	"testing"
	"time"
)

func render(t *testing.T, parts ...string) string {
	t.Helper()
	var b strings.Builder
	r := NewMarkdownRenderer(&b, nil, nil, nil)
	for _, p := range parts {
		r.Write(p)
	}
	r.Flush()
	return b.String()
}

func TestInlineBoldBalanced(t *testing.T) {
	styled, ok := renderInline("a **b** c", styleState{})
	if !ok {
		t.Fatalf("expected balanced")
	}
	if !strings.Contains(styled, "\x1b[0;1m") || !strings.Contains(styled, "b") {
		t.Fatalf("expected bold segment, got %q", styled)
	}
}

func TestInlineUnbalancedHeld(t *testing.T) {
	// 未闭合时返回不平衡标志，调用方（paragraph/flushHeld）负责挂起或原文兜底
	if _, ok := renderInline("a **b", styleState{}); ok {
		t.Fatalf("expected unbalanced")
	}
}

func TestMathNotStyled(t *testing.T) {
	// 2**10 不应被识别为粗体（词边界规则）
	styled, ok := renderInline("2**10**3", styleState{})
	if !ok || strings.Contains(styled, "\x1b[0;1m") {
		t.Fatalf("math should not be bold: %q ok=%v", styled, ok)
	}
}

func TestStreamingHeldLine(t *testing.T) {
	var b strings.Builder
	r := NewMarkdownRenderer(&b, nil, nil, nil)
	r.Write("hello **wor")
	// 活动区应立即显示未完成行（真流式），而非等待换行
	if !strings.Contains(b.String(), "hello") || !strings.Contains(b.String(), "wor") {
		t.Fatalf("partial line should render live, got %q", b.String())
	}
	r.Write("ld**!\n")
	out := b.String()
	if !strings.Contains(out, "\x1b[0;1mworld\x1b[0m!") {
		t.Fatalf("expected styled merged line, got %q", out)
	}
	if !strings.HasSuffix(out, "\n") {
		t.Fatalf("expected newline-terminated output, got %q", out)
	}
}

// TestLivePartialCJK 验证长中文段落（无换行）在流式过程中即时可见。
func TestLivePartialCJK(t *testing.T) {
	var b strings.Builder
	r := NewMarkdownRenderer(&b, nil, nil, nil)
	r.Write("这是一段很长很长的中文输出，")
	if !strings.Contains(b.String(), "这是一段很长很长的中文输出") {
		t.Fatalf("CJK partial should render live, got %q", b.String())
	}
	time.Sleep(45 * time.Millisecond) // 模拟真实增量间隔（超过重绘节流窗口）
	r.Write("模型正在逐字生成。")
	out := b.String()
	if !strings.Contains(out, "模型正在逐字生成") {
		t.Fatalf("appended CJK should render live, got %q", out)
	}
	// 原位重绘：字节流中内容出现两次（预览 + 重绘），两次之间必须有擦除序列
	if n := strings.Count(out, "这是一段很长"); n != 2 {
		t.Fatalf("expected preview + repaint (2 paints), got %d paints: %q", n, out)
	}
	first := strings.Index(out, "这是一段很长")
	second := strings.LastIndex(out, "这是一段很长")
	if !strings.Contains(out[first+len("这是一段很长"):second], EraseLine) {
		t.Fatalf("repaint must erase previous preview in place, got %q", out)
	}
}

// TestLiveStatusRow 验证瞬态状态行拼接在活动区末尾。
func TestLiveStatusRow(t *testing.T) {
	var b strings.Builder
	r := NewMarkdownRenderer(&b, nil, nil, func() string { return "12.3 tok/s · ctx 1k/2k" })
	r.Write("partial text")
	out := b.String()
	if !strings.Contains(out, "12.3 tok/s") || !strings.Contains(out, "partial text") {
		t.Fatalf("expected live text with status row, got %q", out)
	}
}

// TestLiveCap 验证活动区超出高度限制时只保留尾部（含 "…" 提示）。
func TestLiveCap(t *testing.T) {
	var b strings.Builder
	r := NewMarkdownRenderer(&b, func() int { return 40 }, func() int { return 6 }, nil) // maxLive=4
	r.Write(strings.Repeat("abcdefgh", 40))                                              // 320 列 → 8 行
	out := b.String()
	if !strings.Contains(out, "…") {
		t.Fatalf("expected ellipsis marker on cap, got %q", out)
	}
}

func TestCodeFence(t *testing.T) {
	out := render(t, "```go\n", "fmt.Println()", "\n```\n")
	if strings.Contains(out, "```") {
		t.Fatalf("fence markers should not be printed: %q", out)
	}
	if !strings.Contains(out, Cyan+"fmt.Println()"+Reset) {
		t.Fatalf("expected cyan code line, got %q", out)
	}
}

func TestHeading(t *testing.T) {
	out := render(t, "## Title **x**\n")
	if strings.Contains(out, "##") {
		t.Fatalf("heading marker should be stripped: %q", out)
	}
	if !strings.Contains(out, Bold+Cyan) || !strings.Contains(out, "Title") {
		t.Fatalf("expected bold cyan heading, got %q", out)
	}
}

func TestListAndTask(t *testing.T) {
	out := render(t, "- item one\n", "- [x] done\n", "  - nested\n")
	if !strings.Contains(out, Cyan+"•"+Reset+" item one") {
		t.Fatalf("expected bullet item: %q", out)
	}
	if !strings.Contains(out, Dim+"[x]"+Reset+" done") {
		t.Fatalf("expected task marker: %q", out)
	}
	if !strings.Contains(out, "  "+Cyan+"•"+Reset+" nested") {
		t.Fatalf("expected nested indent: %q", out)
	}
}

func TestQuoteAndHr(t *testing.T) {
	out := render(t, "> quoted\n", "---\n")
	if !strings.Contains(out, Dim+"│ quoted") {
		t.Fatalf("expected dim quote bar: %q", out)
	}
	if !strings.Contains(out, "───") {
		t.Fatalf("expected horizontal rule: %q", out)
	}
}

func TestLink(t *testing.T) {
	out := render(t, "see [docs](https://example.com) here\n")
	if !strings.Contains(out, "docs") || !strings.Contains(out, "https://example.com") {
		t.Fatalf("expected link text and url: %q", out)
	}
	if !strings.Contains(out, "\x1b[0;4m") {
		t.Fatalf("expected underline: %q", out)
	}
}

func TestFlushRawFallback(t *testing.T) {
	// 未闭合的行内代码在 Flush 时按原文输出，不丢内容
	out := render(t, "oops `unclosed\n")
	if !strings.Contains(out, "oops `unclosed") {
		t.Fatalf("expected raw fallback: %q", out)
	}
}

func TestTablePassthrough(t *testing.T) {
	out := render(t, "| a | b |\n", "|---|---|\n")
	if !strings.Contains(out, "|---|---|") {
		t.Fatalf("table row should pass through: %q", out)
	}
}

func TestMeterRate(t *testing.T) {
	m := NewMeter(3 * time.Second)
	start := time.Now()
	m.AddAt(400, start)                  // 100 tok
	m.AddAt(400, start.Add(time.Second)) // +100 tok
	if got := m.rateAt(start.Add(2 * time.Second)); got < 99 || got > 101 {
		t.Fatalf("expected ~100 tok/s, got %.1f", got)
	}
	m.Reset()
	if m.Rate() != 0 {
		t.Fatalf("expected 0 after reset")
	}
}

func TestSplitTail(t *testing.T) {
	l1, l2, trunc := splitTail(strings.Repeat("ab", 100), 10, 10)
	if !trunc || StringWidth(l1) > 10 || StringWidth(l2) > 10 {
		t.Fatalf("bad tail split: %q %q %v", l1, l2, trunc)
	}
}
