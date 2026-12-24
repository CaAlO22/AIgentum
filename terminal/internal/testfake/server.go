// Package testfake 提供仅监听本机回环地址的脚本化假模型服务，供离线端到端测试复用。
package testfake

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"unicode/utf8"
)

// Event 描述假模型单轮要返回的一个回答或工具调用。
type Event struct {
	Answer string         `json:"answer,omitempty"`
	Tool   string         `json:"tool,omitempty"`
	Args   map[string]any `json:"args,omitempty"`
}

// Turn 描述 cases.json 中一个带脚本和首轮请求契约的任务回合。
type Turn struct {
	ID             string   `json:"id"`
	Input          string   `json:"input"`
	CaptureID      string   `json:"capture_id"`
	ExpectContains []string `json:"expect_request_contains"`
	ExpectExcludes []string `json:"expect_request_excludes"`
	Events         []Event  `json:"events"`
	Decisions      []string `json:"decisions"`
	ExpectBuffer   string   `json:"expect_buffer"`
	Runs           int      `json:"runs"`
}

type turnState struct {
	turn     Turn
	consumed bool
}

type wireMessage struct {
	Role       string `json:"role"`
	Content    string `json:"content"`
	ToolCallID string `json:"tool_call_id"`
	ToolCalls  []struct {
		ID string `json:"id"`
	} `json:"tool_calls"`
}

type chatRequestBody struct {
	Messages []wireMessage `json:"messages"`
}

// Server 是只绑定 127.0.0.1 临时端口的本地 HTTP 假模型服务。方法可并发调用。
type Server struct {
	URL string

	mu          sync.Mutex
	httpSrv     *httptest.Server
	closeOnce   sync.Once
	count       int
	requests    [][]byte
	authHeaders []string
	violations  []string
	callSeq     uint64
	idSuffix    string

	turns      []turnState
	activeIdx  int
	activeStep int

	static    []Event
	staticIdx int
}

var (
	idThenNameRE = regexp.MustCompile(`"id"\s*:\s*"([^"]+)"\s*,\s*"name"\s*:\s*"([^"]+)"`)
	nameThenIDRE = regexp.MustCompile(`"name"\s*:\s*"([^"]+)"\s*,\s*"id"\s*:\s*"([^"]+)"`)
)

// NewTurns 按 cases.json 的 turn 脚本和请求契约回放响应。
func NewTurns(turns []Turn) *Server {
	states := make([]turnState, len(turns))
	for i, turn := range turns {
		states[i] = turnState{turn: cloneTurn(turn)}
	}
	s := &Server{turns: states, activeIdx: -1}
	s.start(s.handleTurns)
	return s
}

// NewStatic 每次 POST 严格按顺序弹出下一个脚本事件，不做 turn 匹配。
func NewStatic(script []Event) *Server {
	events := make([]Event, len(script))
	for i, ev := range script {
		events[i] = cloneEvent(ev)
	}
	s := &Server{static: events, activeIdx: -1}
	s.start(s.handleStatic)
	return s
}

// NewRaw 用自定义 handler 构造服务；外层统一统计请求、请求体和 Authorization 头。
func NewRaw(handler http.HandlerFunc) *Server {
	s := &Server{activeIdx: -1}
	if handler == nil {
		handler = func(w http.ResponseWriter, _ *http.Request) {
			writeJSONError(w, http.StatusInternalServerError, "nil test handler")
		}
	}
	s.start(handler)
	return s
}

func (s *Server) start(handler http.HandlerFunc) {
	s.idSuffix = randomSuffix()
	wrapped := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body []byte
		if r.Body != nil {
			body, _ = io.ReadAll(r.Body)
			_ = r.Body.Close()
			r.Body = io.NopCloser(strings.NewReader(string(body)))
		}
		s.mu.Lock()
		s.count++
		s.requests = append(s.requests, append([]byte(nil), body...))
		if auth := r.Header.Get("Authorization"); auth != "" {
			s.authHeaders = append(s.authHeaders, auth)
		}
		s.mu.Unlock()
		handler(w, r)
	})

	ts := httptest.NewUnstartedServer(wrapped)
	_ = ts.Listener.Close()
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		panic(fmt.Sprintf("testfake listen loopback: %v", err))
	}
	ts.Listener = ln
	ts.Config = &http.Server{Handler: wrapped}
	ts.Start()
	s.httpSrv = ts
	s.URL = "http://" + ln.Addr().String() + "/v1/chat/completions"
}

// Close 关闭本地 HTTP 服务，可重复调用。
func (s *Server) Close() {
	if s == nil {
		return
	}
	s.closeOnce.Do(func() {
		if s.httpSrv != nil {
			s.httpSrv.Close()
		}
	})
}

// URLValue 返回完整 chat/completions URL，与导出字段 URL 相同。
func (s *Server) URLValue() string {
	if s == nil {
		return ""
	}
	return s.URL
}

// Count 返回已收到的请求数。
func (s *Server) Count() int {
	if s == nil {
		return 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.count
}

// Requests 返回收到请求体的深拷贝。
func (s *Server) Requests() [][]byte {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([][]byte, len(s.requests))
	for i, b := range s.requests {
		out[i] = append([]byte(nil), b...)
	}
	return out
}

// AuthHeaders 返回非空 Authorization 头的拷贝；调用方不应打印其中的密钥。
func (s *Server) AuthHeaders() []string {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.authHeaders...)
}

// Violations 返回已记录的脚本契约违背说明（不包含 Authorization 头）。
func (s *Server) Violations() []string {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.violations...)
}

func (s *Server) addViolation(format string, args ...any) {
	s.violations = append(s.violations, fmt.Sprintf(format, args...))
}

func (s *Server) handleStatic(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		s.mu.Lock()
		s.addViolation("static: unexpected HTTP method %s", r.Method)
		s.mu.Unlock()
		writeJSONError(w, http.StatusMethodNotAllowed, "only POST is supported")
		return
	}

	s.mu.Lock()
	var ev Event
	ok := s.staticIdx < len(s.static)
	if ok {
		ev = cloneEvent(s.static[s.staticIdx])
		s.staticIdx++
	} else {
		s.addViolation("static: request #%d exceeded scripted events (%d)", s.staticIdx+1, len(s.static))
	}
	s.mu.Unlock()

	if !ok {
		writeAnswerSSE(w, "假模型脚本已结束。")
		return
	}
	payload, missing := buildEventSSE(ev, nil, s.nextCallID())
	if len(missing) > 0 {
		s.mu.Lock()
		for _, name := range missing {
			s.addViolation("static: unresolved $id placeholder for skill %q", name)
		}
		s.mu.Unlock()
	}
	writeChunkedBytes(w, payload)
}

func (s *Server) handleTurns(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		s.mu.Lock()
		s.addViolation("turns: unexpected HTTP method %s", r.Method)
		s.mu.Unlock()
		writeJSONError(w, http.StatusMethodNotAllowed, "only POST is supported")
		return
	}

	s.mu.Lock()
	body, _ := io.ReadAll(r.Body)
	var parsed chatRequestBody
	if err := json.Unmarshal(body, &parsed); err != nil {
		s.addViolation("turns: invalid JSON request body: %v", err)
		s.mu.Unlock()
		writeJSONError(w, http.StatusBadRequest, "request body is not valid JSON")
		return
	}

	hasTool := false
	for _, m := range parsed.Messages {
		if m.Role == "tool" {
			hasTool = true
			break
		}
	}

	if hasTool {
		if reason, ok := checkToolLinkage(parsed.Messages); !ok {
			s.addViolation("turns: broken tool result linkage: %s", reason)
			s.mu.Unlock()
			writeJSONError(w, http.StatusBadRequest, "tool message does not match preceding assistant tool_call id")
			return
		}
	}

	if s.activeIdx >= 0 {
		if s.activeStep > 0 && !hasTool {
			s.addViolation("turns: active turn %q advanced without a tool result message", s.turns[s.activeIdx].turn.ID)
		}
	} else {
		idx := s.matchTurnLocked(parsed.Messages)
		if idx < 0 {
			s.addViolation("turns: unexpected request with no matching uncompleted turn (requests=%d)", s.count)
			s.mu.Unlock()
			writeAnswerSSE(w, "假模型未匹配到预期任务，已停止。")
			return
		}
		s.turns[idx].consumed = true
		s.activeIdx = idx
		s.activeStep = 0
	}

	cur := &s.turns[s.activeIdx]
	turnLabel := cur.turn.ID
	if turnLabel == "" {
		turnLabel = cur.turn.Input
	}
	if s.activeStep == 0 {
		raw := string(body)
		for _, want := range cur.turn.ExpectContains {
			if !strings.Contains(raw, want) {
				s.addViolation("turns: turn %q missing expected request substring %q", turnLabel, want)
			}
		}
		for _, banned := range cur.turn.ExpectExcludes {
			if strings.Contains(raw, banned) {
				s.addViolation("turns: turn %q contains forbidden request substring %q", turnLabel, banned)
			}
		}
	}

	if s.activeStep >= len(cur.turn.Events) {
		s.addViolation("turns: turn %q exhausted its %d events but another request arrived", turnLabel, len(cur.turn.Events))
		s.activeIdx = -1
		s.activeStep = 0
		s.mu.Unlock()
		writeAnswerSSE(w, "假模型该回合脚本事件已耗尽。")
		return
	}

	ev := cloneEvent(cur.turn.Events[s.activeStep])
	idMap := buildIDMapFromRequest(parsed.Messages)
	s.activeStep++
	if s.activeStep >= len(cur.turn.Events) {
		s.activeIdx = -1
		s.activeStep = 0
	}
	s.mu.Unlock()

	payload, missing := buildEventSSE(ev, idMap, s.nextCallID())
	if len(missing) > 0 {
		s.mu.Lock()
		for _, name := range missing {
			s.addViolation("turns: turn %q unresolved $id placeholder for skill %q", turnLabel, name)
		}
		s.mu.Unlock()
	}
	writeChunkedBytes(w, payload)
}

func (s *Server) matchTurnLocked(msgs []wireMessage) int {
	lastUser := ""
	joinedContent := make([]string, 0, len(msgs))
	for _, m := range msgs {
		joinedContent = append(joinedContent, m.Content)
		if m.Role == "user" {
			lastUser = m.Content
		}
	}
	joined := strings.Join(joinedContent, "\n")

	for i := range s.turns {
		st := &s.turns[i]
		if st.consumed {
			continue
		}
		if matchTurnInput(st.turn.Input, lastUser, joined) {
			return i
		}
	}
	return -1
}

func matchTurnInput(input, lastUser, joinedContent string) bool {
	expected := strings.TrimSpace(stripPrefix(input))
	last := strings.TrimSpace(lastUser)
	trimmedInput := strings.TrimSpace(input)
	isQuestion := strings.HasPrefix(trimmedInput, "？") || strings.HasPrefix(trimmedInput, "?")

	if expected == "" {
		if isQuestion {
			return strings.Contains(last, "上一条命令") || strings.Contains(last, "退出状态") ||
				strings.Contains(joinedContent, "上一条命令") || strings.Contains(joinedContent, "退出状态")
		}
		return last == ""
	}
	if last == expected || strings.Contains(last, expected) {
		return true
	}

	// 显式 Skill（如 /brief-output 参数）会把斜杠命令解析成 Skill 正文加参数消息。
	if strings.HasPrefix(expected, "/") {
		tokenEnd := strings.IndexAny(expected, " \t\n")
		if tokenEnd > 0 && tokenEnd < len(expected) {
			rest := strings.TrimSpace(expected[tokenEnd:])
			if rest != "" && (last == rest || strings.Contains(last, rest)) {
				return true
			}
		}
	}
	return false
}

func stripPrefix(s string) string {
	s = strings.TrimLeft(s, " \t\r\n")
	r, size := utf8.DecodeRuneInString(s)
	switch r {
	case '：', '？', ':', '?':
		return s[size:]
	default:
		return s
	}
}

func checkToolLinkage(msgs []wireMessage) (string, bool) {
	lastAssistant := -1
	toolIDs := map[string]bool{}
	hasToolMsg := false
	for i, m := range msgs {
		if m.Role == "assistant" {
			lastAssistant = i
		}
		if m.Role == "tool" {
			hasToolMsg = true
			if m.ToolCallID != "" {
				toolIDs[m.ToolCallID] = true
			}
		}
	}
	if !hasToolMsg {
		return "no role=tool message", false
	}
	if lastAssistant < 0 || len(msgs[lastAssistant].ToolCalls) == 0 {
		return "no preceding assistant tool_calls message", false
	}
	for _, tc := range msgs[lastAssistant].ToolCalls {
		if tc.ID != "" && toolIDs[tc.ID] {
			return "", true
		}
	}
	return "no tool_call_id matches the latest assistant tool_calls", false
}

func buildIDMapFromRequest(msgs []wireMessage) map[string]string {
	ids := make(map[string]string)
	for _, m := range msgs {
		for _, pair := range idThenNameRE.FindAllStringSubmatch(m.Content, -1) {
			ids[pair[2]] = pair[1]
		}
		for _, pair := range nameThenIDRE.FindAllStringSubmatch(m.Content, -1) {
			ids[pair[1]] = pair[2]
		}
	}
	return ids
}

func (s *Server) nextCallID() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.callSeq++
	return fmt.Sprintf("call_%d_%s", s.callSeq, s.idSuffix)
}

func buildEventSSE(ev Event, ids map[string]string, callID string) ([]byte, []string) {
	if ev.Tool != "" {
		args := ev.Args
		if args == nil {
			args = map[string]any{}
		}
		missing := []string{}
		replaced := substituteIDs(args, ids, &missing)
		encoded, _ := json.Marshal(replaced)
		argText := string(encoded)
		parts := splitArgumentParts(argText)

		var raw strings.Builder
		for i, part := range parts {
			fn := map[string]any{"arguments": part}
			if i == 0 {
				fn["name"] = ev.Tool
			}
			tc := map[string]any{"index": 0, "function": fn}
			if i == 0 {
				tc["id"] = callID
				tc["type"] = "function"
			}
			appendSSEChunk(&raw, map[string]any{
				"index": 0,
				"delta": map[string]any{"tool_calls": []any{tc}},
			})
		}
		appendSSEChunk(&raw, map[string]any{
			"index":         0,
			"delta":         map[string]any{},
			"finish_reason": "tool_calls",
		})
		raw.WriteString("data: [DONE]\n\n")
		return []byte(raw.String()), missing
	}

	parts := splitAnswerParts(ev.Answer)
	var raw strings.Builder
	for _, part := range parts {
		appendSSEChunk(&raw, map[string]any{
			"index": 0,
			"delta": map[string]any{"content": part},
		})
	}
	appendSSEChunk(&raw, map[string]any{
		"index":         0,
		"delta":         map[string]any{},
		"finish_reason": "stop",
	})
	raw.WriteString("data: [DONE]\n\n")
	return []byte(raw.String()), nil
}

func writeAnswerSSE(w http.ResponseWriter, text string) {
	payload, _ := buildEventSSE(Event{Answer: text}, nil, "")
	writeChunkedBytes(w, payload)
}

func appendSSEChunk(sb *strings.Builder, payload map[string]any) {
	b, err := json.Marshal(map[string]any{"choices": []any{payload}})
	if err != nil {
		return
	}
	sb.WriteString("data: ")
	sb.Write(b)
	sb.WriteString("\n\n")
}

func writeChunkedBytes(w http.ResponseWriter, data []byte) {
	h := w.Header()
	h.Set("Content-Type", "text/event-stream; charset=utf-8")
	h.Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)
	flusher, _ := w.(http.Flusher)
	sizes := []int{7, 13, 29, 11, 23}
	for offset, n := 0, 0; offset < len(data); n++ {
		end := offset + sizes[n%len(sizes)]
		if end > len(data) {
			end = len(data)
		}
		if _, err := w.Write(data[offset:end]); err != nil {
			return
		}
		if flusher != nil {
			flusher.Flush()
		}
		offset = end
	}
}

func writeJSONError(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"error": map[string]any{"message": msg, "type": "invalid_request_error"},
	})
}

func splitArgumentParts(s string) []string {
	if s == "" {
		return []string{""}
	}
	targets := []int{5, 11, 7, 9, 6}
	var parts []string
	for pos, ti := 0, 0; pos < len(s); ti++ {
		target := targets[ti%len(targets)]
		end, used := pos, 0
		for end < len(s) {
			_, width := utf8.DecodeRuneInString(s[end:])
			if used > 0 && used+width > target {
				break
			}
			end += width
			used += width
			if used >= target {
				break
			}
		}
		parts = append(parts, s[pos:end])
		pos = end
	}
	return parts
}

func splitAnswerParts(s string) []string {
	runes := []rune(s)
	if len(runes) == 0 {
		return []string{""}
	}
	sizes := []int{2, 4, 3, 5}
	var parts []string
	for i, k := 0, 0; i < len(runes); k++ {
		n := sizes[k%len(sizes)]
		if i+n > len(runes) {
			n = len(runes) - i
		}
		parts = append(parts, string(runes[i:i+n]))
		i += n
	}
	return parts
}

func substituteIDs(v any, ids map[string]string, missing *[]string) any {
	switch x := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, val := range x {
			out[k] = substituteIDs(val, ids, missing)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, val := range x {
			out[i] = substituteIDs(val, ids, missing)
		}
		return out
	case string:
		if strings.HasPrefix(x, "$id:") {
			name := strings.TrimPrefix(x, "$id:")
			if id, ok := ids[name]; ok {
				return id
			}
			*missing = append(*missing, name)
		}
		return x
	default:
		return v
	}
}

func randomSuffix() string {
	var b [5]byte
	if _, err := rand.Read(b[:]); err == nil {
		return hex.EncodeToString(b[:])
	}
	return "local"
}

func cloneTurn(t Turn) Turn {
	out := t
	out.ExpectContains = append([]string(nil), t.ExpectContains...)
	out.ExpectExcludes = append([]string(nil), t.ExpectExcludes...)
	out.Decisions = append([]string(nil), t.Decisions...)
	out.Events = make([]Event, len(t.Events))
	for i, ev := range t.Events {
		out.Events[i] = cloneEvent(ev)
	}
	return out
}

func cloneEvent(ev Event) Event {
	out := ev
	if ev.Args != nil {
		out.Args = make(map[string]any, len(ev.Args))
		for k, v := range ev.Args {
			out.Args[k] = v
		}
	}
	return out
}
