package llm

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

const sseToolCall = `data: {"choices":[{"index":0,"delta":{"role":"assistant","tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"shell","arguments":"{\"command\":\"echo hi\"}"}}]},"finish_reason":null}]}

data: {"choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}

data: [DONE]

`

const sseText = `data: {"choices":[{"index":0,"delta":{"role":"assistant","content":"Hel"},"finish_reason":null}]}

data: {"choices":[{"index":0,"delta":{"content":"lo!"},"finish_reason":null}]}

data: {"choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}

data: [DONE]

`

func TestChatStreamTextDeltas(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, sseText)
	}))
	defer srv.Close()

	c := NewClient(srv.URL, "test-key", "test-model")
	var deltas []string
	resp, err := c.ChatStream(context.Background(), &ChatRequest{Messages: []Message{{Role: RoleUser, Content: "hi"}}},
		func(d string) { deltas = append(deltas, d) }, nil)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(deltas, "") != "Hello!" || resp.Choices[0].Message.Content != "Hello!" {
		t.Fatalf("deltas=%v content=%q", deltas, resp.Choices[0].Message.Content)
	}
	if resp.Choices[0].Message.Role != RoleAssistant {
		t.Fatal("role not assistant")
	}
}

func TestChatStreamToolCallAccumulation(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// 校验请求体：Authorization 与 tools 字段
		var req ChatRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Errorf("bad request body: %v", err)
		}
		if r.Header.Get("Authorization") != "Bearer test-key" {
			t.Errorf("missing auth header")
		}
		if len(req.Tools) == 0 || req.Tools[0].Function.Name != "shell" {
			t.Errorf("tools not passed through: %+v", req.Tools)
		}
		if req.StreamOptions == nil || !req.StreamOptions.IncludeUsage {
			t.Errorf("stream_options.include_usage must be set, got %+v", req.StreamOptions)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, sseToolCall)
	}))
	defer srv.Close()

	c := NewClient(srv.URL, "test-key", "test-model")
	resp, err := c.ChatStream(context.Background(), &ChatRequest{
		Messages: []Message{{Role: RoleUser, Content: "run"}},
		Tools:    []Tool{NewTool("shell", "run", map[string]any{"type": "object"})},
	}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	calls := resp.Choices[0].Message.ToolCalls
	if len(calls) != 1 {
		t.Fatalf("expected 1 tool call, got %d", len(calls))
	}
	if calls[0].ID != "call_1" || calls[0].Function.Name != "shell" || calls[0].Function.Arguments != `{"command":"echo hi"}` {
		t.Fatalf("bad tool call: %+v", calls[0])
	}
}

func TestChatNonStream(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req ChatRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		if req.Stream {
			t.Error("non-stream call must not set stream=true")
		}
		fmt.Fprint(w, `{"id":"1","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"total_tokens":7}}`)
	}))
	defer srv.Close()

	c := NewClient(srv.URL, "", "m")
	resp, err := c.Chat(context.Background(), &ChatRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if resp.Choices[0].Message.Content != "ok" || resp.Usage.TotalTokens != 7 {
		t.Fatalf("unexpected resp: %+v", resp)
	}
}

func TestAPIError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		fmt.Fprint(w, `{"error":{"type":"auth","message":"bad key"}}`)
	}))
	defer srv.Close()

	c := NewClient(srv.URL, "k", "m")
	_, err := c.Chat(context.Background(), &ChatRequest{})
	apiErr, ok := err.(*APIError)
	if !ok || apiErr.StatusCode != 401 || apiErr.Message != "bad key" {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestChatStreamCancellation(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		// 持续输出，永远不结束
		flusher := w.(http.Flusher)
		for i := 0; i < 1000; i++ {
			fmt.Fprint(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"x\"}}]}\n\n")
			flusher.Flush()
		}
	}))
	defer srv.Close()

	ctx, cancel := context.WithCancel(context.Background())
	c := NewClient(srv.URL, "", "m")
	go func() {
		cancel() // 立即取消
	}()
	_, err := c.ChatStream(ctx, &ChatRequest{}, nil, nil)
	if err == nil {
		t.Fatal("expected cancellation error")
	}
}

const sseReasoning = `data: {"choices":[{"index":0,"delta":{"reasoning":"Let me "}}]}

data: {"choices":[{"index":0,"delta":{"reasoning_content":"think..."}}]}

data: {"choices":[{"index":0,"delta":{"content":"Answer"}}]}

data: {"choices":[{"index":0,"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":5,"total_tokens":15}}

data: [DONE]

`

func TestChatStreamReasoningAndUsage(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, sseReasoning)
	}))
	defer srv.Close()

	c := NewClient(srv.URL, "", "m")
	var reasoning, content []string
	resp, err := c.ChatStream(context.Background(), &ChatRequest{}, func(d string) {
		content = append(content, d)
	}, func(d string) {
		reasoning = append(reasoning, d)
	})
	if err != nil {
		t.Fatal(err)
	}
	msg := resp.Choices[0].Message
	if strings.Join(reasoning, "") != "Let me think..." || msg.Reasoning != "Let me think..." {
		t.Fatalf("reasoning deltas=%v aggregated=%q", reasoning, msg.Reasoning)
	}
	if strings.Join(content, "") != "Answer" || msg.Content != "Answer" {
		t.Fatalf("content deltas=%v", content)
	}
	if resp.Usage.PromptTokens != 10 || resp.Usage.CompletionTokens != 5 || resp.Usage.TotalTokens != 15 {
		t.Fatalf("usage not parsed: %+v", resp.Usage)
	}
	// Reasoning 不参与请求序列化
	reqBody, err := json.Marshal(ChatRequest{Messages: []Message{{Role: RoleAssistant, Content: "a", Reasoning: "secret"}}})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(reqBody), "secret") || strings.Contains(string(reqBody), "reasoning") {
		t.Fatalf("reasoning leaked into request body: %s", reqBody)
	}
}

// TestMessageImageMarshalRoundTrip 带图像的消息应序列化为 OpenAI
// 多模态 content 数组（text + image_url data URL），并能无损还原。
func TestMessageImageMarshalRoundTrip(t *testing.T) {
	img := ImagePart{MIME: "image/png", Data: []byte{0x89, 0x50, 0x4E, 0x47, 0x00, 0x01}}
	m := Message{
		Role:    RoleUser,
		Content: "这是什么？",
		Images:  []ImagePart{img},
	}
	b, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	if !strings.Contains(s, `"content":[{"type":"text","text":"这是什么？"}`) {
		t.Fatalf("text part missing: %s", s)
	}
	if !strings.Contains(s, `"type":"image_url"`) || !strings.Contains(s, `"data:image/png;base64,`) {
		t.Fatalf("image_url part missing: %s", s)
	}

	var back Message
	if err := json.Unmarshal(b, &back); err != nil {
		t.Fatal(err)
	}
	if back.Role != RoleUser || back.Content != m.Content {
		t.Fatalf("role/content mismatch: %+v", back)
	}
	if len(back.Images) != 1 || back.Images[0].MIME != "image/png" || !equalBytes(back.Images[0].Data, img.Data) {
		t.Fatalf("images not restored: %+v", back.Images)
	}
}

// TestMessagePlainMarshal 无图像消息保持普通字符串 content 序列化
// （与既有协议/持久化格式完全兼容）。
func TestMessagePlainMarshal(t *testing.T) {
	b, err := json.Marshal(Message{Role: RoleUser, Content: "hi"})
	if err != nil {
		t.Fatal(err)
	}
	if string(b) != `{"role":"user","content":"hi"}` {
		t.Fatalf("unexpected plain marshal: %s", b)
	}

	// assistant 响应（content 为 null / 字符串）解码兼容
	var m Message
	if err := json.Unmarshal([]byte(`{"role":"assistant","content":null}`), &m); err != nil || m.Role != RoleAssistant || m.Content != "" {
		t.Fatalf("null content decode failed: %v %+v", err, m)
	}
	if err := json.Unmarshal([]byte(`{"role":"assistant","content":"ok","tool_calls":[{"id":"1","type":"function","function":{"name":"f","arguments":"{}"}}]}`), &m); err != nil {
		t.Fatal(err)
	}
	if m.Content != "ok" || len(m.ToolCalls) != 1 || m.ToolCalls[0].Function.Name != "f" {
		t.Fatalf("assistant decode mismatch: %+v", m)
	}
}

func equalBytes(a, b []byte) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
