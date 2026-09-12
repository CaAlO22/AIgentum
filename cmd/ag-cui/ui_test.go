package main

import (
	"os"
	"strings"
	"testing"

	"aigentum/internal/cui"
	"aigentum/internal/protocol"
)

// TestMain 静音提示音：渲染管线测试会触发审批/回合完成事件。
func TestMain(m *testing.M) {
	cui.SoundEnabled = false
	os.Exit(m.Run())
}

// feed 依次向 UI 投递消息。
func feed(u *ui, msgs ...protocol.Message) {
	for _, m := range msgs {
		u.handleMsg(m)
	}
}

func msg(t string) protocol.Message { return protocol.Message{Type: t} }

func content(t, s string) protocol.Message {
	return protocol.Message{Type: t, Content: s}
}

// TestTurnPipeline 端到端验证一轮对话的完整渲染管线：
// 默认打开思考窗口 -> 思考流式滚动 -> 折叠摘要 -> Markdown 正文 ->
// 统计行 -> 会话结束提示符。
func TestTurnPipeline(t *testing.T) {
	var b strings.Builder
	u := newUI(&b, func() int { return 100 }, func() int { return 40 })

	feed(u,
		protocol.Message{Type: protocol.TypeSessionReady, LinkID: "link1234567890", Model: "test-model", Content: "cfg.yaml", ID: "sess-1", ContextLimit: 265000},
		content(protocol.TypeStatus, "thinking"),
		protocol.Message{Type: protocol.TypeUsage, PromptTokens: 41000, ContextLimit: 265000},
		protocol.Message{Type: protocol.TypeThinkingDelta, Content: "let me analyze the problem carefully"},
		protocol.Message{Type: protocol.TypeThinkingDelta, Content: " step by step, considering all edge cases"},
		protocol.Message{Type: protocol.TypeAssistantDelta, Content: "# Result\n\n"},
		protocol.Message{Type: protocol.TypeAssistantDelta, Content: "the **answer** is `42` and here is why:\n\n"},
		protocol.Message{Type: protocol.TypeAssistantDelta, Content: "- reason one\n- reason two\n"},
		protocol.Message{Type: protocol.TypeUsage, IsFinal: true, TotalTokens: 42500, ContextLimit: 265000, Speed: 45.2},
		protocol.Message{Type: protocol.TypeAssistantMsg, Content: "# Result\n\nthe **answer** is `42`...\n"},
		msg(protocol.TypeSessionEnd),
	)
	out := b.String()

	// 思考窗口默认打开（无思考增量前的占位）
	if !strings.Contains(out, "thinking…") {
		t.Errorf("zone should open by default with placeholder, got:\n%q", out)
	}
	// 两行窗口 + 状态（速度/ctx）拼接在第二行行尾
	if !strings.Contains(out, "41k/265k") {
		t.Errorf("zone status should show ctx usage, got:\n%q", out)
	}
	if !strings.Contains(out, "let me analyze") {
		t.Errorf("thinking text should scroll in zone, got:\n%q", out)
	}
	// 折叠摘要
	if !strings.Contains(out, "~ thought") {
		t.Errorf("expected collapse summary, got:\n%q", out)
	}
	// Markdown：标题去标记、粗体、行内代码、列表
	if strings.Contains(out, "# Result") {
		t.Errorf("heading marker should be stripped, got:\n%q", out)
	}
	if !strings.Contains(out, cui.Bold+cui.Cyan+"Result") {
		t.Errorf("expected styled heading, got:\n%q", out)
	}
	if !strings.Contains(out, "\x1b[0;1manswer\x1b[0m") {
		t.Errorf("expected bold inline, got:\n%q", out)
	}
	if !strings.Contains(out, cui.Cyan+"•"+cui.Reset+" reason one") ||
		!strings.Contains(out, cui.Cyan+"•"+cui.Reset+" reason two") {
		t.Errorf("expected bullet list, got:\n%q", out)
	}
	// 最终统计行 + 提示符
	if !strings.Contains(out, "45.2 tok/s") || !strings.Contains(out, "42.5k/265k") {
		t.Errorf("expected final stats line, got:\n%q", out)
	}
	if !strings.Contains(out, "you> ") {
		t.Errorf("expected prompt after session end, got:\n%q", out)
	}
}

// TestZoneCollapseTrivial 无思考内容且耗时极短时，折叠不留摘要，
// 但窗口仍默认打开过（占位可见）。
func TestZoneCollapseTrivial(t *testing.T) {
	var b strings.Builder
	u := newUI(&b, func() int { return 100 }, func() int { return 40 })
	feed(u,
		content(protocol.TypeStatus, "thinking"),
		protocol.Message{Type: protocol.TypeAssistantDelta, Content: "hi\n"},
		msg(protocol.TypeSessionEnd),
	)
	out := b.String()
	if !strings.Contains(out, "thinking…") {
		t.Errorf("zone should have opened by default, got:\n%q", out)
	}
	if strings.Contains(out, "~ thought") {
		t.Errorf("trivial collapse should not leave summary, got:\n%q", out)
	}
}

// TestCancelFlushesMarkdown 取消时（SessionEnd 直达），
// 挂起的 Markdown 行与残余缓冲应被兜底输出，内容不丢失。
func TestCancelFlushesMarkdown(t *testing.T) {
	var b strings.Builder
	u := newUI(&b, func() int { return 100 }, func() int { return 40 })
	feed(u,
		content(protocol.TypeStatus, "thinking"),
		protocol.Message{Type: protocol.TypeAssistantDelta, Content: "partial **unclosed"},
		msg(protocol.TypeSessionEnd),
	)
	out := b.String()
	if !strings.Contains(out, "partial **unclosed") {
		t.Errorf("unclosed inline should flush raw on cancel, got:\n%q", out)
	}
}

// TestNewSessionStatusReprompts /new 的状态行（new session started）
// 之后必须重印提示符，否则界面卡在状态行无法继续输入。
func TestNewSessionStatusReprompts(t *testing.T) {
	var b strings.Builder
	u := newUI(&b, func() int { return 100 }, func() int { return 40 })
	feed(u,
		protocol.Message{Type: protocol.TypeSessionReady, Model: "m", Content: "cfg.yaml", ID: "s1"},
		content(protocol.TypeStatus, "new session started"),
	)
	out := b.String()
	idxStatus := strings.Index(out, "new session started")
	if idxStatus < 0 {
		t.Fatalf("status line missing, got:\n%q", out)
	}
	if idxPrompt := strings.Index(out[idxStatus:], "you> "); idxPrompt < 0 {
		t.Errorf("prompt should be reprinted after status line, got:\n%q", out)
	}
}

// TestModelPrefixOnReply 模型回复的最前面应显示模型名前缀行
// （类似 you> 的位置），与用户提示符对应。
func TestModelPrefixOnReply(t *testing.T) {
	var b strings.Builder
	u := newUI(&b, func() int { return 100 }, func() int { return 40 })
	feed(u,
		protocol.Message{Type: protocol.TypeSessionReady, Model: "test-model", Content: "cfg.yaml", ID: "s1"},
		content(protocol.TypeStatus, "thinking"),
		protocol.Message{Type: protocol.TypeAssistantDelta, Content: "hello world\n"},
		protocol.Message{Type: protocol.TypeAssistantMsg, Content: "hello world\n"},
		msg(protocol.TypeSessionEnd),
	)
	out := b.String()
	idxPrefix := strings.Index(out, "test-model>")
	idxBody := strings.Index(out, "hello world")
	if idxPrefix < 0 {
		t.Errorf("model prefix line missing, got:\n%q", out)
	}
	if idxPrefix > idxBody || idxBody < 0 {
		t.Errorf("model prefix should precede reply body, got:\n%q", out)
	}
	if !strings.Contains(out, cui.Magenta+"test-model>"+cui.Reset) {
		t.Errorf("model prefix should be styled, got:\n%q", out)
	}
}

// TestTodoListInfo /todo 指令的 TypeInfo 响应应原样输出并重印提示符，
// 且就绪横幅中列出 /todo 命令。
func TestTodoListInfo(t *testing.T) {
	var b strings.Builder
	u := newUI(&b, func() int { return 100 }, func() int { return 40 })
	feed(u,
		protocol.Message{Type: protocol.TypeSessionReady, Model: "m", Content: "cfg.yaml", ID: "s1"},
		content(protocol.TypeInfo, "[x] p0-1. shell timeout\n(1/1 completed)"),
	)
	out := b.String()
	if !strings.Contains(out, "/todo") {
		t.Errorf("banner should list /todo command, got:\n%q", out)
	}
	if !strings.Contains(out, "(1/1 completed)") {
		t.Errorf("todo list info should be printed verbatim, got:\n%q", out)
	}
	idxInfo := strings.Index(out, "(1/1 completed)")
	if idxPrompt := strings.Index(out[idxInfo:], "you> "); idxPrompt < 0 {
		t.Errorf("prompt should be reprinted after todo info, got:\n%q", out)
	}
}
