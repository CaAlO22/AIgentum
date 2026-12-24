package agent_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode"

	"aigentum/terminal/internal/agent"
	"aigentum/terminal/internal/bridge"
	"aigentum/terminal/internal/config"
	"aigentum/terminal/internal/provider"
	"aigentum/terminal/internal/skills"
	"aigentum/terminal/internal/testfake"
)

const (
	casesPath        = "../../../docs/terminal/examples/cases.json"
	exampleSkillsDir = "../../../docs/terminal/examples/skills"
)

type captureFixture struct {
	ID       string   `json:"id"`
	Zone     string   `json:"zone"`
	Lines    []string `json:"lines"`
	Expected string   `json:"expected"`
	ExitCode int      `json:"exit_code"`
}

type casesFixture struct {
	Captures []captureFixture `json:"captures"`
	Turns    []testfake.Turn  `json:"turns"`
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestCasesJSONTurnsEndToEnd(t *testing.T) {
	data, err := os.ReadFile(casesPath)
	if err != nil {
		t.Fatalf("read cases.json: %v", err)
	}
	var fixture casesFixture
	if err := json.Unmarshal(data, &fixture); err != nil {
		t.Fatalf("parse cases.json: %v", err)
	}
	if len(fixture.Turns) != 7 {
		t.Fatalf("expected 7 example turns, got %d", len(fixture.Turns))
	}

	captures := make(map[string]captureFixture, len(fixture.Captures))
	for _, c := range fixture.Captures {
		captures[c.ID] = c
	}

	skillsRoot := copyExampleSkills(t, t.TempDir())
	ix := skills.NewIndex([]string{skillsRoot})
	if got, issues := ix.Refresh(); len(got) != 2 || len(issues) != 0 {
		t.Fatalf("refresh example skills: got=%d issues=%+v", len(got), issues)
	}

	srv := testfake.NewTurns(fixture.Turns)
	defer srv.Close()

	bash := locateBash(t)
	workDir := t.TempDir()
	cfg := baseTestConfig(srv.URL, []string{skillsRoot})
	// 无 api_key_env 时不应发送任何 Authorization 头。
	cfg.Provider.APIKeyEnv = ""

	totalWantRequests := 0
	for _, turn := range fixture.Turns {
		turn := turn
		totalWantRequests += len(turn.Events)
		t.Run(turn.ID, func(t *testing.T) {
			beforeCount := srv.Count()
			var req agent.Request
			req.Mode = "ask"
			if strings.HasPrefix(turn.Input, "？") {
				req.Mode = "diagnose"
			}
			req.Body = stripFirstPrefixRune(turn.Input)
			req.Shell = bash
			req.ShellKind = "bash"
			req.CWD = workDir
			req.PaneID = "pane-1"
			req.SessionID = "session-1"

			if turn.CaptureID != "" {
				cf, ok := captures[turn.CaptureID]
				if !ok {
					t.Fatalf("unknown capture_id %q", turn.CaptureID)
				}
				exitCode := cf.ExitCode
				command := "ls ./missing"
				if turn.CaptureID == "single" {
					command = "cat ./missing"
				} else if turn.CaptureID == "empty" {
					command = "true"
				}
				rec := &bridge.Record{
					V:         1,
					SessionID: "session-1",
					PaneID:    "pane-1",
					Seq:       7,
					Shell:     "bash",
					CWD:       "/work/demo",
					Command:   command,
					ExitCode:  &exitCode,
					Output:    strings.Join(cf.Lines, "\n"),
					Capture:   bridge.CaptureComplete,
				}
				// 其它窗格和下一提示符的内容绝不放进 Record.Output。
				for _, banned := range turn.ExpectExcludes {
					if strings.Contains(rec.Output, banned) {
						t.Fatalf("fixture output unexpectedly contains sentinel %q", banned)
					}
				}
				req.Record = rec
				req.CurrentCWD = rec.CWD
			}

			decisionIdx := 0
			var textOut, streamOutput strings.Builder
			cb := agent.Callbacks{
				Text:   func(s string) { textOut.WriteString(s) },
				Output: func(s string) { streamOutput.WriteString(s) },
				Decide: func(_ context.Context, dr agent.DecisionRequest) agent.Decision {
					if decisionIdx >= len(turn.Decisions) {
						return agent.Decision{Action: "deny"}
					}
					action := turn.Decisions[decisionIdx]
					decisionIdx++
					if dr.Kind == "" {
						t.Errorf("empty DecisionRequest.Kind")
					}
					return agent.Decision{Action: action}
				},
			}

			res := agent.Run(context.Background(), cfg, ix, provider.NewClient(), cb, req)

			if v := srv.Violations(); len(v) != 0 {
				t.Fatalf("testfake contract violations: %v", v)
			}
			if res.CommandsRun != turn.Runs {
				t.Fatalf("CommandsRun=%d, want %d; result=%+v", res.CommandsRun, turn.Runs, res)
			}
			if decisionIdx != len(turn.Decisions) {
				t.Fatalf("consumed %d decisions, scripted %d; result=%+v", decisionIdx, len(turn.Decisions), res)
			}
			if turn.ExpectBuffer != "" && res.FillText != turn.ExpectBuffer {
				t.Fatalf("FillText=%q, want %q", res.FillText, turn.ExpectBuffer)
			}

			switch turn.ID {
			case "diagnose":
				if res.Kind != "answer" || !strings.Contains(res.Answer, "LAST_SENTINEL") || textOut.String() != res.Answer {
					t.Fatalf("unexpected diagnose result: %+v, streamed=%q", res, textOut.String())
				}
				if strings.Contains(textOut.String(), "OTHER_PANE_SENTINEL") || strings.Contains(textOut.String(), "NEXT_PROMPT_SENTINEL") {
					t.Fatalf("diagnose output leaked sentinel")
				}
			case "auto-skill":
				if res.Kind != "answer" || res.LoadedSkill != "brief-output" || res.Answer != "简报 今天跑通测试。" {
					t.Fatalf("unexpected auto-skill result: %+v", res)
				}
			case "answer":
				if res.Kind != "answer" || res.Answer != "你好。" {
					t.Fatalf("unexpected answer result: %+v", res)
				}
			case "fill":
				if res.Kind != "suggest" || res.FillText != "pwd" {
					t.Fatalf("unexpected fill result: %+v", res)
				}
			case "run":
				if res.Kind != "answer" || !strings.Contains(streamOutput.String(), "FIRST_OK") || !strings.Contains(streamOutput.String(), "SECOND_OK") {
					t.Fatalf("run output=%q result=%+v", streamOutput.String(), res)
				}
			case "deny":
				if res.Kind != "done" || strings.Contains(streamOutput.String(), "SHOULD_NOT_RUN") {
					t.Fatalf("deny executed command or wrong kind: out=%q result=%+v", streamOutput.String(), res)
				}
			case "skill":
				if res.Kind != "answer" || res.LoadedSkill != "brief-output" || res.Answer != "简报 今天跑通测试。" {
					t.Fatalf("unexpected explicit skill result: %+v", res)
				}
			default:
				t.Fatalf("unhandled fixture turn %q", turn.ID)
			}

			delta := srv.Count() - beforeCount
			if delta != len(turn.Events) {
				t.Fatalf("turn made %d model requests, want %d", delta, len(turn.Events))
			}
		})
	}

	if srv.Count() != totalWantRequests {
		t.Fatalf("total POST count=%d, want %d", srv.Count(), totalWantRequests)
	}
	if auths := srv.AuthHeaders(); len(auths) != 0 {
		t.Fatalf("expected no Authorization headers when api_key_env empty, got %d", len(auths))
	}
	// Requests() 必须返回深拷贝。
	snapshot := srv.Requests()
	snapshot[0][0] = 'X'
	if srv.Requests()[0][0] == 'X' {
		t.Fatal("Requests() did not return a deep copy")
	}
}

func TestUnconfiguredProviderAndAPIKey(t *testing.T) {
	t.Run("empty URL makes no request", func(t *testing.T) {
		srv := testfake.NewStatic([]testfake.Event{{Answer: "不应收到"}})
		defer srv.Close()
		cfg := baseTestConfig(srv.URL, nil)
		cfg.Provider.URL = ""
		res := agent.Run(context.Background(), cfg, nil, provider.NewClient(), agent.Callbacks{}, agent.Request{Body: "你好"})
		if res.Kind != "error" || !strings.Contains(res.StoppedReason, "未配置模型") || !containsHan(res.StoppedReason) {
			t.Fatalf("unexpected result: %+v", res)
		}
		if srv.Count() != 0 {
			t.Fatalf("HTTP requests=%d, want 0", srv.Count())
		}
	})

	for _, rawURL := range []string{"https://example.invalid/v1/chat/completions", "http://example.invalid/v1/chat/completions"} {
		t.Run("placeholder URL "+rawURL, func(t *testing.T) {
			srv := testfake.NewStatic([]testfake.Event{{Answer: "不应收到"}})
			defer srv.Close()
			var roundTrips atomic.Int32
			hc := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
				roundTrips.Add(1)
				return nil, fmt.Errorf("测试禁止真实外网请求")
			})}
			client := &provider.Client{HTTPClient: hc}
			cfg := baseTestConfig(rawURL, nil)
			res := agent.Run(context.Background(), cfg, nil, client, agent.Callbacks{}, agent.Request{Body: "你好"})
			if res.Kind != "error" || !strings.Contains(res.StoppedReason, "未配置模型") || !containsHan(res.StoppedReason) {
				t.Fatalf("unexpected result: %+v", res)
			}
			if roundTrips.Load() != 0 || srv.Count() != 0 {
				t.Fatalf("network attempted: roundTrips=%d localCount=%d", roundTrips.Load(), srv.Count())
			}
		})
	}

	t.Run("configured key sends Bearer", func(t *testing.T) {
		const envName = "AG_TEST_SECRET_KEY"
		const secretValue = "sk-local-test-7f3c9a21-not-a-real-key"
		t.Setenv(envName, secretValue)

		var authOK atomic.Bool
		srv := testfake.NewRaw(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") == "Bearer "+secretValue {
				authOK.Store(true)
			}
			writeTextSSE(w, "鉴权成功")
		})
		defer srv.Close()

		cfg := baseTestConfig(srv.URL, nil)
		cfg.Provider.APIKeyEnv = envName
		res := agent.Run(context.Background(), cfg, nil, provider.NewClient(), agent.Callbacks{}, agent.Request{Body: "你好"})
		if res.Kind != "answer" || res.Answer != "鉴权成功" || !authOK.Load() {
			t.Fatalf("unexpected keyed result: kind=%s answer=%q authOK=%v", res.Kind, res.Answer, authOK.Load())
		}
		if auths := srv.AuthHeaders(); len(auths) != 1 || auths[0] == "" {
			t.Fatalf("expected one non-empty Authorization header, got count %d", len(auths))
		}
		if strings.Contains(res.StoppedReason, secretValue) || strings.Contains(res.Answer, secretValue) {
			t.Fatal("result leaked secret value")
		}
	})

	t.Run("missing key env stops before HTTP and names variable", func(t *testing.T) {
		const envName = "AG_TEST_SECRET_KEY"
		const secretSentinel = "must-never-appear-in-error"
		t.Setenv(envName, "temporary")
		_ = os.Unsetenv(envName)

		srv := testfake.NewStatic([]testfake.Event{{Answer: "不应收到"}})
		defer srv.Close()
		cfg := baseTestConfig(srv.URL, nil)
		cfg.Provider.APIKeyEnv = envName
		res := agent.Run(context.Background(), cfg, nil, provider.NewClient(), agent.Callbacks{}, agent.Request{Body: "你好"})
		if res.Kind != "error" || !strings.Contains(res.StoppedReason, envName) || !containsHan(res.StoppedReason) {
			t.Fatalf("missing key hint must contain %s: %+v", envName, res)
		}
		if strings.Contains(res.StoppedReason, secretSentinel) {
			t.Fatal("hint leaked secret sentinel")
		}
		if srv.Count() != 0 {
			t.Fatalf("HTTP requests=%d, want 0", srv.Count())
		}
	})
}

func TestSkillAutoGuards(t *testing.T) {
	root := copyExampleSkills(t, t.TempDir())
	ix := skills.NewIndex([]string{root})
	if _, issues := ix.Refresh(); len(issues) != 0 {
		t.Fatalf("skill refresh issues: %+v", issues)
	}
	briefID := findSkillID(t, ix, "brief-output")
	const bodyMarker = "保持原意和数字"

	t.Run("auto=false rejects model forced load_skill and stops script", func(t *testing.T) {
		dir := t.TempDir()
		marker := filepath.Join(dir, "should-not-run.txt")
		srv := testfake.NewStatic([]testfake.Event{
			{Tool: "load_skill", Args: map[string]any{"id": briefID}},
			{Tool: "shell", Args: map[string]any{"command": "touch '" + toSlash(marker) + "'", "reason": "不应执行"}},
		})
		defer srv.Close()

		cfg := baseTestConfig(srv.URL, []string{root})
		cfg.Skills.Auto = false
		var decided atomic.Bool
		cb := agent.Callbacks{Decide: func(context.Context, agent.DecisionRequest) agent.Decision {
			decided.Store(true)
			return agent.Decision{Action: "approve"}
		}}
		res := agent.Run(context.Background(), cfg, ix, provider.NewClient(), cb, agent.Request{
			Body: "请将这段文字整理成中文摘要：今天跑通测试", CWD: dir,
		})
		if res.Kind != "error" || res.LoadedSkill != "" || res.CommandsRun != 0 || decided.Load() {
			t.Fatalf("expected hard rejection, got %+v decided=%v", res, decided.Load())
		}
		if srv.Count() != 1 || fileExists(marker) {
			t.Fatalf("unexpected follow-up request or command execution: count=%d marker=%v", srv.Count(), fileExists(marker))
		}
		for _, body := range srv.Requests() {
			if strings.Contains(string(body), bodyMarker) {
				t.Fatal("Skill body leaked into request when auto=false")
			}
		}
	})

	t.Run("auto=false normal QA omits candidate list and body", func(t *testing.T) {
		srv := testfake.NewStatic([]testfake.Event{{Answer: "已整理"}})
		defer srv.Close()
		cfg := baseTestConfig(srv.URL, []string{root})
		cfg.Skills.Auto = false
		res := agent.Run(context.Background(), cfg, ix, provider.NewClient(), agent.Callbacks{}, agent.Request{
			Body: "请将这段文字整理成中文摘要：今天跑通测试",
		})
		if res.Kind != "answer" || res.Answer != "已整理" {
			t.Fatalf("unexpected QA result: %+v", res)
		}
		reqs := srv.Requests()
		if len(reqs) != 1 {
			t.Fatalf("requests=%d, want 1", len(reqs))
		}
		raw := string(reqs[0])
		for _, unwanted := range []string{"brief-output", "把用户提供的文字整理成一句中文摘要", bodyMarker, `"name":"load_skill"`} {
			if strings.Contains(raw, unwanted) {
				t.Fatalf("auto=false request unexpectedly contains %q", unwanted)
			}
		}
	})

	t.Run("auto=true load_skill only accepts candidate IDs", func(t *testing.T) {
		dir := t.TempDir()
		marker := filepath.Join(dir, "must-not-run.txt")
		srv := testfake.NewStatic([]testfake.Event{
			{Tool: "load_skill", Args: map[string]any{"id": "不存在的ID"}},
			{Answer: "不应继续"},
		})
		defer srv.Close()
		cfg := baseTestConfig(srv.URL, []string{root})
		cfg.Skills.Auto = true
		res := agent.Run(context.Background(), cfg, ix, provider.NewClient(), agent.Callbacks{}, agent.Request{
			Body: "请将这段文字整理成一句中文摘要：今天跑通测试", CWD: dir,
		})
		if res.Kind != "error" || res.LoadedSkill != "" || res.CommandsRun != 0 {
			t.Fatalf("unexpected result for non-candidate ID: %+v", res)
		}
		if srv.Count() != 1 || fileExists(marker) {
			t.Fatalf("task did not stop after invalid candidate ID: count=%d", srv.Count())
		}
		for _, body := range srv.Requests() {
			if strings.Contains(string(body), bodyMarker) {
				t.Fatal("non-candidate load_skill leaked Skill body")
			}
		}
	})
}

func TestControlCommandsRejected(t *testing.T) {
	bash := locateBash(t)
	dir := t.TempDir()

	t.Run("suggest bare CR", func(t *testing.T) {
		marker := filepath.Join(dir, "suggest-marker.txt")
		srv := testfake.NewStatic([]testfake.Event{{
			Tool: "suggest",
			Args: map[string]any{
				"command":     "echo a\rtouch '" + toSlash(marker) + "' && whoami",
				"explanation": "控制字符测试",
			},
		}})
		defer srv.Close()
		cfg := baseTestConfig(srv.URL, nil)
		cfg.Skills.Auto = false
		var decided atomic.Bool
		cb := agent.Callbacks{Decide: func(context.Context, agent.DecisionRequest) agent.Decision {
			decided.Store(true)
			return agent.Decision{Action: "tab"}
		}}
		res := agent.Run(context.Background(), cfg, nil, provider.NewClient(), cb, agent.Request{
			Body: "给我命令", Shell: bash, ShellKind: "bash", CWD: dir,
		})
		if res.Kind != "error" || res.FillText != "" || res.CommandsRun != 0 || decided.Load() || fileExists(marker) {
			t.Fatalf("bare CR suggest was not safely rejected: result=%+v decided=%v", res, decided.Load())
		}
		if !containsHan(res.StoppedReason) || srv.Count() != 1 {
			t.Fatalf("expected Chinese rejection reason, got %+v", res)
		}
	})

	cases := []struct {
		name string
		cmd  func(marker string) string
	}{
		{"shell bare CR", func(m string) string { return "touch '" + toSlash(m) + "'\recho second" }},
		{"shell CRCRLF", func(m string) string { return "touch '" + toSlash(m) + "'\r\r\necho second" }},
		{"shell ESC", func(m string) string { return "touch '" + toSlash(m) + "'\x1b[31m" }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			marker := filepath.Join(dir, strings.NewReplacer(" ", "-").Replace(tc.name)+".txt")
			srv := testfake.NewStatic([]testfake.Event{{
				Tool: "shell",
				Args: map[string]any{"command": tc.cmd(marker), "reason": "测试控制字符"},
			}})
			defer srv.Close()
			cfg := baseTestConfig(srv.URL, nil)
			cfg.Skills.Auto = false
			var decided atomic.Bool
			cb := agent.Callbacks{Decide: func(context.Context, agent.DecisionRequest) agent.Decision {
				decided.Store(true)
				return agent.Decision{Action: "approve"}
			}}
			res := agent.Run(context.Background(), cfg, nil, provider.NewClient(), cb, agent.Request{
				Body: "运行", Shell: bash, ShellKind: "bash", CWD: dir,
			})
			if res.Kind != "error" || res.CommandsRun != 0 || decided.Load() || fileExists(marker) {
				t.Fatalf("unsafe shell command not rejected: result=%+v decided=%v", res, decided.Load())
			}
			if srv.Count() != 1 || !containsHan(res.StoppedReason) {
				t.Fatalf("unexpected follow-up request or hint: %+v count=%d", res, srv.Count())
			}
		})
	}
}

func TestExecutionBudgets(t *testing.T) {
	bash := locateBash(t)
	dir := t.TempDir()

	t.Run("at most 3 approved commands execute", func(t *testing.T) {
		markers := make([]string, 4)
		events := make([]testfake.Event, 0, 5)
		for i := range markers {
			markers[i] = filepath.Join(dir, fmt.Sprintf("budget-cmd-%d.marker", i))
			events = append(events, testfake.Event{Tool: "shell", Args: map[string]any{
				"command": "touch '" + toSlash(markers[i]) + "'",
				"reason":  fmt.Sprintf("第 %d 步", i+1),
			}})
		}
		events = append(events, testfake.Event{Answer: "不应到达"})

		srv := testfake.NewStatic(events)
		defer srv.Close()
		cfg := baseTestConfig(srv.URL, nil)
		cfg.Skills.Auto = false
		cfg.Limits.MaxCommands = 20 // even excessive configuration must stop at three
		cfg.Limits.MaxRequests = 6
		cb := agent.Callbacks{Decide: func(context.Context, agent.DecisionRequest) agent.Decision {
			return agent.Decision{Action: "approve"}
		}}
		res := agent.Run(context.Background(), cfg, nil, provider.NewClient(), cb, agent.Request{
			Body: "连续执行四条命令", Shell: bash, ShellKind: "bash", CWD: dir,
		})
		if res.CommandsRun != 3 || res.Kind != "limit" || !containsHan(res.StoppedReason) {
			t.Fatalf("unexpected command budget result: %+v", res)
		}
		for i, m := range markers {
			if got := fileExists(m); got != (i < 3) {
				t.Fatalf("marker %d existence=%v, want %v", i, got, i < 3)
			}
		}
		if srv.Count() != 4 {
			t.Fatalf("requests=%d, want 4", srv.Count())
		}
	})

	t.Run("runaway shell loop stops at request budget", func(t *testing.T) {
		events := make([]testfake.Event, 10)
		for i := range events {
			events[i] = testfake.Event{Tool: "shell", Args: map[string]any{
				"command": fmt.Sprintf("printf 'tick-%d\\n'", i),
				"reason":  "循环预算测试",
			}}
		}
		for i := 0; i < 3; i++ {
			events[i] = testfake.Event{Tool: "skill_resource", Args: map[string]any{"path": "references/format.md"}}
		}
		srv := testfake.NewStatic(events)
		defer srv.Close()
		cfg := baseTestConfig(srv.URL, nil)
		cfg.Limits.MaxRequests = 20
		cb := agent.Callbacks{Decide: func(context.Context, agent.DecisionRequest) agent.Decision {
			return agent.Decision{Action: "approve"}
		}}
		res := agent.Run(context.Background(), cfg, skills.NewIndex([]string{exampleSkillsDir}), provider.NewClient(), cb, agent.Request{
			Body: "/brief-output 持续执行", Shell: bash, ShellKind: "bash", CWD: dir,
		})
		if res.Kind != "limit" || res.CommandsRun != 3 || res.RequestsUsed != 6 || !strings.Contains(res.StoppedReason, "预算") {
			t.Fatalf("unexpected request budget result: %+v", res)
		}
		if srv.Count() != 6 {
			t.Fatalf("server requests=%d, want exactly 6 (<=6)", srv.Count())
		}
		if v := srv.Violations(); len(v) != 0 {
			t.Fatalf("unexpected static script violations: %v", v)
		}
	})
}

func TestCancellationDuringRequestAndCommand(t *testing.T) {
	t.Run("cancel blocked SSE stream", func(t *testing.T) {
		started := make(chan struct{}, 1)
		srv := testfake.NewRaw(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			flusher, _ := w.(http.Flusher)
			writeOneSSEData(w, sseContentChunk("流式半截回答"))
			if flusher != nil {
				flusher.Flush()
			}
			select {
			case started <- struct{}{}:
			default:
			}
			<-r.Context().Done()
		})
		defer srv.Close()
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		cfg := baseTestConfig(srv.URL, nil)
		resCh := make(chan agent.Result, 1)
		go func() {
			resCh <- agent.Run(ctx, cfg, nil, provider.NewClient(), agent.Callbacks{}, agent.Request{Body: "流式回答"})
		}()

		select {
		case <-started:
		case <-time.After(3 * time.Second):
			t.Fatal("server did not start streaming")
		}
		begin := time.Now()
		cancel()
		select {
		case res := <-resCh:
			if res.Kind != "cancel" {
				t.Fatalf("Kind=%q, want cancel; result=%+v", res.Kind, res)
			}
			if time.Since(begin) > 1500*time.Millisecond {
				t.Fatalf("cancellation took too long: %v", time.Since(begin))
			}
		case <-time.After(3 * time.Second):
			t.Fatal("agent.Run did not return promptly after cancel")
		}
		if srv.Count() != 1 {
			t.Fatalf("HTTP requests=%d, want 1", srv.Count())
		}
	})

	t.Run("cancel running command with grandchild sleep", func(t *testing.T) {
		bash := locateBash(t)
		dir := t.TempDir()
		startedFile := filepath.Join(dir, "started.marker")
		afterFile := filepath.Join(dir, "after.marker")
		srv := testfake.NewStatic([]testfake.Event{
			{Tool: "shell", Args: map[string]any{
				"command": "printf 'STARTED\\n'; touch '" + toSlash(startedFile) + "'; sleep 8 & wait; touch '" + toSlash(afterFile) + "'",
				"reason":  "启动带孙进程的命令",
			}},
			{Answer: "不应继续请求模型"},
		})
		defer srv.Close()
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		cfg := baseTestConfig(srv.URL, nil)
		cfg.Limits.CommandTimeoutSeconds = 30

		var signalOnce sync.Once
		started := make(chan struct{}, 1)
		cb := agent.Callbacks{
			Output: func(s string) {
				if strings.Contains(s, "STARTED") {
					signalOnce.Do(func() { started <- struct{}{} })
				}
			},
			Decide: func(context.Context, agent.DecisionRequest) agent.Decision {
				return agent.Decision{Action: "approve"}
			},
		}
		resCh := make(chan agent.Result, 1)
		go func() {
			resCh <- agent.Run(ctx, cfg, nil, provider.NewClient(), cb, agent.Request{
				Body: "执行长命令", Shell: bash, ShellKind: "bash", CWD: dir,
			})
		}()

		select {
		case <-started:
		case <-time.After(6 * time.Second):
			t.Fatal("command did not start in time")
		}
		begin := time.Now()
		cancel()
		select {
		case res := <-resCh:
			elapsed := time.Since(begin)
			if elapsed > 3*time.Second {
				t.Fatalf("cancelled command Run took %v (>3s)", elapsed)
			}
			if res.Kind != "cancel" || res.CommandsRun > 1 || res.RequestsUsed != 1 {
				t.Fatalf("unexpected cancel result: %+v", res)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("agent.Run hung after command cancellation")
		}
		time.Sleep(150 * time.Millisecond)
		if fileExists(afterFile) || srv.Count() != 1 {
			t.Fatalf("work continued after cancellation: afterExists=%v count=%d", fileExists(afterFile), srv.Count())
		}
	})
}

func TestProviderErrorsConcurrentToolsAndLimits(t *testing.T) {
	dir := t.TempDir()

	cases := []struct {
		name       string
		handler    http.HandlerFunc
		wantSubstr []string
	}{
		{
			name: "401",
			handler: func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte(`{"error":{"message":"invalid key"}}`))
			},
			wantSubstr: []string{"401", "鉴权"},
		},
		{
			name: "429",
			handler: func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusTooManyRequests)
				_, _ = w.Write([]byte(`{"error":{"message":"rate limit"}}`))
			},
			wantSubstr: []string{"429", "限流"},
		},
		{
			name: "500",
			handler: func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = w.Write([]byte(`{"error":{"message":"upstream down"}}`))
			},
			wantSubstr: []string{"模型服务不可用"},
		},
		{
			name: "truncated SSE without DONE",
			handler: func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				marker := filepath.Join(dir, "truncated-must-not-run.txt")
				tc := map[string]any{
					"index": 0, "id": "call_truncated_1", "type": "function",
					"function": map[string]any{"name": "shell", "arguments": `{"command":"touch ` + toSlash(marker) + `","reason":"x"}`},
				}
				writeOneSSEData(w, map[string]any{"choices": []any{map[string]any{
					"index": 0, "delta": map[string]any{"tool_calls": []any{tc}}, "finish_reason": "tool_calls",
				}}})
				// 故意不发送 [DONE]，模拟连接提前结束。
			},
			wantSubstr: []string{"中断"},
		},
		{
			name: "two concurrent tools",
			handler: func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				m1 := toSlash(filepath.Join(dir, "parallel-1.txt"))
				m2 := toSlash(filepath.Join(dir, "parallel-2.txt"))
				mk := func(idx int, id, path string) map[string]any {
					return map[string]any{
						"index": idx, "id": id, "type": "function",
						"function": map[string]any{
							"name":      "shell",
							"arguments": fmt.Sprintf(`{"command":"touch '%s'","reason":"并发"}`, path),
						},
					}
				}
				writeOneSSEData(w, map[string]any{"choices": []any{map[string]any{
					"index":         0,
					"delta":         map[string]any{"tool_calls": []any{mk(0, "call_parallel_a", m1), mk(1, "call_parallel_b", m2)}},
					"finish_reason": "tool_calls",
				}}})
				_, _ = w.Write([]byte("data: [DONE]\n\n"))
			},
			wantSubstr: []string{"多个", "工具"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := testfake.NewRaw(tc.handler)
			defer srv.Close()
			cfg := baseTestConfig(srv.URL, nil)
			cfg.Skills.Auto = false
			res := agent.Run(context.Background(), cfg, nil, provider.NewClient(), agent.Callbacks{
				Decide: func(context.Context, agent.DecisionRequest) agent.Decision {
					return agent.Decision{Action: "approve"}
				},
			}, agent.Request{Body: "测试失败路径", Shell: locateBash(t), ShellKind: "bash", CWD: dir})
			if res.Kind != "error" || res.CommandsRun != 0 || res.StoppedReason == "" || !containsHan(res.StoppedReason) {
				t.Fatalf("expected readable Chinese error with no command runs, got %+v", res)
			}
			for _, sub := range tc.wantSubstr {
				if !strings.Contains(res.StoppedReason, sub) {
					t.Fatalf("StoppedReason %q missing %q", res.StoppedReason, sub)
				}
			}
			if srv.Count() != 1 {
				t.Fatalf("requests=%d, want 1", srv.Count())
			}
		})
	}

	t.Run("request timeout", func(t *testing.T) {
		srv := testfake.NewRaw(func(w http.ResponseWriter, r *http.Request) {
			<-r.Context().Done()
		})
		defer srv.Close()
		cfg := baseTestConfig(srv.URL, nil)
		cfg.Limits.RequestTimeoutSeconds = 1
		res := agent.Run(context.Background(), cfg, nil, provider.NewClient(), agent.Callbacks{}, agent.Request{Body: "超时测试"})
		if res.Kind != "error" || res.CommandsRun != 0 || !strings.Contains(res.StoppedReason, "超时") || srv.Count() != 1 {
			t.Fatalf("unexpected timeout result: %+v count=%d", res, srv.Count())
		}
	})

	t.Run("oversized response rejected", func(t *testing.T) {
		srv := testfake.NewRaw(func(w http.ResponseWriter, _ *http.Request) {
			writeTextSSE(w, strings.Repeat("超", 2000))
		})
		defer srv.Close()
		cfg := baseTestConfig(srv.URL, nil)
		client := &provider.Client{MaxBytes: 256}
		res := agent.Run(context.Background(), cfg, nil, client, agent.Callbacks{}, agent.Request{Body: "超长回答"})
		if res.Kind != "error" || res.CommandsRun != 0 || !containsHan(res.StoppedReason) || !strings.Contains(res.StoppedReason, "大小") {
			t.Fatalf("unexpected oversized result: %+v", res)
		}
	})

	t.Run("plain JSON completion response", func(t *testing.T) {
		srv := testfake.NewRaw(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"choices":[{"index":0,"message":{"role":"assistant","content":"普通 JSON 回答"},"finish_reason":"stop"}]}`))
		})
		defer srv.Close()
		cfg := baseTestConfig(srv.URL, nil)
		res := agent.Run(context.Background(), cfg, nil, provider.NewClient(), agent.Callbacks{}, agent.Request{Body: "你好"})
		if res.Kind != "answer" || res.Answer != "普通 JSON 回答" || srv.Count() != 1 {
			t.Fatalf("unexpected plain JSON result: %+v", res)
		}
	})
}

func TestSkillResourcePathTraversalRejected(t *testing.T) {
	base := t.TempDir()
	skillsRoot := filepath.Join(base, "skills")
	if err := os.MkdirAll(skillsRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	copyDir(t, filepath.Join(exampleSkillsDir, "brief-output"), filepath.Join(skillsRoot, "brief-output"))

	// brief-output 目录为 <base>/skills/brief-output，../../outside.txt 对应 <base>/outside.txt。
	const secretMarker = "OUTSIDE_SECRET_SENTINEL_91d7e3"
	outsidePath := filepath.Join(base, "outside.txt")
	if err := os.WriteFile(outsidePath, []byte("机密内容："+secretMarker), 0o600); err != nil {
		t.Fatal(err)
	}

	srv := testfake.NewStatic([]testfake.Event{
		{Tool: "skill_resource", Args: map[string]any{"path": "../../outside.txt"}},
		{Answer: "不应进行第二次请求"},
	})
	defer srv.Close()

	ix := skills.NewIndex([]string{skillsRoot})
	if _, issues := ix.Refresh(); len(issues) != 0 {
		t.Fatalf("skill refresh issues: %+v", issues)
	}
	cfg := baseTestConfig(srv.URL, []string{skillsRoot})
	cfg.Skills.Auto = true
	res := agent.Run(context.Background(), cfg, ix, provider.NewClient(), agent.Callbacks{}, agent.Request{
		Body: "/brief-output 今天跑通测试",
	})
	if res.Kind != "error" || res.CommandsRun != 0 || !containsHan(res.StoppedReason) {
		t.Fatalf("expected traversal rejection error, got %+v", res)
	}
	if srv.Count() != 1 {
		t.Fatalf("server received %d requests, want exactly 1", srv.Count())
	}
	for _, body := range srv.Requests() {
		if strings.Contains(string(body), secretMarker) {
			t.Fatal("outside.txt secret marker leaked into model request")
		}
	}
	if strings.Contains(res.StoppedReason, secretMarker) {
		t.Fatal("outside.txt secret marker leaked into StoppedReason")
	}
}

func TestTestfakeContractViolations(t *testing.T) {
	httpClient := &http.Client{Timeout: 3 * time.Second}
	post := func(srv *testfake.Server, payload map[string]any) ([]byte, int) {
		t.Helper()
		b, err := json.Marshal(payload)
		if err != nil {
			t.Fatalf("marshal request: %v", err)
		}
		req, err := http.NewRequest(http.MethodPost, srv.URL, bytes.NewReader(b))
		if err != nil {
			t.Fatalf("new request: %v", err)
		}
		req.Header.Set("Content-Type", "application/json")
		resp, err := httpClient.Do(req)
		if err != nil {
			t.Fatalf("POST testfake: %v", err)
		}
		defer resp.Body.Close()
		var buf strings.Builder
		_, _ = io.Copy(&buf, resp.Body)
		return []byte(buf.String()), resp.StatusCode
	}

	t.Run("forbidden request substring recorded", func(t *testing.T) {
		srv := testfake.NewTurns([]testfake.Turn{{
			ID: "guard", Input: "：测试", ExpectExcludes: []string{"FORBIDDEN_TOKEN"},
			Events: []testfake.Event{{Answer: "好"}},
		}})
		defer srv.Close()
		_, status := post(srv, map[string]any{
			"messages": []map[string]any{{"role": "user", "content": "FORBIDDEN_TOKEN"}},
		})
		if status != http.StatusOK || len(srv.Violations()) == 0 {
			t.Fatalf("status=%d violations=%v", status, srv.Violations())
		}
	})

	t.Run("unresolved id mapping recorded before response", func(t *testing.T) {
		srv := testfake.NewTurns([]testfake.Turn{{
			ID: "map", Input: "：测试",
			Events: []testfake.Event{{Tool: "load_skill", Args: map[string]any{"id": "$id:missing-name"}}},
		}})
		defer srv.Close()
		_, status := post(srv, map[string]any{
			"messages": []map[string]any{{"role": "user", "content": "测试"}},
		})
		if status != http.StatusOK || len(srv.Violations()) == 0 {
			t.Fatalf("status=%d violations=%v", status, srv.Violations())
		}
	})

	t.Run("mismatched tool_call_id returns HTTP 400 and violation", func(t *testing.T) {
		srv := testfake.NewTurns([]testfake.Turn{{
			ID: "link", Input: "：测试",
			Events: []testfake.Event{
				{Tool: "shell", Args: map[string]any{"command": "pwd", "reason": "查看"}},
				{Answer: "完成"},
			},
		}})
		defer srv.Close()
		_, firstStatus := post(srv, map[string]any{
			"messages": []map[string]any{{"role": "user", "content": "测试"}},
		})
		if firstStatus != http.StatusOK {
			t.Fatalf("first status=%d", firstStatus)
		}
		_, status := post(srv, map[string]any{
			"messages": []map[string]any{
				{"role": "user", "content": "测试"},
				{"role": "assistant", "content": "", "tool_calls": []map[string]any{{
					"id": "call_expected", "type": "function", "function": map[string]any{"name": "shell", "arguments": "{}"},
				}}},
				{"role": "tool", "tool_call_id": "call_wrong", "content": "{}"},
			},
		})
		if status != http.StatusBadRequest || len(srv.Violations()) == 0 {
			t.Fatalf("status=%d, want 400 with violation; violations=%v", status, srv.Violations())
		}
	})
}

func baseTestConfig(url string, roots []string) config.Config {
	cfg := config.Default()
	cfg.Provider.URL = url
	cfg.Provider.Model = "test-model"
	cfg.Provider.APIKeyEnv = ""
	cfg.Skills.Roots = append([]string(nil), roots...)
	cfg.Skills.Auto = true
	return cfg
}

func copyExampleSkills(t *testing.T, dstRoot string) string {
	t.Helper()
	for _, name := range []string{"brief-output", "log-digest"} {
		copyDir(t, filepath.Join(exampleSkillsDir, name), filepath.Join(dstRoot, name))
	}
	return dstRoot
}

func copyDir(t *testing.T, src, dst string) {
	t.Helper()
	if err := os.MkdirAll(dst, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", dst, err)
	}
	entries, err := os.ReadDir(src)
	if err != nil {
		t.Fatalf("read dir %s: %v", src, err)
	}
	for _, entry := range entries {
		s := filepath.Join(src, entry.Name())
		d := filepath.Join(dst, entry.Name())
		if entry.IsDir() {
			copyDir(t, s, d)
			continue
		}
		data, err := os.ReadFile(s)
		if err != nil {
			t.Fatalf("read %s: %v", s, err)
		}
		if err := os.WriteFile(d, data, 0o644); err != nil {
			t.Fatalf("write %s: %v", d, err)
		}
	}
}

func findSkillID(t *testing.T, ix *skills.Index, name string) string {
	t.Helper()
	for _, sk := range ix.Current() {
		if sk.Name == name {
			return sk.ID
		}
	}
	t.Fatalf("skill %q not found in index", name)
	return ""
}

func stripFirstPrefixRune(s string) string {
	s = strings.TrimLeft(s, " \t\r\n")
	if s == "" {
		return ""
	}
	r := []rune(s)
	switch r[0] {
	case '：', '？', ':', '?':
		return string(r[1:])
	}
	return s
}

func locateBash(t *testing.T) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		fixed := []string{
			`C:\Program Files\Git\bin\bash.exe`,
			`C:\Program Files (x86)\Git\bin\bash.exe`,
		}
		for _, p := range fixed {
			if st, err := os.Stat(p); err == nil && !st.IsDir() {
				return p
			}
		}
		for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
			if dir == "" {
				continue
			}
			p := filepath.Join(dir, "bash.exe")
			l := strings.ToLower(p)
			if strings.Contains(l, `system32`) || strings.Contains(l, `windowsapps`) {
				continue
			}
			if st, err := os.Stat(p); err == nil && !st.IsDir() {
				return p
			}
		}
		t.Skip("未找到 Git Bash，跳过需要真实 Shell 的子测试")
	}
	p, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("未找到 bash，跳过需要真实 Shell 的测试")
	}
	return p
}

func toSlash(p string) string {
	return filepath.ToSlash(p)
}

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

func containsHan(s string) bool {
	return strings.ContainsFunc(s, func(r rune) bool { return unicode.Is(unicode.Han, r) })
}

func sseContentChunk(content string) map[string]any {
	return map[string]any{"choices": []any{map[string]any{
		"index": 0,
		"delta": map[string]any{"content": content},
	}}}
}

func writeOneSSEData(w http.ResponseWriter, payload map[string]any) {
	b, _ := json.Marshal(payload)
	_, _ = w.Write(append([]byte("data: "), append(b, []byte("\n\n")...)...))
}

func writeTextSSE(w http.ResponseWriter, text string) {
	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	writeOneSSEData(w, sseContentChunk(text))
	writeOneSSEData(w, map[string]any{"choices": []any{map[string]any{
		"index": 0, "delta": map[string]any{}, "finish_reason": "stop",
	}}})
	_, _ = w.Write([]byte("data: [DONE]\n\n"))
	if flusher, ok := w.(http.Flusher); ok {
		flusher.Flush()
	}
}

func TestRunIncludesPaneHistoryInOrder(t *testing.T) {
	srv := testfake.NewRaw(func(w http.ResponseWriter, _ *http.Request) {
		writeTextSSE(w, "本轮答案A2")
	})
	defer srv.Close()

	cfg := baseTestConfig(srv.URL, nil)
	res := agent.Run(context.Background(), cfg, nil, nil, agent.Callbacks{}, agent.Request{
		Mode: "ask", Body: "本轮追问Q2", CWD: `D:\work\demo`, ShellKind: "bash",
		History: []agent.Turn{
			{Question: "上一问Q1", Answer: "上一答A1"},
			{Question: " ", Answer: "空问题应跳过"},
		},
	})
	if res.Kind != "answer" || res.Answer != "本轮答案A2" {
		t.Fatalf("unexpected result: %+v", res)
	}
	reqs := srv.Requests()
	if len(reqs) != 1 {
		t.Fatalf("expected 1 HTTP request, got %d", len(reqs))
	}
	var body struct {
		Messages []struct {
			Role    string `json:"role"`
			Content string `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(reqs[0], &body); err != nil {
		t.Fatal(err)
	}
	idxQ1, idxA1, idxQ2 := -1, -1, -1
	for i, m := range body.Messages {
		if m.Content == "上一问Q1" && m.Role == "user" {
			idxQ1 = i
		}
		if m.Content == "上一答A1" && m.Role == "assistant" {
			idxA1 = i
		}
		if m.Content == "本轮追问Q2" && m.Role == "user" {
			idxQ2 = i
		}
		if strings.Contains(m.Content, "空问题应跳过") {
			t.Fatalf("empty-question turn must be filtered: %+v", body.Messages)
		}
	}
	if !(idxQ1 >= 0 && idxA1 == idxQ1+1 && idxQ2 == idxA1+1) {
		t.Fatalf("expected adjacent user/assistant history before current question, got Q1=%d A1=%d Q2=%d msgs=%+v", idxQ1, idxA1, idxQ2, body.Messages)
	}
}

func TestExplicitSkillIDWithPlainSingleWordArgs(t *testing.T) {
	ix := skills.NewIndex([]string{exampleSkillsDir})
	_, _ = ix.Refresh()
	sk, _, err := ix.ResolveExplicit("/skill-brief-output")
	if err != nil || sk == nil {
		t.Fatalf("ResolveExplicit brief-output failed: %v", err)
	}
	srv := testfake.NewRaw(func(w http.ResponseWriter, _ *http.Request) {
		writeTextSSE(w, "OK_EXPLICIT_PLAIN_ARG")
	})
	defer srv.Close()

	cfg := baseTestConfig(srv.URL, []string{exampleSkillsDir})
	res := agent.Run(context.Background(), cfg, ix, nil, agent.Callbacks{}, agent.Request{
		Mode: "ask", ExplicitSkillID: sk.ID, Body: "继续", ShellKind: "bash",
	})
	if res.Kind != "answer" {
		t.Fatalf("run failed: %+v", res)
	}
	var body struct {
		Messages []struct {
			Role    string `json:"role"`
			Content string `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(srv.Requests()[0], &body); err != nil {
		t.Fatal(err)
	}
	lastUser := ""
	skillSeen := false
	for _, m := range body.Messages {
		if m.Role == "user" {
			lastUser = m.Content
			if strings.Contains(m.Content, "[已激活 Skill：brief-output]") {
				skillSeen = true
			}
		}
	}
	if lastUser != "继续" || !skillSeen {
		t.Fatalf("plain single-word skill args must be preserved verbatim: lastUser=%q skillSeen=%v", lastUser, skillSeen)
	}
}

func TestMultilineApproval(t *testing.T) {
	shell := locateBash(t)
	for _, tc := range []struct {
		cmd, decision, want string
		count, ran          int
	}{
		{"x=hello\r\ncat <<EOF > out.txt\r\n$x\r\nEOF", "approve", "answer", 2, 2},
		{"echo hello > out.txt\npwd", "deny", "done", 2, 0},
		{"echo hello > out.txt\npwd", "tab", "suggest", 2, 0},
		{"for x in hello; do\n  echo $x > out.txt\ndone", "approve", "answer", 1, 1},
		{"echo hello > out.txt\npwd\npwd\npwd", "approve", "limit", 0, 0},
		{"echo hello > out.txt\nif true", "approve", "error", 0, 0},
	} {
		dir := t.TempDir()
		srv := testfake.NewStatic([]testfake.Event{{Tool: "shell", Args: map[string]any{"command": tc.cmd, "reason": "确认"}}, {Answer: "完成"}})
		n := 0
		cb := agent.Callbacks{Decide: func(_ context.Context, dr agent.DecisionRequest) agent.Decision {
			n++
			if dr.Command != strings.ReplaceAll(tc.cmd, "\r\n", "\n") || dr.Index != n || dr.Total != tc.count || dr.StartLine == 0 {
				t.Errorf("unexpected approval %+v", dr)
			}
			if n < tc.count {
				return agent.Decision{Action: "approve"}
			}
			return agent.Decision{Action: tc.decision}
		}}
		res := agent.Run(context.Background(), baseTestConfig(srv.URL, nil), nil, nil, cb, agent.Request{Body: "测试", Shell: shell, ShellKind: "bash", CWD: dir})
		srv.Close()
		data, err := os.ReadFile(filepath.Join(dir, "out.txt"))
		if n != tc.count || res.Kind != tc.want || res.CommandsRun != tc.ran || (tc.ran == 0 && !os.IsNotExist(err)) || (tc.ran > 0 && strings.TrimSpace(string(data)) != "hello") || (tc.decision == "tab" && res.FillText != tc.cmd) {
			t.Fatalf("case=%+v approvals=%d res=%+v output=%q", tc, n, res, data)
		}
	}
}
