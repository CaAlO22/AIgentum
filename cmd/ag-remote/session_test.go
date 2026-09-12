package main

import (
	"strings"
	"testing"
)

// TestCRLFWriter 验证 \n -> \r\n 翻译：已有 \r\n 不重复加工，
// 跨 Write 边界的 "\r" + "\n" 与 "\n" + "\n" 均正确。
func TestCRLFWriter(t *testing.T) {
	var b strings.Builder
	w := newCRLFWriter(&b)
	if _, err := w.Write([]byte("hello\nworld\r\n")); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write([]byte("x\r")); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write([]byte("\ny\n\nz")); err != nil {
		t.Fatal(err)
	}
	got := b.String()
	want := "hello\r\nworld\r\nx\r\ny\r\n\r\nz"
	if got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

// TestCRLFWriterWriteCount 无换行快路径不改变写入内容与计数。
func TestCRLFWriterWriteCount(t *testing.T) {
	var b strings.Builder
	w := newCRLFWriter(&b)
	n, err := w.Write([]byte("plain"))
	if err != nil || n != 5 {
		t.Fatalf("got n=%d err=%v, want n=5", n, err)
	}
	n, err = w.Write([]byte("a\nb"))
	if err != nil || n != 3 {
		t.Fatalf("got n=%d err=%v, want n=3（返回原始长度）", n, err)
	}
	if b.String() != "plaina\r\nb" {
		t.Fatalf("got %q", b.String())
	}
}
