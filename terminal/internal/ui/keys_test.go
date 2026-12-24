package ui

import (
	"context"
	"io"
	"testing"
	"time"
)

func TestLoneEscapeEmitsWithinTimeoutAndKeepsFollowingKey(t *testing.T) {
	pr, pw := io.Pipe()
	defer pr.Close()
	defer pw.Close()
	rd := NewReader(pr)
	defer rd.Close()

	go func() {
		_, _ = pw.Write([]byte("\x1b"))
	}()

	start := time.Now()
	ev := rd.Next(context.Background())
	if ev.Kind != EvEsc {
		t.Fatalf("expected EvEsc, got %+v", ev)
	}
	if time.Since(start) > 300*time.Millisecond {
		t.Fatalf("lone ESC took too long: %v", time.Since(start))
	}
	go func() {
		_, _ = pw.Write([]byte("y"))
	}()
	ev2 := rd.Next(context.Background())
	if ev2.Kind != EvRune || ev2.Rune != 'y' {
		t.Fatalf("following key swallowed after Esc: %+v", ev2)
	}
}

func TestCSIAndBracketedPasteDoNotEmitEnter(t *testing.T) {
	pr, pw := io.Pipe()
	defer pr.Close()
	defer pw.Close()
	rd := NewReader(pr)
	defer rd.Close()

	go func() {
		_, _ = pw.Write([]byte("\x1b[B"))
	}()
	if ev := rd.Next(context.Background()); ev.Kind != EvDown {
		t.Fatalf("down key: %+v", ev)
	}
	go func() {
		_, _ = pw.Write([]byte("\x1b[200~line1\nline2\x1b[201~"))
	}()
	ev := rd.Next(context.Background())
	if ev.Kind != EvPaste || ev.Text != "line1\nline2" {
		t.Fatalf("paste event: %+v", ev)
	}
}
