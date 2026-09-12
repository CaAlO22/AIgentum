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
func feed(u *remoteUI, msgs ...protocol.Message) {
	for _, m := range msgs {
		u.handleMsg(m)
	}
}

func msg(t string) protocol.Message { return protocol.Message{Type: t} }

func content(t, s string) protocol.Message {
	return protocol.Message{Type: t, Content: s}
}

// TestRemoteTurnPipeline 端到端验证一轮对话的远端渲染管线
// （对齐 ag-cui 的 TestTurnPipeline）：就绪横幅 -> 思考窗口 ->
// 折叠摘要 -> Markdown 正文 -> 统计行 -> 会话结束提示符。
func TestRemoteTurnPipeline(t *testing.T) {
	var b strings.Builder
	u := newRemoteUI(&b, func() int { return 100 }, func() int { return 40 })

	feed(u,
		protocol.Message{Type: protocol.TypeSessionReady, LinkID: "link1234567890", Model: "test-model", Content: "cfg.yaml", ID: "sess-1", ContextLimit: 265000},
		content(protocol.TypeStatus, "thinking"),
		protocol.Message{Type: protocol.TypeUsage, PromptTokens: 41000, ContextLimit: 265000},
		protocol.Message{Type: protocol.TypeThinkingDelta, Content: "let me analyze the problem carefully"},
		protocol.Message{Type: protocol.TypeAssistantDelta, Content: "# Result\n\n"},
		protocol.Message{Type: protocol.TypeAssistantDelta, Content: "the **answer** is `42`:\n\n"},
		protocol.Message{Type: protocol.TypeUsage, IsFinal: true, TotalTokens: 42500, ContextLimit: 265000, Speed: 45.2},
		protocol.Message{Type: protocol.TypeAssistantMsg, Content: "# Result\n\nthe **answer** is `42`...\n"},
		msg(protocol.TypeSessionEnd),
	)
	out := b.String()

	if !strings.Contains(out, "AIgentum") || !strings.Contains(out, "test-model") {
		t.Errorf("expected ready banner, got:\n%q", out)
	}
	if !strings.Contains(out, "commands: /new /img <path>") {
		t.Errorf("expected remote command hint, got:\n%q", out)
	}
	if !strings.Contains(out, "thinking…") {
		t.Errorf("zone should open with placeholder, got:\n%q", out)
	}
	if !strings.Contains(out, "41k/265k") {
		t.Errorf("zone status should show ctx usage, got:\n%q", out)
	}
	if !strings.Contains(out, "let me analyze") {
		t.Errorf("thinking text should scroll in zone, got:\n%q", out)
	}
	if !strings.Contains(out, "~ thought") {
		t.Errorf("expected collapse summary, got:\n%q", out)
	}
	if strings.Contains(out, "# Result") {
		t.Errorf("heading marker should be stripped, got:\n%q", out)
	}
	if !strings.Contains(out, cui.Bold+cui.Cyan+"Result") {
		t.Errorf("expected styled heading, got:\n%q", out)
	}
	if !strings.Contains(out, "\x1b[0;1manswer\x1b[0m") {
		t.Errorf("expected bold inline, got:\n%q", out)
	}
	if !strings.Contains(out, "45.2 tok/s") || !strings.Contains(out, "42.5k/265k") {
		t.Errorf("expected final stats line, got:\n%q", out)
	}
	if !strings.Contains(out, "you> ") {
		t.Errorf("expected prompt after session end, got:\n%q", out)
	}
}

// TestRemoteApprovalPrompt 审批请求渲染审批提示符，响应后清除。
func TestRemoteApprovalPrompt(t *testing.T) {
	var b strings.Builder
	u := newRemoteUI(&b, func() int { return 100 }, func() int { return 40 })

	feed(u, protocol.Message{Type: protocol.TypeApprovalRequest, ID: "ap-1", Name: "bash", Arguments: `{"cmd":"rm -rf x"}`})
	out := b.String()
	if !strings.Contains(out, "?? approve bash") {
		t.Errorf("expected approval request line, got:\n%q", out)
	}
	if u.pendingApproval() != "ap-1" {
		t.Fatalf("pendingApproval = %q, want ap-1", u.pendingApproval())
	}
	if !strings.Contains(u.currentPromptLocked(), "allow?") {
		t.Errorf("prompt should switch to approval mode")
	}

	u.clearApproval()
	if u.pendingApproval() != "" {
		t.Errorf("approval should be cleared")
	}
}

// closedMsgCh 返回一个已关闭的消息通道（renderLoop 立即退出）。
func closedMsgCh() <-chan protocol.Message {
	ch := make(chan protocol.Message)
	close(ch)
	return ch
}

// TestRemoteCoreExitBye 用户主动退出（/bye）时 core 退出不打错误横幅，
// 非主动退出时输出诊断。
func TestRemoteCoreExitBye(t *testing.T) {
	// 场景一：bye -> 静默
	var b strings.Builder
	u := newRemoteUI(&b, func() int { return 100 }, func() int { return 40 })
	u.bye = true
	u.renderLoop(closedMsgCh(), "")
	if b.String() != "" {
		t.Errorf("bye exit should be silent, got:\n%q", b.String())
	}
	if !u.dead() {
		t.Errorf("dead flag should be set after renderLoop exit")
	}

	// 场景二：意外退出 -> 诊断信息
	b.Reset()
	u2 := newRemoteUI(&b, func() int { return 100 }, func() int { return 40 })
	u2.renderLoop(closedMsgCh(), "C:/tmp/core.log")
	out := b.String()
	if !strings.Contains(out, "exited before becoming ready") {
		t.Errorf("expected crash banner, got:\n%q", out)
	}
	if !strings.Contains(out, "core.log") {
		t.Errorf("expected core log path, got:\n%q", out)
	}
}
