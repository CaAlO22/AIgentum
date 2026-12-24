package bridge

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"aigentum/terminal/internal/skills"
)

func loadCases(t *testing.T) []CaseInput {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "..", "docs", "terminal", "examples", "cases.json"))
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Inputs []CaseInput `json:"inputs"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatal(err)
	}
	return doc.Inputs
}

func TestInputCasesFixture(t *testing.T) {
	root := t.TempDir()
	skDir := filepath.Join(root, "skills")
	copyFixtureSkills(t, skDir)
	ix := skills.NewIndex([]string{skDir})
	if _, issues := ix.Refresh(); len(issues) != 0 {
		t.Fatalf("skill issues: %+v", issues)
	}
	if len(ix.Current()) != 2 {
		t.Fatalf("expected 2 skills, got %d", len(ix.Current()))
	}
	for _, c := range loadCases(t) {
		s := SimulateCase(c, ix)
		if s.Mode != c.Mode {
			t.Errorf("text %q mode = %s, want %s", c.Text, s.Mode, c.Mode)
		}
		if s.Mode != "shell" {
			if s.Body != c.Body && c.Mode != "pending" && c.Mode != "pick" {
				t.Errorf("text %q body = %q, want %q", c.Text, s.Body, c.Body)
			}
			if c.Mode == "pick" {
				if s.Query != c.Query {
					t.Errorf("query = %q want %q", s.Query, c.Query)
				}
				got := s.Matches(ix)
				if strings.Join(got, ",") != strings.Join(c.Matches, ",") {
					t.Errorf("matches = %v want %v", got, c.Matches)
				}
			}
		}
	}
}

func TestSkillCompletionAndArgsAndEscape(t *testing.T) {
	root := t.TempDir()
	skDir := filepath.Join(root, "skills")
	copyFixtureSkills(t, skDir)
	ix := skills.NewIndex([]string{skDir})
	ix.Refresh()

	s := NewInputState("")
	s.TypeText("：/skill-bfo", ix)
	if s.Mode != "pick" || !s.PopupOpen {
		t.Fatalf("expected pick popup: %+v", s)
	}
	s.Escape()
	if s.PopupOpen || s.Mode != "pick" || s.Buffer != "：/skill-bfo" {
		t.Fatalf("esc should only close popup: %+v", s)
	}
	s.Backspace(ix)
	if !s.PopupOpen || s.Query != "bf" {
		t.Fatalf("editing query should reopen popup: %+v", s)
	}
	if !s.AcceptCandidate(ix) {
		t.Fatal("accept failed")
	}
	if s.Buffer != "：/skill-brief-output " || s.ChosenSkillID == "" {
		t.Fatalf("buffer after accept: %+v", s)
	}
	s.TypeText("今天跑通测试", ix)
	if s.PopupOpen || s.ChosenSkillID == "" || s.Buffer != "：/skill-brief-output 今天跑通测试" {
		t.Fatalf("args typing reopened popup: %+v", s)
	}
	if !s.Enter(ix) || s.Enter(ix) {
		t.Fatal("enter should submit exactly once")
	}

	// Delete prefix returns to shell, never executes natural language.
	s2 := NewInputState("")
	s2.TypeText("：你好", ix)
	for range []rune("：你好") {
		s2.Backspace(ix)
	}
	if s2.Mode != "shell" || s2.Buffer != "" {
		t.Fatalf("prefix backspace: %+v", s2)
	}
	// Empty ask Enter does not submit.
	s3 := NewInputState("")
	s3.TypeText("：  ", ix)
	if s3.Enter(ix) || s3.Mode != "shell" {
		t.Fatalf("blank enter submitted: %+v", s3)
	}
	// Mid-line and leading space never trigger.
	for _, txt := range []string{"echo ：", " ：hi", ":hi", "?a"} {
		s4 := NewInputState("")
		s4.TypeText(txt, ix)
		if s4.Mode != "shell" {
			t.Fatalf("%q entered assistant", txt)
		}
	}
	// Home then insert: initial non-empty prevents trigger.
	s5 := NewInputState("echo")
	s5.TypeText("？", ix)
	if s5.Mode != "shell" {
		t.Fatal("existing text triggered assistant")
	}
}

func TestBridgeSubmitSuccessAndExpiry(t *testing.T) {
	b, err := New(t.TempDir(), "inst1234")
	if err != nil {
		t.Fatal(err)
	}
	exitCode := 2
	base := Record{V: 1, SessionID: "sess1234", PaneID: "7", Seq: 12, Shell: "bash", CWD: "/tmp", Command: "ls ./missing", ExitCode: &exitCode, Capture: CaptureComplete}
	go func() {
		time.Sleep(20 * time.Millisecond)
		files, _ := filepath.Glob(filepath.Join(b.Dir, "req_*.json"))
		if len(files) == 0 {
			return
		}
		data, _ := os.ReadFile(files[0])
		var req CaptureRequest
		json.Unmarshal(data, &req)
		resp := CaptureResponse{RequestID: req.RequestID, InstanceID: req.InstanceID, PaneID: req.PaneID, SessionID: req.SessionID, Seq: req.Seq, Output: "not found", Capture: CaptureComplete}
		out, _ := json.Marshal(resp)
		os.WriteFile(b.resPath(req.RequestID), out, 0600)
	}()
	rec, err := b.Submit(context.Background(), base, nil)
	if err != nil || rec.Output != "not found" || rec.ExitCode == nil || *rec.ExitCode != 2 {
		t.Fatalf("submit failed: %+v %v", rec, err)
	}

	// Rejected cross-pane response is not returned to caller.
	_, err = b.Submit(context.Background(), base, func(id string) error {
		resp := CaptureResponse{RequestID: id, InstanceID: "inst1234", PaneID: "99", SessionID: "sess1234", Seq: 12, Output: "bad", Capture: CaptureComplete}
		data, _ := json.Marshal(resp)
		os.WriteFile(b.resPath(id), data, 0600)
		return nil
	})
	if err == nil || !strings.Contains(err.Error(), "不匹配") {
		t.Fatalf("expected mismatch rejection, got %v", err)
	}
}

func TestServeSimulatedAndZoneBoundary(t *testing.T) {
	b, _ := New(t.TempDir(), "inst1234")
	req := CaptureRequest{V: 1, RequestID: "req_abcdefghijklmno12345", InstanceID: "inst1234", PaneID: "7", SessionID: "sess1234", Seq: 12, CreatedMS: time.Now().UnixMilli()}
	data, _ := json.Marshal(req)
	os.WriteFile(b.reqPath(req.RequestID), data, 0600)
	lines := []string{"start", "middle", "LAST_SENTINEL"}
	called := false
	ok := b.ServeSimulated(req.RequestID, "7", "sess1234", 12, time.Now().UnixMilli(), func() (string, string) {
		called = true
		out, capState := ExtractSimulatedZone(lines, 0, 2, 3, true, "$ ")
		return out, capState
	})
	if !ok || !called {
		t.Fatal("valid simulated request rejected")
	}
	// Second consumption rejected.
	ok2 := b.ServeSimulated(req.RequestID, "7", "sess1234", 12, time.Now().UnixMilli(), func() (string, string) { return "bad", CaptureComplete })
	if ok2 {
		t.Fatal("replayed request accepted")
	}
	// Stale sequence and no-command seq 0 rejected.
	req2 := req
	req2.RequestID = "req_abcdefghijklmno99999"
	data2, _ := json.Marshal(req2)
	os.WriteFile(b.reqPath(req2.RequestID), data2, 0600)
	if b.ServeSimulated(req2.RequestID, "7", "sess1234", 13, time.Now().UnixMilli(), func() (string, string) { return "x", CaptureComplete }) {
		t.Fatal("stale seq accepted")
	}
	out, _ := ExtractSimulatedZone(lines, 0, 2, 3, false, "$ ")
	if out != "start\nmiddle\nLAST_SENTINEL" {
		t.Fatalf("fixed host extraction: %q", out)
	}
}

func TestActionValidation(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "a.json")
	err := WriteAction(p, Action{V: 1, Kind: "fill", Text: "git log\nbad\rcommand", PaneID: "7", SessionID: "sess1234", Nonce: "nonce123"})
	if err == nil {
		t.Fatal("CR in fill accepted")
	}
	if err := WriteAction(p, Action{V: 1, Kind: "fill", Text: "git log --oneline", PaneID: "7", SessionID: "sess1234", Nonce: "nonce123"}); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadAction(p, "8", "sess1234", "nonce123"); err == nil {
		t.Fatal("wrong pane accepted fill")
	}
	if err := WriteAction(p, Action{V: 1, Kind: "fill", Text: "ls -la", PaneID: "7", SessionID: "sess1234", Nonce: "nonce123"}); err != nil {
		t.Fatal(err)
	}
	a, err := ReadAction(p, "7", "sess1234", "nonce123")
	if err != nil || a.Text != "ls -la" {
		t.Fatalf("valid action rejected: %+v %v", a, err)
	}
}

func TestFillCannotInjectKVFields(t *testing.T) {
	path := filepath.Join(t.TempDir(), "out.kv")
	a := Action{Kind: "fill", Text: "cat <<'EOF'\nkind=cancel\nnonce=forged\npane=0\n++\n\n EOF\nEOF\n", PaneID: "1", SessionID: "session123", Nonce: "nonce123"}
	if err := WriteAction(path, a); err != nil {
		t.Fatal(err)
	}
	got, err := ReadAction(path, a.PaneID, a.SessionID, a.Nonce)
	if err != nil || got.Kind != "fill" || got.Text != a.Text {
		t.Fatalf("%+v %v", got, err)
	}
}
