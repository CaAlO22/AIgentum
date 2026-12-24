package provider

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"unicode/utf16"
	"unicode/utf8"

	"aigentum/terminal/internal/config"
)

const (
	defaultMaxBytes = int64(2 << 20) // 2 MiB
	maxErrorBody    = int64(64 << 10)
)

type ToolCall struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

type Message struct {
	Role       string     `json:"role"`
	Content    string     `json:"content,omitempty"`
	ToolCalls  []ToolCall `json:"-"`
	ToolCallID string     `json:"-"`
}

type wireToolCall struct {
	ID       string `json:"id"`
	Type     string `json:"type"`
	Function struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	} `json:"function"`
}

func toWireToolCall(tc ToolCall) wireToolCall {
	w := wireToolCall{ID: tc.ID, Type: "function"}
	w.Function.Name = tc.Name
	w.Function.Arguments = tc.Arguments
	return w
}

func (m Message) MarshalJSON() ([]byte, error) {
	if m.Role == "tool" {
		return json.Marshal(struct {
			Role       string `json:"role"`
			Content    string `json:"content"`
			ToolCallID string `json:"tool_call_id"`
		}{Role: m.Role, Content: m.Content, ToolCallID: m.ToolCallID})
	}
	if len(m.ToolCalls) > 0 {
		wt := make([]wireToolCall, len(m.ToolCalls))
		for i, tc := range m.ToolCalls {
			wt[i] = toWireToolCall(tc)
		}
		return json.Marshal(struct {
			Role      string         `json:"role"`
			Content   string         `json:"content"`
			ToolCalls []wireToolCall `json:"tool_calls"`
		}{Role: m.Role, Content: m.Content, ToolCalls: wt})
	}
	return json.Marshal(struct {
		Role    string `json:"role"`
		Content string `json:"content"`
	}{Role: m.Role, Content: m.Content})
}

func (m *Message) UnmarshalJSON(data []byte) error {
	if m == nil {
		return errors.New("nil Message receiver")
	}
	var raw struct {
		Role       string            `json:"role"`
		Content    string            `json:"content"`
		ToolCallID string            `json:"tool_call_id"`
		ToolCalls  []json.RawMessage `json:"tool_calls"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	out := Message{Role: raw.Role, Content: raw.Content, ToolCallID: raw.ToolCallID}
	for _, item := range raw.ToolCalls {
		var w wireToolCall
		if err := json.Unmarshal(item, &w); err != nil {
			return err
		}
		if w.Function.Name != "" || w.Function.Arguments != "" || w.Type != "" {
			out.ToolCalls = append(out.ToolCalls, ToolCall{ID: w.ID, Name: w.Function.Name, Arguments: w.Function.Arguments})
			continue
		}
		var flat ToolCall
		if err := json.Unmarshal(item, &flat); err != nil {
			return err
		}
		out.ToolCalls = append(out.ToolCalls, flat)
	}
	*m = out
	return nil
}

type ToolSpec struct {
	Name        string
	Description string
	Parameters  map[string]any
}

type Response struct {
	Text      string
	ToolCalls []ToolCall
}

type Client struct {
	HTTPClient *http.Client
	MaxBytes   int64
}

func NewClient() *Client {
	return &Client{}
}

type ErrorKind string

const (
	ErrUnauthorized    ErrorKind = "unauthorized"
	ErrRateLimit       ErrorKind = "rate_limit"
	ErrUnavailable     ErrorKind = "unavailable"
	ErrTimeout         ErrorKind = "timeout"
	ErrIncomplete      ErrorKind = "incomplete"
	ErrInvalid         ErrorKind = "invalid"
	ErrNoTools         ErrorKind = "no_tools"
	ErrMissingKey      ErrorKind = "missing_key"
	ErrTooLarge        ErrorKind = "too_large"
	ErrConcurrentTools ErrorKind = "concurrent_tools"
	ErrCancelled       ErrorKind = "cancelled"
)

type Error struct {
	Kind   ErrorKind
	Status int
	Detail string
}

func (e *Error) Error() string {
	if e == nil {
		return "<nil>"
	}
	if e.Status != 0 {
		if e.Detail != "" {
			return fmt.Sprintf("provider error %s (HTTP %d): %s", e.Kind, e.Status, e.Detail)
		}
		return fmt.Sprintf("provider error %s (HTTP %d)", e.Kind, e.Status)
	}
	if e.Detail != "" {
		return fmt.Sprintf("provider error %s: %s", e.Kind, e.Detail)
	}
	return fmt.Sprintf("provider error %s", e.Kind)
}

func (e *Error) UserHint() string {
	if e == nil {
		return "模型请求失败，请稍后重试"
	}
	switch e.Kind {
	case ErrUnauthorized:
		return "鉴权失败（401），请检查 api_key_env 对应的环境变量是否已设置有效密钥"
	case ErrRateLimit:
		return "请求触发限流或配额不足（429），请稍后重试或检查账户配额"
	case ErrUnavailable:
		return "模型服务不可用或连接失败，请检查网络、provider.url 服务地址和模型名称"
	case ErrTimeout:
		return "请求超时，请检查网络连接和模型服务地址，或稍后重试"
	case ErrIncomplete:
		return "模型服务连接中断，响应未完整返回且未执行工具，请重新提交"
	case ErrInvalid:
		return "模型返回格式无效或工具参数不合法，未执行任何工具，请重试或更换模型"
	case ErrNoTools:
		return "该服务/模型可能不支持工具调用，可改用纯问答或更换支持工具的模型"
	case ErrMissingKey:
		return "缺少模型密钥，请设置 api_key_env 指向的环境变量后重试"
	case ErrTooLarge:
		return "模型响应超过单次大小上限，已停止接收且未执行工具，请缩小范围后重试"
	case ErrConcurrentTools:
		return "模型在一轮中返回了多个并发工具调用，已全部拒绝，请重试"
	case ErrCancelled:
		return "模型请求已取消，未执行任何工具"
	default:
		return "模型请求失败，请检查配置后重试"
	}
}

var errTooLarge = errors.New("response exceeds max bytes")

var ansiRE = regexp.MustCompile(`\x1b(?:\][^\x07\x1b]*(?:\x07|\x1b\\)|\[[0-?]*[ -/]*[@-~]|[@-_])`)

func cleanDetail(s, apiKey string) string {
	if apiKey != "" {
		s = strings.ReplaceAll(s, apiKey, "[redacted]")
		s = strings.ReplaceAll(s, url.QueryEscape(apiKey), "[redacted]")
	}
	s = ansiRE.ReplaceAllString(s, "")
	s = strings.Map(func(r rune) rune {
		if r < 32 || r == 127 || r == 0x2028 || r == 0x2029 {
			return ' '
		}
		return r
	}, s)
	s = strings.Join(strings.Fields(s), " ")
	runes := []rune(s)
	if len(runes) > 200 {
		s = string(runes[:200])
	}
	return s
}

func isLoopbackHost(h string) bool {
	h = strings.ToLower(h)
	if h == "localhost" || h == "::1" {
		return true
	}
	if strings.HasPrefix(h, "127.") {
		return true
	}
	return false
}

func validateProvider(cfg config.ProviderConfig) (string, error) {
	rawURL := strings.TrimSpace(cfg.URL)
	if rawURL == "" {
		return "", &Error{Kind: ErrInvalid, Detail: "provider.url 不能为空"}
	}
	u, err := url.Parse(rawURL)
	if err != nil || u.Host == "" || u.Hostname() == "" || u.User != nil || strings.ContainsAny(rawURL, " \t\r\n") {
		return "", &Error{Kind: ErrInvalid, Detail: "provider.url 不是合法地址（不能包含用户名密码或空白字符）"}
	}
	switch u.Scheme {
	case "https":
	case "http":
		if !isLoopbackHost(u.Hostname()) {
			return "", &Error{Kind: ErrInvalid, Detail: "非回环 provider.url 必须使用 https"}
		}
	default:
		return "", &Error{Kind: ErrInvalid, Detail: "provider.url 仅支持 https 或回环 http"}
	}
	if strings.TrimSpace(cfg.Model) == "" {
		return "", &Error{Kind: ErrInvalid, Detail: "provider.model 不能为空"}
	}
	apiKey := ""
	if cfg.APIKeyEnv != "" {
		apiKey, _, _ = config.LookupEnvKey(cfg.APIKeyEnv)
		if apiKey == "" {
			return "", &Error{Kind: ErrMissingKey, Detail: fmt.Sprintf("环境变量 %s 未设置或为空（支持当前会话、用户或系统环境变量；新设置的持久环境变量可直接读取，也可在 /model 第 4 项填入本次临时密钥）", cfg.APIKeyEnv)}
		}
	}
	return apiKey, nil
}

func (c *Client) httpClient() *http.Client {
	var hc http.Client
	if c != nil && c.HTTPClient != nil {
		hc = *c.HTTPClient
	}
	hc.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		return http.ErrUseLastResponse
	}
	return &hc
}

func (c *Client) maxBytes() int64 {
	if c == nil || c.MaxBytes <= 0 {
		return defaultMaxBytes
	}
	return c.MaxBytes
}

type maxBytesReader struct {
	r   io.Reader
	n   int64
	max int64
}

func (r *maxBytesReader) Read(p []byte) (int, error) {
	if r.n >= r.max+1 {
		return 0, errTooLarge
	}
	remain := r.max + 1 - r.n
	if int64(len(p)) > remain {
		p = p[:remain]
	}
	n, err := r.r.Read(p)
	r.n += int64(n)
	if r.n > r.max {
		// Drop bytes that cross the limit so callers never process over-limit data.
		return 0, errTooLarge
	}
	return n, err
}

type requestToolFunction struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	Parameters  map[string]any `json:"parameters"`
}

type requestTool struct {
	Type     string              `json:"type"`
	Function requestToolFunction `json:"function"`
}

type chatRequest struct {
	Model      string        `json:"model"`
	Messages   []Message     `json:"messages"`
	Stream     bool          `json:"stream"`
	Tools      []requestTool `json:"tools,omitempty"`
	ToolChoice string        `json:"tool_choice,omitempty"`
}

func buildRequestBody(cfg config.ProviderConfig, messages []Message, tools []ToolSpec) ([]byte, error) {
	body := chatRequest{
		Model:    cfg.Model,
		Messages: messages,
		Stream:   true,
	}
	if body.Messages == nil {
		body.Messages = []Message{}
	}
	if len(tools) > 0 {
		body.Tools = make([]requestTool, 0, len(tools))
		for _, t := range tools {
			params := t.Parameters
			if params == nil {
				params = map[string]any{"type": "object"}
			}
			body.Tools = append(body.Tools, requestTool{
				Type: "function",
				Function: requestToolFunction{
					Name:        t.Name,
					Description: t.Description,
					Parameters:  params,
				},
			})
		}
		body.ToolChoice = "auto"
	}
	return json.Marshal(body)
}

func (c *Client) Complete(ctx context.Context, cfg config.ProviderConfig, messages []Message, tools []ToolSpec, onText func(string)) (*Response, error) {
	return c.CompleteWithProgress(ctx, cfg, messages, tools, onText, nil)
}

// CompleteWithProgress reports optional provider reasoning separately from the answer.
// Progress is transient and must never become part of the conversation.
func (c *Client) CompleteWithProgress(ctx context.Context, cfg config.ProviderConfig, messages []Message, tools []ToolSpec, onText, onProgress func(string)) (*Response, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, mapContextError(ctx, err, "")
	}
	apiKey, err := validateProvider(cfg)
	if err != nil {
		return nil, err
	}
	payload, err := buildRequestBody(cfg, messages, tools)
	if err != nil {
		return nil, &Error{Kind: ErrInvalid, Detail: "无法编码请求体"}
	}
	reqURL := config.NormalizeChatCompletionsURL(cfg.URL)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, reqURL, bytes.NewReader(payload))
	if err != nil {
		return nil, &Error{Kind: ErrInvalid, Detail: "无法构造请求"}
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream, application/json")
	if apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+apiKey)
	}

	resp, err := c.httpClient().Do(req)
	if err != nil {
		return nil, mapTransportError(ctx, err, apiKey, ErrUnavailable)
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, c.httpStatusError(ctx, resp, apiKey)
	}

	maxBytes := c.maxBytes()
	if resp.ContentLength > maxBytes {
		return nil, &Error{Kind: ErrTooLarge, Detail: "响应体超过大小上限"}
	}

	limited := &maxBytesReader{r: resp.Body, max: maxBytes}
	br := bufio.NewReaderSize(limited, 64*1024)
	contentType := strings.ToLower(resp.Header.Get("Content-Type"))
	isJSON := strings.Contains(contentType, "application/json")
	if !isJSON {
		first, err := firstNonSpaceByte(br)
		if err == nil && first == '{' {
			isJSON = true
		} else if err != nil && !errors.Is(err, io.EOF) {
			return nil, c.streamReadError(ctx, err, apiKey)
		}
	}

	if isJSON {
		return c.completeJSON(ctx, br, onText, onProgress, tools, apiKey)
	}
	return c.completeSSE(ctx, br, onText, onProgress, tools, apiKey)
}

func firstNonSpaceByte(br *bufio.Reader) (byte, error) {
	const maxScan = 65536
	for offset := 0; offset < maxScan; offset++ {
		data, err := br.Peek(offset + 1)
		if len(data) > offset {
			b := data[offset]
			if b != ' ' && b != '\t' && b != '\r' && b != '\n' {
				return b, nil
			}
		}
		if err != nil {
			return 0, err
		}
	}
	return 0, nil
}

func (c *Client) completeJSON(ctx context.Context, r io.Reader, onText, onProgress func(string), tools []ToolSpec, apiKey string) (*Response, error) {
	data, err := io.ReadAll(r)
	if err != nil {
		return nil, c.streamReadError(ctx, err, apiKey)
	}
	var parsed struct {
		Choices []struct {
			Message struct {
				ProgressFields
				Content   json.RawMessage `json:"content"`
				ToolCalls []struct {
					ID       json.RawMessage `json:"id"`
					Type     string          `json:"type"`
					Function struct {
						Name      json.RawMessage `json:"name"`
						Arguments json.RawMessage `json:"arguments"`
					} `json:"function"`
				} `json:"tool_calls"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(data, &parsed); err != nil || len(parsed.Choices) == 0 {
		return nil, &Error{Kind: ErrInvalid, Detail: "响应不是有效的 Chat Completions JSON"}
	}
	msg := parsed.Choices[0].Message
	msg.report(onProgress)
	text, derr := decodeOptionalString(msg.Content)
	if derr != nil {
		return nil, &Error{Kind: ErrInvalid, Detail: "响应 content 字段无效"}
	}
	if text != "" && onText != nil {
		onText(text)
	}
	calls := make([]ToolCall, 0, len(msg.ToolCalls))
	for _, tc := range msg.ToolCalls {
		id, err1 := decodeOptionalString(tc.ID)
		name, err2 := decodeOptionalString(tc.Function.Name)
		args, err3 := decodeOptionalString(tc.Function.Arguments)
		if err1 != nil || err2 != nil || err3 != nil {
			return &Response{Text: text, ToolCalls: nil}, &Error{Kind: ErrInvalid, Detail: "工具调用字段格式无效"}
		}
		calls = append(calls, ToolCall{ID: id, Name: name, Arguments: args})
	}
	valid, verr := validateToolCalls(calls, tools)
	if verr != nil {
		return &Response{Text: text, ToolCalls: nil}, verr
	}
	return &Response{Text: text, ToolCalls: valid}, nil
}

func validateToolCalls(calls []ToolCall, tools []ToolSpec) ([]ToolCall, *Error) {
	if len(calls) > 1 {
		return nil, &Error{Kind: ErrConcurrentTools, Detail: "同一轮返回了多个工具调用，已拒绝"}
	}
	allowed := make(map[string]bool, len(tools))
	for _, t := range tools {
		allowed[t.Name] = true
	}
	seen := make(map[string]bool, len(calls))
	for _, tc := range calls {
		if strings.TrimSpace(tc.ID) == "" || !utf8.ValidString(tc.ID) {
			return nil, &Error{Kind: ErrInvalid, Detail: "工具调用缺少有效 ID，未执行"}
		}
		if seen[tc.ID] {
			return nil, &Error{Kind: ErrInvalid, Detail: "工具调用 ID 重复，未执行"}
		}
		seen[tc.ID] = true
		if tc.Name == "" || !utf8.ValidString(tc.Name) {
			return nil, &Error{Kind: ErrInvalid, Detail: "工具调用名称为空或无效，未执行"}
		}
		if len(tools) == 0 {
			return nil, &Error{Kind: ErrNoTools, Detail: "未提供工具但模型返回了工具调用，未执行"}
		}
		if !allowed[tc.Name] {
			return nil, &Error{Kind: ErrInvalid, Detail: "工具调用不在本次提供的工具列表中，未执行"}
		}
		if tc.Arguments == "" || !utf8.ValidString(tc.Arguments) {
			return nil, &Error{Kind: ErrInvalid, Detail: "工具参数为空或不是有效 UTF-8，未执行"}
		}
		var obj map[string]json.RawMessage
		if err := json.Unmarshal([]byte(tc.Arguments), &obj); err != nil || obj == nil {
			return nil, &Error{Kind: ErrInvalid, Detail: "工具参数不是合法 JSON 对象，未执行"}
		}
	}
	return append([]ToolCall(nil), calls...), nil
}

func (c *Client) httpStatusError(ctx context.Context, resp *http.Response, apiKey string) *Error {
	data, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBody))
	if ctx != nil && ctx.Err() != nil {
		return mapContextError(ctx, ctx.Err(), apiKey)
	}
	msg, combined := extractErrorMessage(data)
	if strings.TrimSpace(msg) == "" {
		msg = string(data)
	}
	if msg == "" {
		msg = http.StatusText(resp.StatusCode)
	}
	detail := cleanDetail(msg, apiKey)
	status := resp.StatusCode

	switch {
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		return &Error{Kind: ErrUnauthorized, Status: status, Detail: detail}
	case status == http.StatusTooManyRequests:
		return &Error{Kind: ErrRateLimit, Status: status, Detail: detail}
	case status == http.StatusBadRequest && isToolUnsupported(combined):
		return &Error{Kind: ErrNoTools, Status: status, Detail: detail}
	case status == http.StatusNotFound || isModelNotFound(combined):
		return &Error{Kind: ErrUnavailable, Status: status, Detail: detail}
	case status >= 500 && status <= 599:
		return &Error{Kind: ErrUnavailable, Status: status, Detail: detail}
	case status >= 300 && status < 400:
		return &Error{Kind: ErrUnavailable, Status: status, Detail: cleanDetail("服务返回重定向，已拒绝跟随", apiKey)}
	default:
		if ctx.Err() != nil {
			return mapContextError(ctx, ctx.Err(), apiKey)
		}
		return &Error{Kind: ErrUnavailable, Status: status, Detail: detail}
	}
}

func extractErrorMessage(data []byte) (msg, combined string) {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return "", strings.ToLower(string(data))
	}
	parts := []string{string(data)}
	if e, ok := raw["error"]; ok {
		var obj struct {
			Message string          `json:"message"`
			Type    string          `json:"type"`
			Code    json.RawMessage `json:"code"`
		}
		if json.Unmarshal(e, &obj) == nil {
			if obj.Message != "" {
				msg = obj.Message
			}
			parts = append(parts, obj.Message, obj.Type, string(obj.Code))
		} else {
			var s string
			if json.Unmarshal(e, &s) == nil {
				msg = s
				parts = append(parts, s)
			}
		}
	}
	if m, ok := raw["message"]; ok {
		var s string
		if json.Unmarshal(m, &s) == nil {
			if msg == "" {
				msg = s
			}
			parts = append(parts, s)
		}
	}
	return msg, strings.ToLower(strings.Join(parts, " "))
}

func isToolUnsupported(combinedLower string) bool {
	if !strings.Contains(combinedLower, "tool") && !strings.Contains(combinedLower, "function") &&
		!strings.Contains(combinedLower, "工具") && !strings.Contains(combinedLower, "函数") {
		return false
	}
	phrases := []string{
		"not support", "unsupported", "doesn't support", "does not support",
		"no support", "not available", "not enabled", "not allowed",
		"cannot use", "can't use", "do not support", "不支持", "未启用",
	}
	for _, p := range phrases {
		if strings.Contains(combinedLower, p) {
			return true
		}
	}
	return false
}

func isModelNotFound(combinedLower string) bool {
	return strings.Contains(combinedLower, "model not found") ||
		strings.Contains(combinedLower, "model_not_found") ||
		(strings.Contains(combinedLower, "model") && strings.Contains(combinedLower, "does not exist"))
}

func mapContextError(ctx context.Context, err error, apiKey string) *Error {
	if errors.Is(err, context.Canceled) || (ctx != nil && errors.Is(ctx.Err(), context.Canceled)) {
		return &Error{Kind: ErrCancelled, Detail: "请求已取消"}
	}
	if errors.Is(err, context.DeadlineExceeded) || (ctx != nil && errors.Is(ctx.Err(), context.DeadlineExceeded)) {
		return &Error{Kind: ErrTimeout, Detail: "请求超时"}
	}
	return &Error{Kind: ErrUnavailable, Detail: cleanDetail(err.Error(), apiKey)}
}

func mapTransportError(ctx context.Context, err error, apiKey string, fallback ErrorKind) *Error {
	if ctx != nil && ctx.Err() != nil {
		return mapContextError(ctx, err, apiKey)
	}
	if errors.Is(err, context.Canceled) {
		return &Error{Kind: ErrCancelled, Detail: "请求已取消"}
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return &Error{Kind: ErrTimeout, Detail: "请求超时"}
	}
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return &Error{Kind: ErrTimeout, Detail: cleanDetail(err.Error(), apiKey)}
	}
	if errors.Is(err, errTooLarge) {
		return &Error{Kind: ErrTooLarge, Detail: "响应超过大小上限"}
	}
	return &Error{Kind: fallback, Detail: cleanDetail(err.Error(), apiKey)}
}

type streamToolCallDelta struct {
	Index    *int            `json:"index"`
	ID       json.RawMessage `json:"id"`
	Type     string          `json:"type"`
	Function struct {
		Name      json.RawMessage `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	} `json:"function"`
}

type ProgressFields struct {
	ReasoningContent json.RawMessage `json:"reasoning_content"`
	Reasoning        json.RawMessage `json:"reasoning"`
}

func (p ProgressFields) report(cb func(string)) {
	if cb == nil {
		return
	}
	for _, raw := range []json.RawMessage{p.ReasoningContent, p.Reasoning} {
		if text, err := decodeOptionalString(raw); err == nil && text != "" {
			cb(text)
			return
		}
	}
}

type streamChunk struct {
	Choices []struct {
		Index *int `json:"index"`
		Delta struct {
			ProgressFields
			Content   json.RawMessage       `json:"content"`
			ToolCalls []streamToolCallDelta `json:"tool_calls"`
		} `json:"delta"`
		FinishReason json.RawMessage `json:"finish_reason"`
	} `json:"choices"`
}

// decodeOptionalString decodes a JSON string (or null/absent) without rewriting
// non-ASCII bytes, so raw UTF-8 split across argument deltas can be reassembled.
func decodeOptionalString(raw json.RawMessage) (string, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return "", nil
	}
	if len(trimmed) < 2 || trimmed[0] != '"' || trimmed[len(trimmed)-1] != '"' {
		return "", errors.New("not a JSON string")
	}
	inner := trimmed[1 : len(trimmed)-1]
	out := make([]byte, 0, len(inner))
	for i := 0; i < len(inner); i++ {
		b := inner[i]
		if b == '"' || b < 0x20 {
			return "", errors.New("invalid character in JSON string")
		}
		if b != '\\' {
			out = append(out, b)
			continue
		}
		i++
		if i >= len(inner) {
			return "", errors.New("unterminated escape")
		}
		switch inner[i] {
		case '"', '\\', '/':
			out = append(out, inner[i])
		case 'b':
			out = append(out, '\b')
		case 'f':
			out = append(out, '\f')
		case 'n':
			out = append(out, '\n')
		case 'r':
			out = append(out, '\r')
		case 't':
			out = append(out, '\t')
		case 'u':
			if i+4 >= len(inner) {
				return "", errors.New("short unicode escape")
			}
			r, ok := parseHex4(inner[i+1 : i+5])
			if !ok {
				return "", errors.New("invalid unicode escape")
			}
			i += 4
			if utf16.IsSurrogate(r) {
				if i+6 < len(inner) && inner[i+1] == '\\' && inner[i+2] == 'u' {
					r2, ok2 := parseHex4(inner[i+3 : i+7])
					if ok2 {
						decoded := utf16.DecodeRune(r, r2)
						if decoded != utf8.RuneError {
							out = utf8.AppendRune(out, decoded)
							i += 6
							continue
						}
					}
				}
				out = utf8.AppendRune(out, utf8.RuneError)
				continue
			}
			out = utf8.AppendRune(out, r)
		default:
			return "", errors.New("invalid escape")
		}
	}
	return string(out), nil
}

func parseHex4(b []byte) (rune, bool) {
	var r rune
	for _, c := range b {
		r <<= 4
		switch {
		case c >= '0' && c <= '9':
			r |= rune(c - '0')
		case c >= 'a' && c <= 'f':
			r |= rune(c-'a') + 10
		case c >= 'A' && c <= 'F':
			r |= rune(c-'A') + 10
		default:
			return 0, false
		}
	}
	return r, true
}

type toolAggKey struct {
	choice int
	index  int
}

type toolAccumulator struct {
	id   strings.Builder
	name strings.Builder
	args strings.Builder
}

func parseSSEField(line string) (field, value string) {
	idx := strings.IndexByte(line, ':')
	if idx < 0 {
		return line, ""
	}
	field = line[:idx]
	value = line[idx+1:]
	if strings.HasPrefix(value, " ") {
		value = value[1:]
	}
	return field, value
}

func (c *Client) completeSSE(ctx context.Context, br *bufio.Reader, onText, onProgress func(string), tools []ToolSpec, apiKey string) (*Response, error) {
	var (
		textBuilder strings.Builder
		dataLines   []string
		aggOrder    []toolAggKey
		agg         = make(map[toolAggKey]*toolAccumulator)
		firstLine   = true
		done        = false
	)

	dispatch := func() (bool, *Error) {
		if len(dataLines) == 0 {
			return false, nil
		}
		payload := strings.Join(dataLines, "\n")
		if strings.TrimSpace(payload) == "[DONE]" {
			return true, nil
		}
		var chunk streamChunk
		if err := json.Unmarshal([]byte(payload), &chunk); err != nil {
			return false, &Error{Kind: ErrInvalid, Detail: "SSE data 不是有效 JSON"}
		}
		for pos, ch := range chunk.Choices {
			choiceIdx := pos
			if ch.Index != nil {
				choiceIdx = *ch.Index
			}
			if choiceIdx == 0 {
				ch.Delta.report(onProgress)
			}
			content, derr := decodeOptionalString(ch.Delta.Content)
			if derr != nil {
				return false, &Error{Kind: ErrInvalid, Detail: "SSE delta.content 格式无效"}
			}
			if content != "" {
				textBuilder.WriteString(content)
				if onText != nil {
					onText(content)
				}
			}
			for _, tc := range ch.Delta.ToolCalls {
				id, err1 := decodeOptionalString(tc.ID)
				name, err2 := decodeOptionalString(tc.Function.Name)
				args, err3 := decodeOptionalString(tc.Function.Arguments)
				if err1 != nil || err2 != nil || err3 != nil {
					return false, &Error{Kind: ErrInvalid, Detail: "SSE tool_calls 字段格式无效"}
				}
				toolIdx := 0
				if tc.Index != nil {
					toolIdx = *tc.Index
				}
				key := toolAggKey{choice: choiceIdx, index: toolIdx}
				acc, ok := agg[key]
				if !ok {
					acc = &toolAccumulator{}
					agg[key] = acc
					aggOrder = append(aggOrder, key)
				}
				acc.id.WriteString(id)
				acc.name.WriteString(name)
				acc.args.WriteString(args)
			}
		}
		return false, nil
	}

	for !done {
		line, err := br.ReadString('\n')
		if len(line) > 0 {
			line = strings.TrimSuffix(line, "\n")
			line = strings.TrimSuffix(line, "\r")
			if firstLine {
				line = strings.TrimPrefix(line, "\ufeff")
			}
			firstLine = false
			if line == "" {
				isDone, derr := dispatch()
				dataLines = nil
				if derr != nil {
					return &Response{Text: textBuilder.String(), ToolCalls: nil}, derr
				}
				if isDone {
					done = true
					break
				}
			} else if !strings.HasPrefix(line, ":") {
				field, value := parseSSEField(line)
				if field == "data" {
					dataLines = append(dataLines, value)
				}
			}
		}
		if err != nil {
			if ctx != nil && ctx.Err() != nil {
				return &Response{Text: textBuilder.String(), ToolCalls: nil}, mapContextError(ctx, err, apiKey)
			}
			if errors.Is(err, io.EOF) {
				// Tolerate a final `data: [DONE]` line without a closing blank line or newline.
				if len(dataLines) > 0 && strings.TrimSpace(strings.Join(dataLines, "\n")) == "[DONE]" {
					done = true
					break
				}
				return &Response{Text: textBuilder.String(), ToolCalls: nil},
					&Error{Kind: ErrIncomplete, Detail: "SSE 流在 [DONE] 之前结束"}
			}
			return &Response{Text: textBuilder.String(), ToolCalls: nil}, c.streamReadError(ctx, err, apiKey)
		}
	}

	calls := make([]ToolCall, 0, len(aggOrder))
	for _, key := range aggOrder {
		acc := agg[key]
		calls = append(calls, ToolCall{ID: acc.id.String(), Name: acc.name.String(), Arguments: acc.args.String()})
	}
	valid, verr := validateToolCalls(calls, tools)
	if verr != nil {
		return &Response{Text: textBuilder.String(), ToolCalls: nil}, verr
	}
	return &Response{Text: textBuilder.String(), ToolCalls: valid}, nil
}

func (c *Client) streamReadError(ctx context.Context, err error, apiKey string) *Error {
	if errors.Is(err, errTooLarge) {
		return &Error{Kind: ErrTooLarge, Detail: "响应超过大小上限"}
	}
	if ctx != nil && ctx.Err() != nil {
		return mapContextError(ctx, err, apiKey)
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return &Error{Kind: ErrTimeout, Detail: "请求超时"}
	}
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return &Error{Kind: ErrTimeout, Detail: cleanDetail(err.Error(), apiKey)}
	}
	if errors.Is(err, context.Canceled) {
		return &Error{Kind: ErrCancelled, Detail: "请求已取消"}
	}
	return &Error{Kind: ErrIncomplete, Detail: "响应流在完成前中断"}
}
