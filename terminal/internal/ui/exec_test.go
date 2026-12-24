package ui

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"aigentum/terminal/internal/agent"
	"aigentum/terminal/internal/bridge"
	"aigentum/terminal/internal/redact"
	"aigentum/terminal/internal/testfake"
)

type lockedBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuf) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuf) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

func writeAnswerSSE(w http.ResponseWriter, text string) {
	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	q, _ := json.Marshal(text)
	fmt.Fprintf(w, "data: {\"id\":\"c1\",\"object\":\"chat.completion.chunk\",\"created\":1,\"model\":\"m\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":%s},\"finish_reason\":null}]}\n\n", q)
	fmt.Fprint(w, "data: {\"id\":\"c1\",\"object\":\"chat.completion.chunk\",\"created\":1,\"model\":\"m\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n")
	fmt.Fprint(w, "data: [DONE]\n\n")
}

func writeExecFixture(t *testing.T, bodyLine string, cfgExtra map[string]any) (string, string, string) {
	t.Helper()
	dir := t.TempDir()
	bridgeDir := filepath.Join(dir, "bridge")
	if err := os.MkdirAll(bridgeDir, 0o700); err != nil {
		t.Fatal(err)
	}
	draftPath := filepath.Join(dir, "draft.txt")
	if err := os.WriteFile(draftPath, []byte(bodyLine), 0o600); err != nil {
		t.Fatal(err)
	}
	cfgPath := filepath.Join(dir, "config.json")
	cfg := map[string]any{
		"version": 1,
		"skills":  map[string]any{"roots": []string{}, "auto": false},
	}
	for k, v := range cfgExtra {
		cfg[k] = v
	}
	cj, _ := json.Marshal(cfg)
	if err := os.WriteFile(cfgPath, cj, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AIGENTUM_SESSION", "testexecsession01")
	t.Setenv("AIGENTUM_PANE_ID", "7")
	t.Setenv("AIGENTUM_BRIDGE_DIR", bridgeDir)
	return draftPath, cfgPath, bridgeDir
}

func TestRunExecRejectsMultilineWithoutHTTP(t *testing.T) {
	srv := testfake.NewRaw(func(w http.ResponseWriter, _ *http.Request) { writeAnswerSSE(w, "should not happen") })
	defer srv.Close()
	cfgExtra := map[string]any{"provider": map[string]any{"url": srv.URLValue(), "model": "m", "api_key_env": ""}}
	draft, cfgPath, bridgeDir := writeExecFixture(t, "：第一行\n第二行", cfgExtra)
	actPath := filepath.Join(bridgeDir, "act.kv")

	sb := &lockedBuf{}
	code := RunExec(ExecOptions{
		In: nil, Out: sb, Nonce: "execnonce01", DraftFile: draft, ActionFile: actPath, ConfigPath: cfgPath,
	})
	if code != 0 {
		t.Fatalf("RunExec exit code = %d, want 0", code)
	}
	if srv.Count() != 0 {
		t.Fatalf("multiline must not hit model HTTP, got %d", srv.Count())
	}
	if !strings.Contains(sb.String(), "包含换行") {
		t.Fatalf("expected multiline notice, got %q", sb.String())
	}
	a, err := bridge.ReadAction(actPath, "7", "testexecsession01", "execnonce01")
	if err != nil || a.Kind == "fill" {
		t.Fatalf("unexpected action: %+v err=%v", a, err)
	}
}

func TestRunExecPaneContextContinuityAndClear(t *testing.T) {
	answers := []string{"第一次回答AAA", "第二次回答BBB", "第三次回答CCC"}
	idx := 0
	srv2 := testfake.NewRaw(func(w http.ResponseWriter, _ *http.Request) {
		ans := answers[idx%len(answers)]
		idx++
		writeAnswerSSE(w, ans)
	})
	defer srv2.Close()

	sharedBridge := t.TempDir()
	t.Setenv("AIGENTUM_BRIDGE_DIR", sharedBridge)

	runLine := func(line, nonce string) bridge.Action {
		draft, cfgPath, _ := writeExecFixture(t, line, map[string]any{
			"provider": map[string]any{"url": srv2.URLValue(), "model": "m", "api_key_env": ""},
		})
		t.Setenv("AIGENTUM_BRIDGE_DIR", sharedBridge)
		actPath := filepath.Join(sharedBridge, "act.kv")
		sb := &lockedBuf{}
		idleReader := &Reader{events: make(chan Event, 1), done: make(chan struct{})}
		code := RunExec(ExecOptions{
			Out: sb, Nonce: nonce, DraftFile: draft, ActionFile: actPath, ConfigPath: cfgPath, Reader: idleReader,
		})
		if code != 0 {
			t.Fatalf("RunExec(%q) code=%d out=%s", line, code, sb.String())
		}
		a, err := bridge.ReadAction(actPath, "7", "testexecsession01", nonce)
		if err != nil {
			t.Fatalf("ReadAction: %v", err)
		}
		if strings.Contains(sb.String(), "[未完成]") {
			t.Fatalf("RunExec(%q) reported unfinished: %s", line, redact.StripANSI(sb.String()))
		}
		return a
	}

	runLine("：第一轮问题", "execnonce10")
	runLine("：第二轮追问", "execnonce11")
	reqs := srv2.Requests()
	if len(reqs) != 2 {
		t.Fatalf("expected 2 model requests, got %d", len(reqs))
	}
	secondBody := string(reqs[1])
	if !strings.Contains(secondBody, "第一轮问题") || !strings.Contains(secondBody, "第一次回答AAA") {
		t.Fatalf("second request should carry pane history, got: %s", secondBody)
	}
	qPos := strings.LastIndex(secondBody, "第二轮追问")
	hPos := strings.Index(secondBody, "第一轮问题")
	if qPos < hPos {
		t.Fatalf("current question should follow history in messages: %s", secondBody)
	}

	runLine("：/clear", "execnonce12")
	if srv2.Count() != 2 {
		t.Fatalf("/clear must not call model, count=%d", srv2.Count())
	}
	runLine("：第三轮问题", "execnonce13")
	reqs = srv2.Requests()
	if strings.Contains(string(reqs[2]), "第一轮问题") || strings.Contains(string(reqs[2]), "第二次回答BBB") {
		t.Fatalf("after /clear context must be empty, got: %s", string(reqs[2]))
	}
}

func TestRunExecPaneContextKeepsSuggestTurn(t *testing.T) {
	srv := testfake.NewStatic([]testfake.Event{
		{
			Tool: "suggest",
			Args: map[string]any{
				"command":     "arkcli models search --limit 10",
				"explanation": "列出可用模型",
			},
		},
		{Answer: "已在原命令后加 --json。"},
	})
	defer srv.Close()

	sharedBridge := t.TempDir()
	runLine := func(line, nonce string) bridge.Action {
		draft, cfgPath, _ := writeExecFixture(t, line, map[string]any{
			"provider": map[string]any{"url": srv.URLValue(), "model": "m", "api_key_env": ""},
		})
		t.Setenv("AIGENTUM_BRIDGE_DIR", sharedBridge)
		actPath := filepath.Join(sharedBridge, "act.kv")
		sb := &lockedBuf{}
		idleReader := &Reader{events: make(chan Event, 1), done: make(chan struct{})}
		code := RunExec(ExecOptions{
			Out: sb, Nonce: nonce, DraftFile: draft, ActionFile: actPath, ConfigPath: cfgPath, Reader: idleReader,
		})
		if code != 0 {
			t.Fatalf("RunExec(%q) code=%d out=%s", line, code, redact.StripANSI(sb.String()))
		}
		a, err := bridge.ReadAction(actPath, "7", "testexecsession01", nonce)
		if err != nil {
			t.Fatalf("ReadAction(%q): %v", line, err)
		}
		return a
	}

	// 第一轮以 suggest 工具结束：命令自动回填，也属于完整的一问一答。
	a := runLine("：给我一条列出模型的命令", "execnonce30")
	if a.Kind != "fill" || a.Text != "arkcli models search --limit 10" {
		t.Fatalf("suggest turn should fill command: %+v", a)
	}
	// 第二轮追问必须能看到第一轮的问题与建议命令。
	a = runLine("：把上面那条命令改成 json 输出", "execnonce31")
	if srv.Count() != 2 {
		t.Fatalf("expected 2 requests, got %d", srv.Count())
	}
	second := string(srv.Requests()[1])
	for _, want := range []string{"给我一条列出模型的命令", "arkcli models search --limit 10", "列出可用模型"} {
		if !strings.Contains(second, want) {
			t.Fatalf("second request missing suggest history %q: %s", want, second)
		}
	}
	if a.Kind != "done" {
		t.Fatalf("second turn action=%+v", a)
	}
}

func TestContextAnswerTextKeepsDismissedSuggestion(t *testing.T) {
	got := contextAnswerText(agent.Result{
		Kind:               "done",
		Answer:             "可以这样查",
		SuggestCommand:     "ls -la",
		SuggestExplanation: "列目录",
	})
	for _, want := range []string{"可以这样查", "ls -la", "列目录"} {
		if !strings.Contains(got, want) {
			t.Fatalf("dismissed suggestion should remain in context (%q missing): %q", want, got)
		}
	}
	if contextAnswerText(agent.Result{Kind: "done"}) != "" {
		t.Fatal("plain done without suggestion must not be stored")
	}
	if contextAnswerText(agent.Result{Kind: "cancel", Answer: "half"}) != "" {
		t.Fatal("cancelled turn must not be stored")
	}
}

func TestRunExecContextStoreIsolationAndTrim(t *testing.T) {
	dir := t.TempDir()
	s1 := newPaneContextStore(dir, "sessionA123", "1")
	s2 := newPaneContextStore(dir, "sessionA123", "2")
	for i := 0; i < 7; i++ {
		s1.append(fmt.Sprintf("问题%d", i), strings.Repeat("答", 5000))
	}
	h := s1.loadHistory()
	if len(h) > contextMaxTurns || len(h) == 0 {
		t.Fatalf("expected <= %d turns, got %d", contextMaxTurns, len(h))
	}
	if len(s2.loadHistory()) != 0 {
		t.Fatal("different pane must not share context")
	}
	s1.clear()
	if len(s1.loadHistory()) != 0 {
		t.Fatal("clear failed")
	}
}

func TestRunExecSkillExactAndOneShotPicker(t *testing.T) {
	skillRoot := filepath.Join(t.TempDir(), "skills")
	mkSkill := func(dir, name, marker string) {
		full := filepath.Join(skillRoot, dir)
		if err := os.MkdirAll(full, 0o700); err != nil {
			t.Fatal(err)
		}
		content := "---\nname: " + name + "\ndescription: " + marker + "技能\n---\nBODY_MARKER_" + marker + "\n"
		if err := os.WriteFile(filepath.Join(full, "SKILL.md"), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	mkSkill("s1", "brief-output", "ALPHA")
	mkSkill("s2", "brief-two", "BETA")

	srv := testfake.NewRaw(func(w http.ResponseWriter, _ *http.Request) { writeAnswerSSE(w, "skill_done") })
	defer srv.Close()

	runWithKeys := func(line, nonce string, triggerText string, evs ...Event) (bridge.Action, string) {
		draft, cfgPath, bridgeDir := writeExecFixture(t, line, map[string]any{
			"provider": map[string]any{"url": srv.URLValue(), "model": "m", "api_key_env": ""},
			"skills":   map[string]any{"roots": []string{skillRoot}, "auto": false},
		})
		actPath := filepath.Join(bridgeDir, "act.kv")
		sb := &lockedBuf{}
		ch := make(chan Event, 32)
		rd := &Reader{events: ch, done: make(chan struct{})}
		doneSend := make(chan struct{})
		go func() {
			defer close(doneSend)
			if triggerText == "" {
				return
			}
			deadline := time.Now().Add(4 * time.Second)
			for !strings.Contains(redact.StripANSI(sb.String()), triggerText) && time.Now().Before(deadline) {
				time.Sleep(5 * time.Millisecond)
			}
			for _, ev := range evs {
				ch <- ev
			}
		}()
		code := RunExec(ExecOptions{
			Out: sb, Nonce: nonce, DraftFile: draft, ActionFile: actPath, ConfigPath: cfgPath, Reader: rd,
		})
		<-doneSend
		if code != 0 {
			t.Fatalf("RunExec(%q) code=%d out=%s", line, code, redact.StripANSI(sb.String()))
		}
		a, err := bridge.ReadAction(actPath, "7", "testexecsession01", nonce)
		if err != nil {
			t.Fatalf("ReadAction(%q): %v", line, err)
		}
		return a, redact.StripANSI(sb.String())
	}

	// 1. Exact skill + inline args runs directly with no picker.
	before := srv.Count()
	a, out := runWithKeys("：/skill-brief-output 总结今天", "execnonce20", "", nil...)
	if a.Kind != "done" || srv.Count() != before+1 {
		t.Fatalf("exact skill should run once and finish: action=%+v count=%d->%d", a, before, srv.Count())
	}
	lastReq := string(srv.Requests()[srv.Count()-1])
	if !strings.Contains(lastReq, "BODY_MARKER_ALPHA") || !strings.Contains(lastReq, "总结今天") {
		t.Fatalf("skill body or args missing in request: %s", lastReq)
	}
	_ = out

	// 2. Unbound keyword picker + existing args: select 2nd candidate and run with args immediately.
	before = srv.Count()
	a, _ = runWithKeys("：/skill-brief 指定参数XYZ", "execnonce21", "一次性选择",
		Event{Kind: EvDown}, Event{Kind: EvEnter})
	if a.Kind != "done" || srv.Count() != before+1 {
		t.Fatalf("picker with inline args should execute directly: %+v count=%d->%d", a, before, srv.Count())
	}
	lastReq = string(srv.Requests()[srv.Count()-1])
	if !strings.Contains(lastReq, "BODY_MARKER_BETA") || !strings.Contains(lastReq, "指定参数XYZ") {
		t.Fatalf("selected second skill body or args missing: %s", lastReq)
	}

	// 3. Picker without args fills ：/skill-<name> back into next shell line (no model HTTP).
	before = srv.Count()
	a, _ = runWithKeys("：/skill-brief", "execnonce22", "一次性选择", Event{Kind: EvEnter})
	if srv.Count() != before {
		t.Fatalf("picker without args should not call model, count=%d->%d", before, srv.Count())
	}
	if a.Kind != "fill" || a.Text != "：/skill-brief-output " {
		t.Fatalf("expected fill prefix for next line, got %+v", a)
	}

	// 4. Unknown extension never calls model.
	before = srv.Count()
	a, out = runWithKeys("：/unknown-xyz", "execnonce23", "", nil...)
	if srv.Count() != before || !strings.Contains(out, "未知扩展") {
		t.Fatalf("unknown extension should not call model: count=%d out=%s", srv.Count(), out)
	}
}
