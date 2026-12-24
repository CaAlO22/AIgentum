package ui

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"aigentum/terminal/internal/bridge"
	"aigentum/terminal/internal/config"
	"aigentum/terminal/internal/redact"
	"aigentum/terminal/internal/testfake"
	"github.com/mattn/go-runewidth"
)

func TestThinkingLine(t *testing.T) {
	var out bytes.Buffer
	ui := &sessionUI{out: &out, r: newRenderer(&out, "", 26)}
	var line thinkingLine
	line.start(ui)
	line.append("处理中\n\t\033]52;")
	line.append("untrusted\a\u009b\u202e" + strings.Repeat("文字", 30) + "结尾")
	line.draw()
	line.clear()
	line.append("late")
	s := out.String()
	if strings.ContainsAny(s, "\n\t\u009b\u202e") || strings.Contains(s, "untrusted") || !strings.Contains(s, "结尾") || !strings.HasSuffix(s, "\r\x1b[2K") {
		t.Fatal(s)
	}
	for _, frame := range strings.Split(s, "\r") {
		if runewidth.StringWidth(redact.StripANSI(frame)) >= 26 {
			t.Fatalf("wrapped frame %q", frame)
		}
	}
}

func TestProgressSeparateFromAnswer(t *testing.T) {
	for _, stream := range []bool{true, false} {
		srv := testfake.NewRaw(func(w http.ResponseWriter, _ *http.Request) {
			if stream {
				w.Header().Set("Content-Type", "text/event-stream")
				fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"reasoning_content\":\"进度片段\"}}]}\n\n")
				writeAnswerSSE(w, "正式答案")
			} else {
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprint(w, "{\"choices\":[{\"message\":{\"reasoning\":\"进度片段\",\"content\":\"正式答案\"}}]}")
			}
		})
		var out bytes.Buffer
		ctx, cancel := context.WithCancel(context.Background())
		ui := &sessionUI{out: &out, r: newRenderer(&out, "", 80), rd: &Reader{events: make(chan Event)}, ctx: ctx, cancel: cancel,
			cfg:      config.Config{Provider: config.ProviderConfig{URL: srv.URLValue(), Model: "test"}},
			ctxStore: newPaneContextStore(t.TempDir(), "testsession", "42")}
		ui.runSubmittedTask("测试", "ask", "", &bridge.Action{})
		cancel()
		srv.Close()
		s := out.String()
		if !strings.Contains(s, "\x1b[38;2;136;136;136m思考中") || !strings.Contains(s, "进度片段") || !strings.Contains(s, "\r\x1b[2K正式答案") {
			t.Fatalf("progress rendering %q", s)
		}
		if turns := ui.ctxStore.loadHistory(); len(turns) != 1 || turns[0].Answer != "正式答案" {
			t.Fatalf("history contains progress: %#v", turns)
		}
	}
}
