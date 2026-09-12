package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"

	"aigentum/internal/config"
	"aigentum/internal/fusion"
	"aigentum/internal/llm"
	"aigentum/internal/protocol"
)

// mockServer 依次返回：1) 触发 shell 工具调用的流 2) 纯文本最终回复。
func mockServer(t *testing.T, toolArgs, finalText string) *httptest.Server {
	t.Helper()
	var mu sync.Mutex
	calls := 0
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls++
		n := calls
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		flusher := w.(http.Flusher)
		if n == 1 {
			toolChunk := map[string]any{
				"choices": []map[string]any{{
					"index": 0,
					"delta": map[string]any{
						"role": "assistant",
						"tool_calls": []map[string]any{{
							"index": 0, "id": "call_1", "type": "function",
							"function": map[string]any{"name": "shell", "arguments": toolArgs},
						}},
					},
				}},
			}
			b, _ := jsonMarshal(toolChunk)
			fmt.Fprintf(w, "data: %s\n\n", b)
			fmt.Fprint(w, "data: [DONE]\n\n")
			flusher.Flush()
			return
		}
		for _, part := range splitChunks(finalText) {
			chunk := map[string]any{"choices": []map[string]any{{
				"index": 0, "delta": map[string]any{"content": part},
			}}}
			b, _ := jsonMarshal(chunk)
			fmt.Fprintf(w, "data: %s\n\n", b)
			flusher.Flush()
		}
		fmt.Fprint(w, "data: [DONE]\n\n")
		flusher.Flush()
	}))
}

func jsonMarshal(v any) ([]byte, error) { return json.Marshal(v) }

func splitChunks(s string) []string {
	if len(s) <= 3 {
		return []string{s}
	}
	mid := len(s) / 2
	return []string{s[:mid], s[mid:]}
}

func testConfig(endpoint string) *config.Config {
	return &config.Config{
		Models: config.Models{Primary: "primary-model"},
		API:    config.API{Endpoint: endpoint, APIKey: "test-key"},
		Fusion: config.Fusion{TimeoutSeconds: 30, MaxTokensPerAgent: 1000, WorktreeBase: ".ai"},
	}
}

// allowAll 测试审批人：放行全部工具。
func allowAll(string, string) ApprovalDecision { return ApprovalAllow }

// 全链路：ReAct 循环（思考 -> 工具 -> 结果 -> 最终回复）+ 事件流。
func TestEngineReActLoopEndToEnd(t *testing.T) {
	srv := mockServer(t, `{"command":"echo agentum-e2e-ok"}`, "All done, verification passed.")
	defer srv.Close()

	orig, _ := os.Getwd()
	if err := os.Chdir(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(orig) })

	var mu sync.Mutex
	var events []protocol.Message
	emit := func(m protocol.Message) {
		mu.Lock()
		events = append(events, m)
		mu.Unlock()
	}

	eng, err := New(Options{Config: testConfig(srv.URL), Emitter: emit, Approver: allowAll})
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.Run("please run the echo command"); err != nil {
		t.Fatal(err)
	}

	mu.Lock()
	defer mu.Unlock()
	var toolCalled, toolRan, finalMsg, sessionEnd bool
	for _, m := range events {
		switch m.Type {
		case protocol.TypeToolCall:
			if m.Name == "shell" {
				toolCalled = true
			}
		case protocol.TypeToolResult:
			if strings.Contains(m.Content, "agentum-e2e-ok") && !m.IsError {
				toolRan = true
			}
		case protocol.TypeAssistantMsg:
			if strings.Contains(m.Content, "All done") {
				finalMsg = true
			}
		case protocol.TypeSessionEnd:
			sessionEnd = true
		}
	}
	if !toolCalled || !toolRan || !finalMsg || !sessionEnd {
		t.Fatalf("missing events: toolCalled=%v toolRan=%v finalMsg=%v sessionEnd=%v; events=%+v",
			toolCalled, toolRan, finalMsg, sessionEnd, events)
	}
}

// 硬拦截在引擎层的传导：非 git 目录调用 fusion_subagent 返回 spec 规定错误。
func TestEngineFusionHardConstraint(t *testing.T) {
	orig, _ := os.Getwd()
	if err := os.Chdir(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(orig) })

	cfg := testConfig("http://127.0.0.1:1")
	cfg.Models.Sub = []config.SubModel{{Name: "sub-1"}}
	eng, err := New(Options{Config: cfg, Emitter: func(protocol.Message) {}, Approver: allowAll})
	if err != nil {
		t.Fatal(err)
	}

	tc := llm.ToolCall{ID: "call_f", Type: "function", Function: llm.FunctionCall{
		Name:      "fusion_subagent",
		Arguments: `{"mission_context":"build a blog from scratch","models":"default"}`,
	}}
	result, isErr := eng.execTool(context.Background(), tc)
	if !isErr {
		t.Fatalf("expected error result, got: %s", result)
	}
	for _, want := range []string{
		"strictly forbidden for creating projects from scratch",
		"only allowed for debugging and modifying existing projects",
		"use standard generation or 'subagent' instead",
	} {
		if !strings.Contains(strings.ToLower(result), strings.ToLower(want)) {
			t.Fatalf("result missing %q:\n%s", want, result)
		}
	}
}

// models 参数解析。
func TestResolveFusionModels(t *testing.T) {
	cfg := testConfig("http://x")
	cfg.Models.Sub = []config.SubModel{{Name: "a"}, {Name: "b"}}
	eng, err := New(Options{Config: cfg, Emitter: func(protocol.Message) {}})
	if err != nil {
		t.Fatal(err)
	}

	got, err := eng.resolveFusionModels("default")
	if err != nil || len(got) != 2 {
		t.Fatalf("default: %v %v", got, err)
	}
	got, err = eng.resolveFusionModels(`"a"`)
	if err != nil || len(got) != 1 || got[0] != "a" {
		t.Fatalf("quoted subset: %v %v", got, err)
	}
	if _, err := eng.resolveFusionModels("ghost"); err == nil {
		t.Fatal("unknown model must error")
	}
	if _, err := eng.resolveFusionModels(""); err != nil {
		t.Fatal("empty means default")
	}
}

// /new 会话重置：清空历史，并自动 reject 清理未裁决的 Fusion 现场。
func TestEngineReset(t *testing.T) {
	eng, err := New(Options{Config: testConfig("http://x"), Emitter: func(protocol.Message) {}})
	if err != nil {
		t.Fatal(err)
	}
	eng.history = append(eng.history,
		llm.Message{Role: llm.RoleUser, Content: "q1"},
		llm.Message{Role: llm.RoleAssistant, Content: "a1"})

	// 模拟一个等待裁决的 fusion session
	session := &fusion.Session{ID: "reset-test", Root: t.TempDir()}
	eng.pending = &pendingVerdict{session: session}

	eng.Reset()

	if len(eng.history) != 0 {
		t.Fatalf("history not cleared: %+v", eng.history)
	}
	if eng.pending != nil {
		t.Fatal("pending verdict not cleared")
	}
	if !session.Cleaned() {
		t.Fatal("pending fusion session must be auto-rejected and cleaned up")
	}
	// 幂等：重复 Reset 不 panic
	eng.Reset()
}

// 审批拒绝：副作用工具被 deny 后应返回错误结果且不执行。
func TestEngineApprovalDeny(t *testing.T) {
	srv := mockServer(t, `{"command":"echo should-not-run"}`, "ok, I will not run it.")
	defer srv.Close()

	orig, _ := os.Getwd()
	if err := os.Chdir(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(orig) })

	denyAll := func(string, string) ApprovalDecision { return ApprovalDeny }
	eng, err := New(Options{Config: testConfig(srv.URL), Emitter: func(protocol.Message) {}, Approver: denyAll})
	if err != nil {
		t.Fatal(err)
	}
	tc := llm.ToolCall{ID: "c1", Type: "function", Function: llm.FunctionCall{
		Name: "shell", Arguments: `{"command":"echo should-not-run"}`,
	}}
	result, isErr := eng.execTool(context.Background(), tc)
	if !isErr || !strings.Contains(result, "DENIED") {
		t.Fatalf("expected denial error, got isErr=%v result=%s", isErr, result)
	}

	// read-only 工具免审批
	tcRO := llm.ToolCall{ID: "c2", Type: "function", Function: llm.FunctionCall{
		Name: "list_directory", Arguments: `{"path":"."}`,
	}}
	if _, isErr := eng.execTool(context.Background(), tcRO); isErr {
		t.Fatal("read-only tool must not require approval")
	}
}

// 协议审批往返：无 Approver 时经 approval_request/response 完成审批。
func TestEngineApprovalProtocolRoundtrip(t *testing.T) {
	orig, _ := os.Getwd()
	if err := os.Chdir(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(orig) })

	var eng *Engine
	emit := func(m protocol.Message) {
		if m.Type == protocol.TypeApprovalRequest {
			// 模拟前端异步返回"始终允许"
			go eng.ResolveApproval(m.ID, "always")
		}
	}
	eng, err := New(Options{Config: testConfig("http://x"), Emitter: emit})
	if err != nil {
		t.Fatal(err)
	}
	tc := llm.ToolCall{ID: "c1", Type: "function", Function: llm.FunctionCall{
		Name: "shell", Arguments: `{"command":"echo proto-approval-ok"}`,
	}}
	result, isErr := eng.execTool(context.Background(), tc)
	if isErr || !strings.Contains(result, "proto-approval-ok") {
		t.Fatalf("expected shell to run after approval, got isErr=%v result=%s", isErr, result)
	}
	// "always" 记忆生效：第二次不再发出审批请求
	requested := false
	eng2emit := func(m protocol.Message) {
		if m.Type == protocol.TypeApprovalRequest {
			requested = true
		}
	}
	eng.emit = eng2emit
	if _, isErr := eng.execTool(context.Background(), tc); isErr {
		t.Fatal("second call should be auto-allowed")
	}
	if requested {
		t.Fatal("always decision must be remembered for the session")
	}
}

// 思考增量与用量消息：thinking_delta / usage(开始+最终) 事件随流下发。
func TestEngineEmitsThinkingAndUsage(t *testing.T) {
	sse := `data: {"choices":[{"index":0,"delta":{"reasoning":"hmm"}}]}

data: {"choices":[{"index":0,"delta":{"content":"done"}}]}

data: {"choices":[{"index":0,"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":100,"completion_tokens":20,"total_tokens":120}}

data: [DONE]

`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, sse)
	}))
	defer srv.Close()

	orig, _ := os.Getwd()
	if err := os.Chdir(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(orig) })

	var mu sync.Mutex
	var events []protocol.Message
	eng, err := New(Options{Config: testConfig(srv.URL), Emitter: func(m protocol.Message) {
		mu.Lock()
		events = append(events, m)
		mu.Unlock()
	}})
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.Run("hi"); err != nil {
		t.Fatal(err)
	}

	mu.Lock()
	defer mu.Unlock()
	var thinking, usageStart, usageFinal bool
	for _, m := range events {
		switch m.Type {
		case protocol.TypeThinkingDelta:
			if m.Content == "hmm" {
				thinking = true
			}
		case protocol.TypeUsage:
			if m.IsFinal {
				if m.PromptTokens == 100 && m.CompletionTokens == 20 && m.TotalTokens == 120 && m.Speed > 0 {
					usageFinal = true
				}
			} else if m.PromptTokens > 0 && m.ContextLimit > 0 {
				usageStart = true
			}
		}
	}
	if !thinking || !usageStart || !usageFinal {
		t.Fatalf("thinking=%v usageStart=%v usageFinal=%v; events=%+v", thinking, usageStart, usageFinal, events)
	}
}

// 取消路径：Cancel 后 Run 应发出 status:cancelled 与 session_end，
// 让前端（ag-cui）恢复提示符，不再卡在流式状态。
func TestEngineCancelEmitsSessionEnd(t *testing.T) {
	release := make(chan struct{})
	started := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		// 先发一个增量让流开始，随后挂住等待取消
		fmt.Fprint(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"x\"}}]}\n\n")
		w.(http.Flusher).Flush()
		close(started)
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(func() { close(release) })
	defer srv.Close()

	orig, _ := os.Getwd()
	if err := os.Chdir(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(orig) })

	var mu sync.Mutex
	var events []protocol.Message
	eng, err := New(Options{Config: testConfig(srv.URL), Emitter: func(m protocol.Message) {
		mu.Lock()
		events = append(events, m)
		mu.Unlock()
	}})
	if err != nil {
		t.Fatal(err)
	}

	done := make(chan error, 1)
	go func() { done <- eng.Run("hi") }()
	<-started
	eng.Cancel()
	if err := <-done; err != nil {
		t.Fatalf("cancelled Run returned error: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	var cancelled, sessionEnd bool
	for _, m := range events {
		if m.Type == protocol.TypeStatus && m.Content == "cancelled" {
			cancelled = true
		}
		if m.Type == protocol.TypeSessionEnd {
			sessionEnd = true
		}
	}
	if !cancelled || !sessionEnd {
		t.Fatalf("cancelled=%v sessionEnd=%v; events=%+v", cancelled, sessionEnd, events)
	}
}

// 图像输入：RunWithImages 把图像并入用户消息，请求体应为
// OpenAI 多模态 content 数组形式。
func TestEngineRunWithImages(t *testing.T) {
	var body []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"seen\"}}]}\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer srv.Close()

	orig, _ := os.Getwd()
	if err := os.Chdir(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(orig) })

	eng, err := New(Options{Config: testConfig(srv.URL), Emitter: func(protocol.Message) {}})
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.RunWithImages("describe", []llm.ImagePart{{MIME: "image/png", Data: []byte("png")}}); err != nil {
		t.Fatal(err)
	}
	s := string(body)
	if !strings.Contains(s, `"type":"image_url"`) || !strings.Contains(s, "describe") {
		t.Fatalf("multimodal content array missing in request: %s", s)
	}
}

// 会话持久化与恢复：Run 结束后落盘，新引擎可 Resume。
func TestEngineSessionPersistAndResume(t *testing.T) {
	srv := mockServer(t, `{"command":"echo persist-ok"}`, "done.")
	defer srv.Close()

	work := t.TempDir()
	orig, _ := os.Getwd()
	if err := os.Chdir(work); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(orig) })

	eng, err := New(Options{Config: testConfig(srv.URL), Emitter: func(protocol.Message) {}, Approver: allowAll})
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.Run("hello session"); err != nil {
		t.Fatal(err)
	}
	sid := eng.SessionID()
	if sid == "" {
		t.Fatal("session id must be assigned")
	}

	infos, err := eng.ListSessions()
	if err != nil || len(infos) != 1 || infos[0].ID != sid {
		t.Fatalf("ListSessions: %+v %v", infos, err)
	}

	eng2, err := New(Options{Config: testConfig(srv.URL), Emitter: func(protocol.Message) {}, Approver: allowAll})
	if err != nil {
		t.Fatal(err)
	}
	summary, err := eng2.Resume(sid)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(summary, sid) {
		t.Fatalf("summary mismatch: %s", summary)
	}
	if len(eng2.history) == 0 || eng2.history[0].Content != "hello session" {
		t.Fatalf("history not restored: %+v", eng2.history)
	}
	if eng2.SessionID() != sid {
		t.Fatalf("session id mismatch: %s", eng2.SessionID())
	}

	// 恢复最近会话（空 id）
	eng3, _ := New(Options{Config: testConfig(srv.URL), Emitter: func(protocol.Message) {}, Approver: allowAll})
	if _, err := eng3.Resume(""); err != nil {
		t.Fatal(err)
	}
	if eng3.SessionID() != sid {
		t.Fatalf("latest resume mismatch: %s", eng3.SessionID())
	}
}
