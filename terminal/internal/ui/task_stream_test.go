package ui

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"aigentum/terminal/internal/bridge"
	"aigentum/terminal/internal/config"
	"aigentum/terminal/internal/redact"
	"aigentum/terminal/internal/testfake"
)

func TestRunSubmittedTaskRendersAllStreamedChunks(t *testing.T) {
	t.Setenv("AIGENTUM_TERMINAL_KEY", "fake-key-123")
	answer := strings.Repeat("流式片段SEGMENT_甲中文🙂以及EnglishTail", 6) + "_END_OF_ANSWER"
	script := make([]testfake.Event, 20)
	for i := range script {
		script[i] = testfake.Event{Answer: answer}
	}
	srv := testfake.NewStatic(script)
	defer srv.Close()

	for i := 0; i < 20; i++ {
		var buf bytes.Buffer
		ctx, cancel := context.WithCancel(context.Background())
		ui := &sessionUI{
			out:       &buf,
			rd:        &Reader{events: make(chan Event, 4)},
			r:         newRenderer(&buf, "#7dcfff", 80),
			ctx:       ctx,
			cancel:    cancel,
			cfg:       config.Config{Provider: config.ProviderConfig{URL: srv.URLValue(), Model: "test-model", APIKeyEnv: "AIGENTUM_TERMINAL_KEY"}},
			cwd:       t.TempDir(),
			paneID:    "3",
			sessionID: "streamtestsession",
		}
		var action bridge.Action
		ui.runSubmittedTask("测试完整渲染", "ask", "", &action)
		cancel()
		got := redact.StripANSI(buf.String())
		if !strings.Contains(got, answer) {
			t.Fatalf("round %d: streamed answer lost or reordered:\nwant substr: %q\ngot tail: %q", i, answer, tailOfString(got, 600))
		}
	}
}

func tailOfString(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[len(r)-n:])
}
