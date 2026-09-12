// Package llm 实现 OpenAI 兼容的 Chat Completions HTTP 客户端，
// 支持流式（SSE）与非流式两种模式，以及 Function Calling。
package llm

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
)

// Role 常量。
const (
	RoleSystem    = "system"
	RoleUser      = "user"
	RoleAssistant = "assistant"
	RoleTool      = "tool"
)

// FunctionCall 描述一次函数调用请求。
type FunctionCall struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

// ToolCall 是 assistant 消息中的工具调用块。
type ToolCall struct {
	ID       string       `json:"id"`
	Type     string       `json:"type"` // 固定 "function"
	Function FunctionCall `json:"function"`
}

// ImagePart 是用户消息携带的一张图像（多模态输入）。
// 序列化为 OpenAI 兼容的 image_url 数据块（data URL 内嵌 base64）。
type ImagePart struct {
	MIME string // 如 "image/png"
	Data []byte // 原始图像字节
}

// Message 是一条对话消息（OpenAI 格式）。
type Message struct {
	Role       string     `json:"role"`
	Content    string     `json:"content,omitempty"`
	ToolCalls  []ToolCall `json:"tool_calls,omitempty"`
	ToolCallID string     `json:"tool_call_id,omitempty"` // role=tool 时必填
	Name       string     `json:"name,omitempty"`         // role=tool 时可选

	// Images 用户消息附加的图像。非空时序列化把 content 展开为
	// [{type:text},{type:image_url,...}] 数组形式（OpenAI 多模态格式）。
	Images []ImagePart `json:"-"`

	// Reasoning 思考（reasoning）内容，仅由流式响应聚合而来，
	// 不参与请求序列化与会话持久化（思考内容按需展示、不回传模型）。
	Reasoning string `json:"-"`
}

// messagePlain 是 Message 的序列化投影（无自定义逻辑，避免递归）。
type messagePlain struct {
	Role       string     `json:"role"`
	Content    string     `json:"content,omitempty"`
	ToolCalls  []ToolCall `json:"tool_calls,omitempty"`
	ToolCallID string     `json:"tool_call_id,omitempty"`
	Name       string     `json:"name,omitempty"`
}

// MarshalJSON：无图像时输出普通字符串 content；带图像时输出
// text + image_url 数据块数组，图像以 data URL 内嵌。
func (m Message) MarshalJSON() ([]byte, error) {
	if len(m.Images) == 0 {
		return json.Marshal(messagePlain{
			Role: m.Role, Content: m.Content, ToolCalls: m.ToolCalls,
			ToolCallID: m.ToolCallID, Name: m.Name,
		})
	}
	var b bytes.Buffer
	b.WriteString(`{"role":`)
	role, err := json.Marshal(m.Role)
	if err != nil {
		return nil, err
	}
	b.Write(role)
	b.WriteString(`,"content":[`)
	first := true
	if m.Content != "" {
		text, _ := json.Marshal(m.Content)
		b.WriteString(`{"type":"text","text":`)
		b.Write(text)
		b.WriteByte('}')
		first = false
	}
	for _, img := range m.Images {
		if !first {
			b.WriteByte(',')
		}
		first = false
		url := "data:" + img.MIME + ";base64," + base64.StdEncoding.EncodeToString(img.Data)
		u, _ := json.Marshal(url)
		b.WriteString(`{"type":"image_url","image_url":{"url":`)
		b.Write(u)
		b.WriteString(`}}`)
	}
	b.WriteByte(']')
	if len(m.ToolCalls) > 0 {
		b.WriteString(`,"tool_calls":`)
		tc, err := json.Marshal(m.ToolCalls)
		if err != nil {
			return nil, err
		}
		b.Write(tc)
	}
	if m.ToolCallID != "" {
		b.WriteString(`,"tool_call_id":`)
		id, _ := json.Marshal(m.ToolCallID)
		b.Write(id)
	}
	if m.Name != "" {
		b.WriteString(`,"name":`)
		n, _ := json.Marshal(m.Name)
		b.Write(n)
	}
	b.WriteByte('}')
	return b.Bytes(), nil
}

// UnmarshalJSON：content 兼容字符串与多模态数组两种形式。
// 数组形式提取 text 块拼回 Content，image_url 的 data URL 还原为 Images，
// 保证带图像的历史经会话持久化/恢复后仍能原样回传模型。
func (m *Message) UnmarshalJSON(data []byte) error {
	var raw struct {
		Role       string          `json:"role"`
		Content    json.RawMessage `json:"content"`
		ToolCalls  []ToolCall      `json:"tool_calls"`
		ToolCallID string          `json:"tool_call_id"`
		Name       string          `json:"name"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	m.Role, m.ToolCalls, m.ToolCallID, m.Name = raw.Role, raw.ToolCalls, raw.ToolCallID, raw.Name
	if len(raw.Content) == 0 || string(raw.Content) == "null" {
		return nil
	}
	var s string
	if err := json.Unmarshal(raw.Content, &s); err == nil {
		m.Content = s
		return nil
	}
	var parts []struct {
		Type     string `json:"type"`
		Text     string `json:"text"`
		ImageURL *struct {
			URL string `json:"url"`
		} `json:"image_url"`
	}
	if err := json.Unmarshal(raw.Content, &parts); err != nil {
		return err
	}
	for _, p := range parts {
		switch p.Type {
		case "text":
			m.Content += p.Text
		case "image_url":
			if p.ImageURL != nil {
				if mime, b, ok := decodeDataURL(p.ImageURL.URL); ok {
					m.Images = append(m.Images, ImagePart{MIME: mime, Data: b})
				}
			}
		}
	}
	return nil
}

// decodeDataURL 解析 "data:<mime>;base64,<payload>"。
func decodeDataURL(u string) (string, []byte, bool) {
	const prefix = "data:"
	if !strings.HasPrefix(u, prefix) {
		return "", nil, false
	}
	rest := u[len(prefix):]
	semi := strings.IndexByte(rest, ';')
	comma := strings.IndexByte(rest, ',')
	if semi <= 0 || comma <= semi+1 {
		return "", nil, false
	}
	mime := rest[:semi]
	if mime == "" || rest[semi+1:comma] != "base64" {
		return "", nil, false
	}
	b, err := base64.StdEncoding.DecodeString(rest[comma+1:])
	if err != nil {
		return "", nil, false
	}
	return mime, b, true
}

// ToolFunction 函数定义的 JSON Schema。
type ToolFunction struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	Parameters  map[string]any `json:"parameters"`
}

// Tool 是传给端点的工具定义（OpenAI Function Calling 规范）。
type Tool struct {
	Type     string       `json:"type"` // "function"
	Function ToolFunction `json:"function"`
}

// NewTool 构造 function 类型工具。
func NewTool(name, description string, params map[string]any) Tool {
	return Tool{Type: "function", Function: ToolFunction{Name: name, Description: description, Parameters: params}}
}

// ChatRequest 请求体。
type ChatRequest struct {
	Model         string         `json:"model"`
	Messages      []Message      `json:"messages"`
	Tools         []Tool         `json:"tools,omitempty"`
	Stream        bool           `json:"stream,omitempty"`
	MaxTokens     int            `json:"max_tokens,omitempty"`
	StreamOptions *StreamOptions `json:"stream_options,omitempty"`
}

// StreamOptions OpenAI 兼容的流式选项。
type StreamOptions struct {
	IncludeUsage bool `json:"include_usage"` // 让流式最后一帧携带 usage（token 用量）
}

// Usage token 用量。
type Usage struct {
	PromptTokens     int `json:"prompt_tokens"`
	CompletionTokens int `json:"completion_tokens"`
	TotalTokens      int `json:"total_tokens"`
}

// Choice 单个候选。
type Choice struct {
	Index        int     `json:"index"`
	Message      Message `json:"message"`
	FinishReason string  `json:"finish_reason"`
}

// ChatResponse 响应体。
type ChatResponse struct {
	ID      string   `json:"id"`
	Choices []Choice `json:"choices"`
	Usage   Usage    `json:"usage"`
}

// APIError 兼容主流 OpenAI 风格错误体。
type APIError struct {
	StatusCode int
	Type       string `json:"type"`
	Message    string `json:"message"`
	Code       any    `json:"code"`
}

func (e *APIError) Error() string {
	return fmt.Sprintf("llm: api error %d [%s]: %s", e.StatusCode, e.Type, e.Message)
}

// Client 是指向某个模型的客户端。
type Client struct {
	endpoint   string
	apiKey     string
	model      string
	httpClient *http.Client
}

// NewClient 创建客户端。endpoint 为完整的 chat/completions URL。
func NewClient(endpoint, apiKey, model string) *Client {
	return &Client{
		endpoint:   endpoint,
		apiKey:     apiKey,
		model:      model,
		httpClient: &http.Client{Timeout: 15 * time.Minute},
	}
}

// Model 返回绑定的模型名。
func (c *Client) Model() string { return c.model }

func (c *Client) newRequest(ctx context.Context, req *ChatRequest) (*http.Request, error) {
	req.Model = c.model
	body, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	if c.apiKey != "" {
		httpReq.Header.Set("Authorization", "Bearer "+c.apiKey)
	}
	return httpReq, nil
}

func (c *Client) do(req *http.Request) (*http.Response, error) {
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("llm: request failed: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		defer resp.Body.Close()
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		var apiErr APIError
		apiErr.StatusCode = resp.StatusCode
		// 主流格式：{"error": {"type": ..., "message": ...}}
		var wrapped struct {
			Error APIError `json:"error"`
		}
		if json.Unmarshal(raw, &wrapped) == nil && wrapped.Error.Message != "" {
			apiErr.Type = wrapped.Error.Type
			apiErr.Message = wrapped.Error.Message
			apiErr.Code = wrapped.Error.Code
		} else {
			_ = json.Unmarshal(raw, &apiErr) // 兜底：顶层平铺
		}
		if apiErr.Message == "" {
			apiErr.Message = string(raw)
		}
		return nil, &apiErr
	}
	return resp, nil
}

// Chat 非流式调用。
func (c *Client) Chat(ctx context.Context, req *ChatRequest) (*ChatResponse, error) {
	req.Stream = false
	httpReq, err := c.newRequest(ctx, req)
	if err != nil {
		return nil, err
	}
	resp, err := c.do(httpReq)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	var out ChatResponse
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, fmt.Errorf("llm: decode response: %w", err)
	}
	return &out, nil
}

// DeltaHandler 流式增量回调：content 为文本增量（正文或思考内容）。
type DeltaHandler func(content string)

// ---- SSE 流调试日志（定位"思考增量为何攒批到达"类问题）----

var (
	debugMu  sync.Mutex
	debugOut io.Writer
)

// SetDebugLogger 启用流式调试日志（传入 nil 禁用）。
func SetDebugLogger(w io.Writer) {
	debugMu.Lock()
	defer debugMu.Unlock()
	debugOut = w
}

// debugf 输出一条带毫秒时间戳的调试日志（未启用时为空操作）。
func debugf(format string, args ...any) {
	debugMu.Lock()
	defer debugMu.Unlock()
	if debugOut == nil {
		return
	}
	fmt.Fprintf(debugOut, "%s [llm] %s\n", time.Now().Format("15:04:05.000"), fmt.Sprintf(format, args...))
}

// toolCallAccumulator 聚合流式返回中分散的 tool_call 片段（按 index 对齐）。
type toolCallAccumulator struct {
	items map[int]*ToolCall
	order []int
}

func (a *toolCallAccumulator) feed(index int, id, name, args string) {
	if a.items == nil {
		a.items = make(map[int]*ToolCall)
	}
	tc, ok := a.items[index]
	if !ok {
		tc = &ToolCall{Type: "function"}
		a.items[index] = tc
		a.order = append(a.order, index)
	}
	if id != "" {
		tc.ID = id
	}
	if name != "" {
		tc.Function.Name += name
	}
	if args != "" {
		tc.Function.Arguments += args
	}
}

func (a *toolCallAccumulator) result() []ToolCall {
	if len(a.order) == 0 {
		return nil
	}
	calls := make([]ToolCall, 0, len(a.order))
	for _, idx := range a.order {
		calls = append(calls, *a.items[idx])
	}
	return calls
}

// ChatStream 流式调用。onDelta 接收正文增量，onReasoning 接收思考（reasoning）增量；
// 返回聚合后的完整响应。若上下文被取消，立即返回 ctx.Err()（用于 Ctrl+C 打断）。
func (c *Client) ChatStream(ctx context.Context, req *ChatRequest, onDelta, onReasoning DeltaHandler) (*ChatResponse, error) {
	req.Stream = true
	// 请求服务端在流式最后一帧附带 usage（OpenAI 兼容端点普遍支持）。
	req.StreamOptions = &StreamOptions{IncludeUsage: true}
	httpReq, err := c.newRequest(ctx, req)
	if err != nil {
		return nil, err
	}
	sendAt := time.Now()
	debugf("stream: request sent model=%s msgs=%d tools=%d", c.model, len(req.Messages), len(req.Tools))
	resp, err := c.do(httpReq)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	debugf("stream: headers status=%d encoding=%q (+%.0fms)",
		resp.StatusCode, resp.Header.Get("Content-Encoding"), time.Since(sendAt).Seconds()*1000)

	var (
		content   strings.Builder
		reasoning strings.Builder
		acc       toolCallAccumulator
		out       ChatResponse
	)

	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 0, 64*1024), 8*1024*1024)
	var (
		chunkCount int
		firstChunk bool
	)
	for scanner.Scan() {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		default:
		}
		line := strings.TrimSpace(scanner.Text())
		if line == "" || !strings.HasPrefix(line, "data:") {
			continue
		}
		if !firstChunk {
			firstChunk = true
			debugf("stream: FIRST data chunk (+%.0fms)", time.Since(sendAt).Seconds()*1000)
		}
		data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if data == "[DONE]" {
			break
		}
		chunkCount++
		var chunk struct {
			ID      string `json:"id"`
			Choices []struct {
				Index int `json:"index"`
				Delta struct {
					Role             string `json:"role"`
					Content          string `json:"content"`
					Reasoning        string `json:"reasoning"`         // OpenRouter / Anthropic 风格
					ReasoningContent string `json:"reasoning_content"` // DeepSeek 风格
					Thinking         string `json:"thinking"`          // 部分代理网关风格
					ToolCalls        []struct {
						Index    int    `json:"index"`
						ID       string `json:"id"`
						Type     string `json:"type"`
						Function struct {
							Name      string `json:"name"`
							Arguments string `json:"arguments"`
						} `json:"function"`
					} `json:"tool_calls"`
				} `json:"delta"`
				FinishReason string `json:"finish_reason"`
			} `json:"choices"`
			Usage *Usage `json:"usage"`
		}
		if err := json.Unmarshal([]byte(data), &chunk); err != nil {
			continue // 忽略无法解析的块
		}
		out.ID = chunk.ID
		if chunk.Usage != nil {
			out.Usage = *chunk.Usage
		}
		for _, ch := range chunk.Choices {
			if ch.Delta.Content != "" {
				content.WriteString(ch.Delta.Content)
				if onDelta != nil {
					onDelta(ch.Delta.Content)
				}
			}
			if r := reasoningDeltaOf(ch.Delta); r != "" {
				reasoning.WriteString(r)
				if onReasoning != nil {
					onReasoning(r)
				}
			}
			for _, tc := range ch.Delta.ToolCalls {
				acc.feed(tc.Index, tc.ID, tc.Function.Name, tc.Function.Arguments)
			}
			if ch.Delta.Content != "" || ch.Delta.Reasoning != "" || ch.Delta.ReasoningContent != "" || ch.Delta.Thinking != "" || len(ch.Delta.ToolCalls) > 0 {
				debugf("stream: chunk #%d (+%.0fms) content=%dB reasoning=%dB tool=%d finish=%q",
					chunkCount, time.Since(sendAt).Seconds()*1000,
					len(ch.Delta.Content), len(reasoningDeltaOf(ch.Delta)), len(ch.Delta.ToolCalls), ch.FinishReason)
			}
		}
	}
	if err := scanner.Err(); err != nil && ctx.Err() == nil {
		return nil, fmt.Errorf("llm: read stream: %w", err)
	}
	debugf("stream: DONE chunks=%d reasoning=%dB content=%dB tool=%d (%.0fms total)",
		chunkCount, reasoning.Len(), content.Len(), len(acc.order), time.Since(sendAt).Seconds()*1000)
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}

	msg := Message{Role: RoleAssistant, Content: content.String(), Reasoning: reasoning.String()}
	msg.ToolCalls = acc.result()
	out.Choices = []Choice{{Index: 0, Message: msg}}
	return &out, nil
}

// reasoningDeltaOf 归一化取出思考增量：reasoning > reasoning_content > thinking。
func reasoningDeltaOf(d struct {
	Role             string `json:"role"`
	Content          string `json:"content"`
	Reasoning        string `json:"reasoning"`
	ReasoningContent string `json:"reasoning_content"`
	Thinking         string `json:"thinking"`
	ToolCalls        []struct {
		Index    int    `json:"index"`
		ID       string `json:"id"`
		Type     string `json:"type"`
		Function struct {
			Name      string `json:"name"`
			Arguments string `json:"arguments"`
		} `json:"function"`
	} `json:"tool_calls"`
}) string {
	if d.Reasoning != "" {
		return d.Reasoning
	}
	if d.ReasoningContent != "" {
		return d.ReasoningContent
	}
	return d.Thinking
}
