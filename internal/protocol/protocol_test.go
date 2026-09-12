package protocol

import (
	"bytes"
	"testing"
	"time"
)

func TestWriterReaderRoundTrip(t *testing.T) {
	var buf bytes.Buffer
	w := NewWriter(&buf)

	msgs := []Message{
		{Type: TypeUserInput, Content: "hello world"},
		{Type: TypeAssistantDelta, Content: "partial\x00text"},
		{Type: TypeToolCall, Name: "shell", Arguments: `{"command":"ls"}`},
		{Type: TypeToolResult, Name: "shell", Content: "exit_code: 0", IsError: false},
		{Type: TypeError, Content: "boom", IsError: true},
		{Type: TypeSessionEnd, Timestamp: time.Now().UnixMilli()},
	}
	for _, m := range msgs {
		if err := w.Write(m); err != nil {
			t.Fatalf("write: %v", err)
		}
	}

	r := NewReader(&buf)
	i := 0
	for m := range r.Messages() {
		if i >= len(msgs) {
			t.Fatalf("received more messages than sent")
		}
		want := msgs[i]
		if m.Type != want.Type || m.Content != want.Content || m.Name != want.Name ||
			m.Arguments != want.Arguments || m.IsError != want.IsError {
			t.Fatalf("msg[%d] = %+v, want %+v", i, m, want)
		}
		i++
	}
	if i != len(msgs) {
		t.Fatalf("received %d messages, want %d", i, len(msgs))
	}
}

func TestReaderSkipsMalformedLines(t *testing.T) {
	var buf bytes.Buffer
	buf.WriteString("this is not json\n")
	buf.WriteString(`{"type":"user_input","content":"ok"}` + "\n")
	buf.WriteString("\n")

	r := NewReader(&buf)
	var got []Message
	for m := range r.Messages() {
		got = append(got, m)
	}
	if len(got) != 1 || got[0].Content != "ok" {
		t.Fatalf("got %+v", got)
	}
}

// TestUserInputImagesRoundTrip user_input 消息携带的图像附件
// （base64）应经 JSON-Line 管道无损传输。
func TestUserInputImagesRoundTrip(t *testing.T) {
	var buf bytes.Buffer
	w := NewWriter(&buf)
	in := Message{
		Type:    TypeUserInput,
		Content: "看这张图",
		Images:  []ImageData{{MIME: "image/png", Data: "aGVsbG8="}},
	}
	if err := w.Write(in); err != nil {
		t.Fatalf("write: %v", err)
	}

	r := NewReader(&buf)
	var got *Message
	for m := range r.Messages() {
		got = &m
	}
	if got == nil {
		t.Fatal("no message received")
	}
	if got.Content != "看这张图" || len(got.Images) != 1 ||
		got.Images[0].MIME != "image/png" || got.Images[0].Data != "aGVsbG8=" {
		t.Fatalf("images lost in transit: %+v", got)
	}
}
