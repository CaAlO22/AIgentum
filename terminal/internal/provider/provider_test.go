package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"aigentum/terminal/internal/config"
)

const testKeyEnv = "AGENTUM_PROVIDER_TEST_KEY"

func sampleTools() []ToolSpec {
	return []ToolSpec{
		{
			Name:        "shell",
			Description: "run one command",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"command": map[string]any{"type": "string"},
				},
				"required": []string{"command"},
			},
		},
		{Name: "suggest", Description: "suggest a command", Parameters: map[string]any{"type": "object"}},
	}
}

func baseConfig(url string) config.ProviderConfig {
	return config.ProviderConfig{URL: url, Model: "test-model", APIKeyEnv: testKeyEnv}
}

func newSSEServer(t *testing.T, handler func(w http.ResponseWriter, r *http.Request)) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(handler))
	t.Cleanup(srv.Close)
	return srv
}

func asProviderError(t *testing.T, err error) *Error {
	t.Helper()
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	var pe *Error
	if !errors.As(err, &pe) {
		t.Fatalf("expected *Error, got %T: %v", err, err)
	}
	return pe
}

func TestMessageMarshalJSON(t *testing.T) {
	msgs := []Message{
		{Role: "system", Content: "sys"},
		{Role: "user", Content: "你好"},
		{Role: "assistant", Content: "", ToolCalls: []ToolCall{{ID: "call_1", Name: "shell", Arguments: `{"command":"ls"}`}}},
		{Role: "tool", ToolCallID: "call_1", Content: "file.txt"},
	}
	data, err := json.Marshal(msgs)
	if err != nil {
		t.Fatal(err)
	}
	var raw []map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		t.Fatal(err)
	}
	if len(raw) != 4 {
		t.Fatalf("len = %d", len(raw))
	}
	if _, ok := raw[0]["content"]; !ok {
		t.Fatal("ordinary message missing content")
	}
	var tcs []struct {
		ID       string `json:"id"`
		Type     string `json:"type"`
		Function struct {
			Name      string `json:"name"`
			Arguments string `json:"arguments"`
		} `json:"function"`
	}
	if err := json.Unmarshal(raw[2]["tool_calls"], &tcs); err != nil {
		t.Fatal(err)
	}
	if len(tcs) != 1 || tcs[0].Type != "function" || tcs[0].ID != "call_1" || tcs[0].Function.Name != "shell" || tcs[0].Function.Arguments != `{"command":"ls"}` {
		t.Fatalf("unexpected tool_calls: %+v", tcs)
	}
	// arguments must be a JSON string, not an object.
	var toolCallList []map[string]json.RawMessage
	if err := json.Unmarshal(raw[2]["tool_calls"], &toolCallList); err != nil {
		t.Fatal(err)
	}
	var fnRaw map[string]json.RawMessage
	if err := json.Unmarshal(toolCallList[0]["function"], &fnRaw); err != nil {
		t.Fatal(err)
	}
	var argsStr string
	if err := json.Unmarshal(fnRaw["arguments"], &argsStr); err != nil {
		t.Fatalf("arguments should be JSON string: %v", err)
	}

	toolMsg := raw[3]
	var tcid string
	if err := json.Unmarshal(toolMsg["tool_call_id"], &tcid); err != nil || tcid != "call_1" {
		t.Fatalf("tool_call_id = %q, err=%v", tcid, err)
	}

	// UnmarshalJSON roundtrip.
	var back []Message
	if err := json.Unmarshal(data, &back); err != nil {
		t.Fatal(err)
	}
	if len(back[2].ToolCalls) != 1 || back[2].ToolCalls[0].Arguments != `{"command":"ls"}` || back[3].ToolCallID != "call_1" {
		t.Fatalf("roundtrip mismatch: %+v", back)
	}
}

func TestSSESegmentedUTF8MultiDataAndToolFragments(t *testing.T) {
	t.Setenv(testKeyEnv, "secret-test-key-123")

	// Raw JSON payload for Chinese text delta.
	textPayload := `{"choices":[{"index":0,"delta":{"content":"你好，世界"}}]}`

	// Tool call delta fragments; the Chinese command bytes are split mid-rune
	// across separate JSON string fragments to exercise byte reassembly.
	argStr := `{"command":"echo 中文参数"}`
	zh1 := strings.Index(argStr, "中")
	zh2 := strings.Index(argStr, "文")
	argParts := []string{
		argStr[:zh1+1], // 1 byte into 中
		argStr[zh1+1 : zh2+1],
		argStr[zh2+1:],
	}

	mkTool := func(id, name, args string, index int) string {
		var idField string
		if id != "" {
			idField = fmt.Sprintf(`"id":%q,`, id)
		}
		return fmt.Sprintf(`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":%d,%s"type":"function","function":{"name":%q,"arguments":%s}}]}}]}`,
			index, idField, name, quoteRawPreserve(args))
	}

	// Multi-data event (JSON split across two data: lines outside string literals).

	var events []string
	events = append(events, ": keep-alive comment\r\n\r\n")
	events = append(events, "event: message\nid: ev-1\nretry: 50\ndata: "+textPayload+"\n\n")
	events = append(events, "data: {\"choices\":[{\"index\":0,\ndata: \"delta\":{\"content\":\"!\"}}]}\n\n")
	events = append(events, "data: "+mkTool("call_", "", "", 0)+"\n\n")
	events = append(events, "data: "+mkTool("abc123", "sh", argParts[0], 0)+"\n\n")
	events = append(events, "data: "+mkTool("", "ell", argParts[1], 0)+"\n\n")
	events = append(events, "data: "+mkTool("", "", argParts[2], 0)+"\n\n")
	// finish_reason arrives before [DONE]; client must still require [DONE].
	events = append(events, "data: {\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"tool_calls\"}]}\n\n")

	// Variants of final [DONE]: CRLF, no trailing newline, no blank line.
	terminators := map[string]string{
		"crlf":        "data: [DONE]\r\n\r\n",
		"no_newline":  "data: [DONE]",
		"nl_no_blank": "data: [DONE]\n",
		"lf_normal":   "data: [DONE]\n\n",
	}

	for name, term := range terminators {
		t.Run(name, func(t *testing.T) {
			stream := strings.Join(events, "") + term
			srv := newSSEServer(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPost {
					t.Errorf("method = %s", r.Method)
				}
				if ct := r.Header.Get("Content-Type"); ct != "application/json" {
					t.Errorf("Content-Type = %q", ct)
				}
				if accept := r.Header.Get("Accept"); !strings.Contains(accept, "text/event-stream") || !strings.Contains(accept, "application/json") {
					t.Errorf("Accept = %q", accept)
				}
				if auth := r.Header.Get("Authorization"); auth != "Bearer secret-test-key-123" {
					t.Errorf("Authorization = %q", auth)
				}
				bodyBytes, _ := io.ReadAll(r.Body)
				var reqBody map[string]any
				if err := json.Unmarshal(bodyBytes, &reqBody); err != nil {
					t.Errorf("request JSON: %v", err)
				}
				if reqBody["model"] != "test-model" || reqBody["stream"] != true || reqBody["tool_choice"] != "auto" {
					t.Errorf("unexpected request fields: %v", reqBody)
				}
				toolsArr, ok := reqBody["tools"].([]any)
				if !ok || len(toolsArr) != 2 {
					t.Errorf("tools missing: %v", reqBody["tools"])
				}

				w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
				fl, ok := w.(http.Flusher)
				if !ok {
					t.Fatal("no flusher")
				}
				// Write in 3-byte slices so Chinese runes are split across network reads.
				b := []byte(stream)
				for i := 0; i < len(b); i += 3 {
					end := i + 3
					if end > len(b) {
						end = len(b)
					}
					if _, err := w.Write(b[i:end]); err != nil {
						return
					}
					fl.Flush()
				}
			})

			var streamed strings.Builder
			resp, err := NewClient().Complete(context.Background(), baseConfig(srv.URL), []Message{{Role: "user", Content: "hi"}}, sampleTools(), func(s string) {
				streamed.WriteString(s)
			})
			if err != nil {
				t.Fatalf("Complete failed: %v", err)
			}
			if resp.Text != "你好，世界!" {
				t.Fatalf("Text = %q", resp.Text)
			}
			if streamed.String() != resp.Text {
				t.Fatalf("onText accumulated %q != Text %q", streamed.String(), resp.Text)
			}
			if len(resp.ToolCalls) != 1 {
				t.Fatalf("ToolCalls len = %d", len(resp.ToolCalls))
			}
			tc := resp.ToolCalls[0]
			if tc.ID != "call_abc123" || tc.Name != "shell" || tc.Arguments != argStr {
				t.Fatalf("unexpected aggregated ToolCall: %+v (want args %q)", tc, argStr)
			}
			var obj map[string]json.RawMessage
			if err := json.Unmarshal([]byte(tc.Arguments), &obj); err != nil {
				t.Fatalf("aggregated arguments invalid JSON: %v", err)
			}
		})
	}
}

// quoteRawPreserve builds a raw JSON string fragment that may contain partial
// UTF-8 byte sequences (json.Marshal would replace them with U+FFFD).
func quoteRawPreserve(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch c {
		case '"', '\\':
			b.WriteByte('\\')
			b.WriteByte(c)
		default:
			b.WriteByte(c)
		}
	}
	b.WriteByte('"')
	return b.String()
}

func TestRawSplitUTF8InsideArguments(t *testing.T) {
	t.Setenv(testKeyEnv, "k")
	// Build raw JSON payloads with partial UTF-8 bytes inside the arguments string.
	argFull := []byte(`{"command":"中文字"}`)
	mid := strings.Index(string(argFull), "中") + 1 // one byte into 3-byte rune
	p1 := string(argFull[:mid])
	p2 := string(argFull[mid:])

	var sb strings.Builder
	frag := func(s string, withID bool) string {
		idPart := ``
		namePart := ``
		if withID {
			idPart = `"id":"call_u","type":"function",`
			namePart = `"name":"shell",`
		}
		return `data: {"choices":[{"delta":{"tool_calls":[{"index":0,` + idPart + `"function":{` + namePart + `"arguments":` + quoteRawPreserve(s) + `}}]}}]}` + "\n\n"
	}
	sb.WriteString(frag(p1, true))
	sb.WriteString(frag(p2, false))
	sb.WriteString("data: [DONE]\n\n")

	srv := newSSEServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte(sb.String()))
	})
	resp, err := NewClient().Complete(context.Background(), baseConfig(srv.URL), nil, sampleTools(), nil)
	if err != nil {
		t.Fatalf("Complete err: %v", err)
	}
	if len(resp.ToolCalls) != 1 || resp.ToolCalls[0].Arguments != string(argFull) {
		t.Fatalf("got %+v, want args %q", resp.ToolCalls, string(argFull))
	}
}

func TestSSEWithoutContentTypeAndSurrogates(t *testing.T) {
	t.Setenv(testKeyEnv, "no-ct-key")
	srv := newSSEServer(t, func(w http.ResponseWriter, r *http.Request) {
		// Explicitly suppress net/http's Content-Type sniffing.
		w.Header()["Content-Type"] = nil
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"\\uD83D\\uDE00\"}}]}\r\n\r\ndata: [DONE]\r\n\r\n")
	})
	resp, err := NewClient().Complete(context.Background(), baseConfig(srv.URL), nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if resp.Text != "\U0001F600" {
		t.Fatalf("surrogate pair decode = %q", resp.Text)
	}
}

func TestPlainJSONFallback(t *testing.T) {
	t.Setenv(testKeyEnv, "json-key")

	t.Run("content-type json", func(t *testing.T) {
		srv := newSSEServer(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			_, _ = io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"直接回答"},"finish_reason":"stop"}]}`)
		})
		var got string
		resp, err := NewClient().Complete(context.Background(), baseConfig(srv.URL), []Message{{Role: "user", Content: "q"}}, sampleTools(), func(s string) { got += s })
		if err != nil {
			t.Fatal(err)
		}
		if resp.Text != "直接回答" || got != "直接回答" || len(resp.ToolCalls) != 0 {
			t.Fatalf("resp=%+v got=%q", resp, got)
		}
	})

	t.Run("sniff leading brace and tool call", func(t *testing.T) {
		srv := newSSEServer(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/plain")
			_, _ = io.WriteString(w, `  {"choices":[{"message":{"content":null,"tool_calls":[{"id":"c1","type":"function","function":{"name":"shell","arguments":"{\"command\":\"pwd\"}"}}]}}]}`)
		})
		resp, err := NewClient().Complete(context.Background(), baseConfig(srv.URL), nil, sampleTools(), nil)
		if err != nil {
			t.Fatal(err)
		}
		if len(resp.ToolCalls) != 1 || resp.ToolCalls[0].ID != "c1" || resp.ToolCalls[0].Arguments != `{"command":"pwd"}` {
			t.Fatalf("ToolCalls = %+v", resp.ToolCalls)
		}
	})

	t.Run("json rejects bad tool args", func(t *testing.T) {
		srv := newSSEServer(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"choices":[{"message":{"content":"hi","tool_calls":[{"id":"c1","type":"function","function":{"name":"shell","arguments":"[]"}}]}}]}`)
		})
		resp, err := NewClient().Complete(context.Background(), baseConfig(srv.URL), nil, sampleTools(), nil)
		pe := asProviderError(t, err)
		if pe.Kind != ErrInvalid {
			t.Fatalf("kind = %s", pe.Kind)
		}
		if resp != nil && len(resp.ToolCalls) != 0 {
			t.Fatalf("ToolCalls leaked: %+v", resp.ToolCalls)
		}
	})
}

func TestSecondTurnToolResultRequestShape(t *testing.T) {
	t.Setenv(testKeyEnv, "round2-key")
	srv := newSSEServer(t, func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		var body struct {
			Messages []json.RawMessage `json:"messages"`
		}
		if err := json.Unmarshal(data, &body); err != nil || len(body.Messages) != 4 {
			t.Errorf("messages decode failed: %v len=%d", err, len(body.Messages))
		} else {
			var m2 struct {
				Role      string `json:"role"`
				ToolCalls []struct {
					ID       string `json:"id"`
					Type     string `json:"type"`
					Function struct {
						Name      string `json:"name"`
						Arguments string `json:"arguments"`
					} `json:"function"`
				} `json:"tool_calls"`
			}
			if err := json.Unmarshal(body.Messages[2], &m2); err != nil {
				t.Errorf("assistant decode: %v", err)
			}
			if m2.Role != "assistant" || len(m2.ToolCalls) != 1 || m2.ToolCalls[0].ID != "call_42" || m2.ToolCalls[0].Function.Name != "shell" {
				t.Errorf("assistant tool_calls wrong: %+v", m2)
			}
			var m3 map[string]any
			if err := json.Unmarshal(body.Messages[3], &m3); err != nil {
				t.Errorf("tool decode: %v", err)
			}
			if m3["role"] != "tool" || m3["tool_call_id"] != "call_42" || m3["content"] != "exit=0" {
				t.Errorf("tool message wrong: %+v", m3)
			}
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"完成\"}}]}\n\ndata: [DONE]\n\n")
	})

	msgs := []Message{
		{Role: "system", Content: "sys"},
		{Role: "user", Content: "列出文件"},
		{Role: "assistant", ToolCalls: []ToolCall{{ID: "call_42", Name: "shell", Arguments: `{"command":"ls"}`}}},
		{Role: "tool", ToolCallID: "call_42", Content: "exit=0"},
	}
	resp, err := NewClient().Complete(context.Background(), baseConfig(srv.URL), msgs, sampleTools(), nil)
	if err != nil || resp.Text != "完成" {
		t.Fatalf("resp=%+v err=%v", resp, err)
	}
}

func TestToolCallValidationAndIncompleteStreams(t *testing.T) {
	t.Setenv(testKeyEnv, "val-key")

	cases := []struct {
		name      string
		events    string
		tools     []ToolSpec
		wantKind  ErrorKind
		allowKind []ErrorKind
	}{
		{
			name: "missing id",
			events: `data: {"choices":[{"delta":{"content":"先输出一些文字"}}]}

data: {"choices":[{"delta":{"tool_calls":[{"index":0,"type":"function","function":{"name":"shell","arguments":"{}"}}]}}]}

data: [DONE]

`,
			tools:    sampleTools(),
			wantKind: ErrInvalid,
		},
		{
			name: "two concurrent tool calls",
			events: `data: {"choices":[{"delta":{"content":"文字"}}]}

data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"a","function":{"name":"shell","arguments":"{}"}}]}}]}

data: {"choices":[{"delta":{"tool_calls":[{"index":1,"id":"b","function":{"name":"shell","arguments":"{}"}}]}}]}

data: [DONE]

`,
			tools:    sampleTools(),
			wantKind: ErrConcurrentTools,
		},
		{
			name: "duplicate ids across indices",
			events: `data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"dup","function":{"name":"shell","arguments":"{}"}}]}}]}

data: {"choices":[{"delta":{"tool_calls":[{"index":1,"id":"dup","function":{"name":"shell","arguments":"{}"}}]}}]}

data: [DONE]

`,
			tools:     sampleTools(),
			allowKind: []ErrorKind{ErrInvalid, ErrConcurrentTools},
		},
		{
			name: "empty arguments",
			events: `data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"a","function":{"name":"shell","arguments":""}}]}}]}

data: [DONE]

`,
			tools:    sampleTools(),
			wantKind: ErrInvalid,
		},
		{
			name: "array arguments",
			events: `data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"a","function":{"name":"shell","arguments":"[1,2]"}}]}}]}

data: [DONE]

`,
			tools:    sampleTools(),
			wantKind: ErrInvalid,
		},
		{
			name: "null arguments",
			events: `data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"a","function":{"name":"shell","arguments":"null"}}]}}]}

data: [DONE]

`,
			tools:    sampleTools(),
			wantKind: ErrInvalid,
		},
		{
			name: "trailing garbage arguments",
			events: `data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"a","function":{"name":"shell","arguments":"{} extra"}}]}}]}

data: [DONE]

`,
			tools:    sampleTools(),
			wantKind: ErrInvalid,
		},
		{
			name:     "invalid utf8 arguments",
			events:   "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"a\",\"function\":{\"arguments\":\"{\\\"x\\\":\\\"\xff\xfe\\\"}\"}}]}}]}\n\ndata: [DONE]\n\n",
			tools:    sampleTools(),
			wantKind: ErrInvalid,
		},
		{
			name: "unknown tool name",
			events: `data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"a","function":{"name":"evil_tool","arguments":"{}"}}]}}]}

data: [DONE]

`,
			tools:    sampleTools(),
			wantKind: ErrInvalid,
		},
		{
			name: "tools omitted but model calls tool",
			events: `data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"a","function":{"name":"shell","arguments":"{}"}}]}}]}

data: [DONE]

`,
			tools:     nil,
			allowKind: []ErrorKind{ErrNoTools, ErrInvalid},
		},
		{
			name: "eof before DONE despite finish_reason",
			events: `data: {"choices":[{"delta":{"content":"部分文本"}}]}

data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"a","function":{"name":"shell","arguments":"{\"command\":\"ls\"}"}}]}}]}

data: {"choices":[{"delta":{},"finish_reason":"tool_calls"}]}

`,
			tools:    sampleTools(),
			wantKind: ErrIncomplete,
		},
		{
			name: "malformed SSE JSON",
			events: `data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"a","function":{"name":"shell","arguments":"{\"command\":\"ls\"}"}}]}}]}

data: {not-json}

data: [DONE]

`,
			tools:     sampleTools(),
			allowKind: []ErrorKind{ErrInvalid, ErrIncomplete},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := newSSEServer(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = io.WriteString(w, tc.events)
			})
			resp, err := NewClient().Complete(context.Background(), baseConfig(srv.URL), nil, tc.tools, nil)
			pe := asProviderError(t, err)
			if tc.wantKind != "" && pe.Kind != tc.wantKind {
				t.Fatalf("kind = %s (%v), want %s", pe.Kind, pe, tc.wantKind)
			}
			if len(tc.allowKind) > 0 {
				ok := false
				for _, k := range tc.allowKind {
					if pe.Kind == k {
						ok = true
					}
				}
				if !ok {
					t.Fatalf("kind = %s, want one of %v", pe.Kind, tc.allowKind)
				}
			}
			if resp != nil && len(resp.ToolCalls) != 0 {
				t.Fatalf("ToolCalls must be empty on failure, got %+v", resp.ToolCalls)
			}
		})
	}
}

func TestConnectionDropMidStream(t *testing.T) {
	t.Setenv(testKeyEnv, "drop-key")
	srv := newSSEServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"部分\"}}]}\n\ndata: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"x\",\"function\":{\"name\":\"shell\",\"arguments\":\"{}\"}}]}}]}\n\n")
		if fl, ok := w.(http.Flusher); ok {
			fl.Flush()
		}
		hj, ok := w.(http.Hijacker)
		if ok {
			conn, _, _ := hj.Hijack()
			_ = conn.Close()
		}
	})
	var shown strings.Builder
	resp, err := NewClient().Complete(context.Background(), baseConfig(srv.URL), nil, sampleTools(), func(s string) { shown.WriteString(s) })
	pe := asProviderError(t, err)
	if pe.Kind != ErrIncomplete {
		t.Fatalf("kind = %s, want incomplete", pe.Kind)
	}
	if resp != nil && len(resp.ToolCalls) != 0 {
		t.Fatalf("ToolCalls returned on dropped connection: %+v", resp.ToolCalls)
	}
	if shown.String() != "部分" {
		t.Fatalf("streamed text before drop = %q", shown.String())
	}
}

func TestNeverExtractsCommandsFromTextOrCodeFences(t *testing.T) {
	t.Setenv(testKeyEnv, "text-key")
	text := "你可以运行：\n```bash\nrm -rf /\n```\n"
	srv := newSSEServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		payload, _ := json.Marshal(map[string]any{
			"choices": []any{map[string]any{"delta": map[string]any{"content": text}}},
		})
		_, _ = fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", payload)
	})
	resp, err := NewClient().Complete(context.Background(), baseConfig(srv.URL), nil, sampleTools(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(resp.ToolCalls) != 0 || resp.Text != text {
		t.Fatalf("unexpected resp: %+v", resp)
	}
}

func TestHTTPErrorMappingAndSecretRedaction(t *testing.T) {
	secret := "sk-super-secret-abcdef123456"
	t.Setenv(testKeyEnv, secret)

	cases := []struct {
		status    int
		body      string
		wantKind  ErrorKind
		hintWords []string
	}{
		{401, `{"error":{"message":"invalid key sk-super-secret-abcdef123456"}}`, ErrUnauthorized, []string{"api_key_env"}},
		{429, `{"error":{"message":"too many requests"}}`, ErrRateLimit, []string{"重试"}},
		{500, `{"error":{"message":"internal"}}`, ErrUnavailable, nil},
		{502, `bad gateway`, ErrUnavailable, nil},
		{503, `down`, ErrUnavailable, nil},
		{504, `gateway timeout`, ErrUnavailable, nil},
		{400, `{"error":{"message":"function calling / tools are not supported by this model"}}`, ErrNoTools, []string{"纯问答", "工具"}},
		{400, `{"error":{"message":"tools is unsupported"}}`, ErrNoTools, []string{"工具"}},
		{400, `{"error":{"message":"当前模型不支持工具调用"}}`, ErrNoTools, []string{"纯问答"}},
		{404, `{"error":{"message":"model test-model does not exist","code":"model_not_found"}}`, ErrUnavailable, nil},
	}

	for _, tc := range cases {
		srv := newSSEServer(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(tc.status)
			_, _ = io.WriteString(w, tc.body)
		})
		_, err := NewClient().Complete(context.Background(), baseConfig(srv.URL), nil, sampleTools(), nil)
		pe := asProviderError(t, err)
		if pe.Kind != tc.wantKind {
			t.Fatalf("status %d: kind = %s (%v), want %s", tc.status, pe.Kind, pe, tc.wantKind)
		}
		if pe.Status != tc.status {
			t.Fatalf("Status = %d, want %d", pe.Status, tc.status)
		}
		if strings.Contains(err.Error(), secret) || strings.Contains(pe.Detail, secret) || strings.Contains(pe.UserHint(), secret) {
			t.Fatalf("secret leaked in error: %v", err)
		}
		for _, w := range tc.hintWords {
			if !strings.Contains(pe.UserHint(), w) {
				t.Errorf("UserHint %q missing %q", pe.UserHint(), w)
			}
		}
	}

	// Detail cleaning: ANSI, control characters and 200-char cap; key redacted.
	srv := newSSEServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(401)
		_, _ = io.WriteString(w, "\x1b[31mFAIL\x1b[0m\n\r\t\x07"+secret+" "+strings.Repeat("长", 300))
	})
	_, err := NewClient().Complete(context.Background(), baseConfig(srv.URL), nil, sampleTools(), nil)
	pe := asProviderError(t, err)
	if strings.Contains(pe.Detail, "\x1b") || strings.ContainsAny(pe.Detail, "\r\n\t\x07") {
		t.Fatalf("Detail contains ANSI/control chars: %q", pe.Detail)
	}
	if strings.Contains(pe.Detail, secret) || !strings.Contains(pe.Detail, "[redacted]") {
		t.Fatalf("Detail not redacted: %q", pe.Detail)
	}
	if n := utf8.RuneCountInString(pe.Detail); n > 200 {
		t.Fatalf("Detail rune count = %d, want <=200", n)
	}

	// Every ErrorKind has non-empty Error and UserHint.
	for _, k := range []ErrorKind{ErrUnauthorized, ErrRateLimit, ErrUnavailable, ErrTimeout, ErrIncomplete, ErrInvalid, ErrNoTools, ErrMissingKey, ErrTooLarge, ErrConcurrentTools, ErrCancelled} {
		e := &Error{Kind: k, Detail: "d"}
		if e.Error() == "" || e.UserHint() == "" {
			t.Fatalf("empty text for kind %s", k)
		}
	}
}

func TestTimeoutCancellationAndNetworkFailure(t *testing.T) {
	t.Setenv(testKeyEnv, "to-key")

	t.Run("deadline exceeded", func(t *testing.T) {
		srv := newSSEServer(t, func(w http.ResponseWriter, r *http.Request) {
			select {
			case <-time.After(300 * time.Millisecond):
			case <-r.Context().Done():
			}
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, "data: [DONE]\n\n")
		})
		ctx, cancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
		defer cancel()
		start := time.Now()
		_, err := NewClient().Complete(ctx, baseConfig(srv.URL), nil, sampleTools(), nil)
		pe := asProviderError(t, err)
		if pe.Kind != ErrTimeout {
			t.Fatalf("kind = %s, want timeout", pe.Kind)
		}
		if time.Since(start) > 250*time.Millisecond {
			t.Fatal("client did not respect ctx deadline promptly")
		}
	})

	t.Run("cancel mid stream", func(t *testing.T) {
		srv := newSSEServer(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\n")
			if fl, ok := w.(http.Flusher); ok {
				fl.Flush()
			}
			<-r.Context().Done()
		})
		ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
		defer cancel()
		_, err := NewClient().Complete(ctx, baseConfig(srv.URL), nil, sampleTools(), nil)
		// Either timeout (deadline reached) or cancelled (explicit cancel) depending on signal; here deadline -> timeout.
		pe := asProviderError(t, err)
		if pe.Kind != ErrTimeout && pe.Kind != ErrIncomplete {
			t.Fatalf("kind = %s", pe.Kind)
		}

		ctx2, cancel2 := context.WithCancel(context.Background())
		cancel2()
		_, err = NewClient().Complete(ctx2, baseConfig(srv.URL), nil, sampleTools(), nil)
		pe = asProviderError(t, err)
		if pe.Kind != ErrCancelled {
			t.Fatalf("cancelled ctx kind = %s, want cancelled", pe.Kind)
		}
	})

	t.Run("explicit cancel before response body finishes", func(t *testing.T) {
		srv := newSSEServer(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\n")
			if fl, ok := w.(http.Flusher); ok {
				fl.Flush()
			}
			select {
			case <-r.Context().Done():
			case <-time.After(2 * time.Second):
			}
		})
		ctx, cancel := context.WithCancel(context.Background())
		go func() {
			time.Sleep(80 * time.Millisecond)
			cancel()
		}()
		_, err := NewClient().Complete(ctx, baseConfig(srv.URL), nil, sampleTools(), nil)
		pe := asProviderError(t, err)
		if pe.Kind != ErrCancelled {
			t.Fatalf("kind = %s, want cancelled", pe.Kind)
		}
	})

	t.Run("connection refused is unavailable", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
		u := srv.URL
		srv.Close() // immediately close to free port
		_, err := NewClient().Complete(context.Background(), baseConfig(u), nil, sampleTools(), nil)
		pe := asProviderError(t, err)
		if pe.Kind != ErrUnavailable {
			t.Fatalf("kind = %s, want unavailable (%v)", pe.Kind, pe)
		}
	})
}

func TestMaxBytesLimit(t *testing.T) {
	t.Setenv(testKeyEnv, "max-key")

	t.Run("custom small limit SSE framing counted", func(t *testing.T) {
		srv := newSSEServer(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			// Lots of SSE framing/comments with tiny deltas so raw SSE bytes exceed limit.
			for i := 0; i < 200; i++ {
				_, _ = io.WriteString(w, ": padding-comment-line-to-inflate-sse-framing-over-limit\n")
			}
			_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"ok\"}}]}\n\ndata: [DONE]\n\n")
		})
		c := &Client{MaxBytes: 512}
		_, err := c.Complete(context.Background(), baseConfig(srv.URL), nil, sampleTools(), nil)
		pe := asProviderError(t, err)
		if pe.Kind != ErrTooLarge {
			t.Fatalf("kind = %s, want too_large", pe.Kind)
		}
	})

	t.Run("default 2MiB limit on plain JSON", func(t *testing.T) {
		srv := newSSEServer(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"` + strings.Repeat("a", (2<<20)+128) + `"}}]}`))
		})
		_, err := NewClient().Complete(context.Background(), baseConfig(srv.URL), nil, sampleTools(), nil)
		pe := asProviderError(t, err)
		if pe.Kind != ErrTooLarge {
			t.Fatalf("kind = %s, want too_large", pe.Kind)
		}
	})

	t.Run("response exactly at or under limit succeeds", func(t *testing.T) {
		body := "data: {\"choices\":[{\"delta\":{\"content\":\"ok\"}}]}\n\ndata: [DONE]\n\n"
		srv := newSSEServer(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, body)
		})
		c := &Client{MaxBytes: int64(len(body))}
		resp, err := c.Complete(context.Background(), baseConfig(srv.URL), nil, sampleTools(), nil)
		if err != nil || resp.Text != "ok" {
			t.Fatalf("resp=%+v err=%v", resp, err)
		}
	})
}

func TestMissingKeyAndURLValidation(t *testing.T) {
	t.Setenv(testKeyEnv, "")
	var hits atomic.Int32
	srv := newSSEServer(t, func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
	})

	t.Run("missing key", func(t *testing.T) {
		t.Setenv("AG_TEST_DEFINITELY_MISSING_ENV", "")
		cfg := config.ProviderConfig{URL: srv.URL, Model: "m", APIKeyEnv: "AG_TEST_DEFINITELY_MISSING_ENV"}
		_, err := NewClient().Complete(context.Background(), cfg, nil, nil, nil)
		pe := asProviderError(t, err)
		if pe.Kind != ErrMissingKey {
			t.Fatalf("kind = %s, want missing_key", pe.Kind)
		}
		if !strings.Contains(pe.Detail, "AG_TEST_DEFINITELY_MISSING_ENV") {
			t.Fatalf("missing key error should mention variable name: %v", pe)
		}
	})

	t.Run("no auth header when APIKeyEnv empty", func(t *testing.T) {
		srv2 := newSSEServer(t, func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") != "" {
				t.Errorf("unexpected Authorization header: %q", r.Header.Get("Authorization"))
			}
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, "data: [DONE]\n\n")
		})
		cfg := config.ProviderConfig{URL: srv2.URL, Model: "m", APIKeyEnv: ""}
		if _, err := NewClient().Complete(context.Background(), cfg, nil, nil, nil); err != nil {
			t.Fatal(err)
		}
	})

	before := hits.Load()
	badConfigs := []config.ProviderConfig{
		{URL: "", Model: "m"},
		{URL: "   ", Model: "m"},
		{URL: "ftp://127.0.0.1/v1", Model: "m"},
		{URL: "http://nonloopback.invalid/v1", Model: "m"},
		{URL: "http://user:pass@127.0.0.1/v1", Model: "m"},
		{URL: "http://user@localhost/v1", Model: "m"},
		{URL: "://bad-url", Model: "m"},
		{URL: srv.URL, Model: ""},
		{URL: srv.URL, Model: "   "},
	}
	for _, cfg := range badConfigs {
		_, err := NewClient().Complete(context.Background(), cfg, nil, nil, nil)
		pe := asProviderError(t, err)
		if pe.Kind != ErrInvalid {
			t.Errorf("cfg URL=%q Model=%q: kind = %s, want invalid", cfg.URL, cfg.Model, pe.Kind)
		}
	}
	if hits.Load() != before {
		t.Fatal("invalid configs triggered HTTP requests")
	}

	// Loopback http forms and https URL accepted at validation stage (https to closed port fails at transport -> unavailable).
	for _, u := range []string{"http://localhost:1/v1", "http://127.0.0.1:1/v1", "http://[::1]:1/v1", "https://127.0.0.1:1/v1"} {
		cfg := config.ProviderConfig{URL: u, Model: "m", APIKeyEnv: ""}
		_, err := NewClient().Complete(context.Background(), cfg, nil, nil, nil)
		pe := asProviderError(t, err)
		if pe.Kind == ErrInvalid {
			t.Errorf("URL %q wrongly rejected as invalid URL", u)
		}
	}
}

func TestRedirectNotFollowedAndNoCredentialLeak(t *testing.T) {
	t.Setenv(testKeyEnv, "redirect-secret-key")
	var secondHits atomic.Int32
	second := newSSEServer(t, func(w http.ResponseWriter, r *http.Request) {
		secondHits.Add(1)
		t.Errorf("redirect target must not be hit; got Authorization=%q", r.Header.Get("Authorization"))
	})

	for _, code := range []int{http.StatusFound, http.StatusTemporaryRedirect, http.StatusPermanentRedirect} {
		first := newSSEServer(t, func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") != "Bearer redirect-secret-key" {
				t.Errorf("first server missing auth header")
			}
			w.Header().Set("Location", second.URL+"/steal")
			w.WriteHeader(code)
		})
		// Also supply a custom HTTPClient without CheckRedirect to verify we still disable redirects.
		c := &Client{HTTPClient: &http.Client{Timeout: 5 * time.Second}}
		resp, err := c.Complete(context.Background(), baseConfig(first.URL), nil, nil, nil)
		if err == nil || resp != nil {
			t.Fatalf("expected redirect error, got resp=%v err=%v", resp, err)
		}
		pe := asProviderError(t, err)
		if strings.Contains(pe.Error(), "redirect-secret-key") {
			t.Fatalf("key leaked in redirect error: %v", pe)
		}
	}
	if secondHits.Load() != 0 {
		t.Fatalf("second server received %d requests", secondHits.Load())
	}
}

func TestCustomHTTPClientAndDefaults(t *testing.T) {
	t.Setenv(testKeyEnv, "hc-key")
	srv := newSSEServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"ok\"}}]}\n\ndata: [DONE]\n\n")
	})
	custom := &http.Client{Timeout: 3 * time.Second}
	c := &Client{HTTPClient: custom}
	resp, err := c.Complete(context.Background(), baseConfig(srv.URL), nil, nil, nil)
	if err != nil || resp.Text != "ok" {
		t.Fatalf("resp=%+v err=%v", resp, err)
	}
	if custom.CheckRedirect != nil {
		t.Fatal("caller HTTPClient was mutated")
	}
	nc := NewClient()
	if nc == nil || nc.MaxBytes != 0 {
		// MaxBytes 0 is fine (defaults to 2 MiB at use time); NewClient must return non-nil usable client.
		if nc == nil {
			t.Fatal("NewClient returned nil")
		}
	}
	if nc.httpClient().Timeout != 0 {
		t.Fatal("default HTTP client must not set a short timeout; ctx controls deadline")
	}
}

func TestCompleteNormalizesBaseURL(t *testing.T) {
	t.Setenv(testKeyEnv, "base-url-test-key")
	var paths []string
	srv := newSSEServer(t, func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		if r.Header.Get("Authorization") != "Bearer base-url-test-key" {
			t.Errorf("Authorization header mismatch")
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}`)
	})
	for _, base := range []string{srv.URL + "/v1", srv.URL + "/v1/", srv.URL, srv.URL + "/v1/chat/completions"} {
		cfg := baseConfig(base)
		if _, err := NewClient().Complete(context.Background(), cfg, []Message{{Role: "user", Content: "hi"}}, nil, nil); err != nil {
			t.Fatalf("Complete with base %q failed: %v", base, err)
		}
	}
	for i, p := range paths {
		if p != "/v1/chat/completions" {
			t.Fatalf("request %d path = %q, want /v1/chat/completions", i, p)
		}
	}
}
