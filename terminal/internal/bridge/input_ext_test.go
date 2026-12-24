package bridge

import (
	"path/filepath"
	"testing"

	"aigentum/terminal/internal/skills"
)

func TestExtensionModeSkillPrefixAndModelCommand(t *testing.T) {
	skDir := filepath.Join(t.TempDir(), "skills")
	copyFixtureSkills(t, skDir)
	ix := skills.NewIndex([]string{skDir})
	ix.Refresh()

	// Bare / only enters extension mode, not skill matching.
	s := NewInputState("")
	s.TypeText("：/", ix)
	if s.Mode != "ext" || !s.PopupOpen || s.Query != "" {
		t.Fatalf("expected ext mode after ：/, got %+v", s)
	}
	m := s.ExtMatches()
	if len(m) != 2 || m[0].ID != "skill" || m[1].ID != "model" {
		t.Fatalf("expected 2 ext items skill/model, got %+v", m)
	}
	if s.Enter(ix) || s.Submitted || s.Mode != "pick" {
		t.Fatalf("enter on /skill- ext item should complete to /skill- and open skill pick, got %+v", s)
	}
	if s.Mode != "pick" || s.Body != "/skill-" || s.Query != "" {
		t.Fatalf("expected pick mode after entering /skill-, got %+v", s)
	}
	s.TypeText("bfo", ix)
	if s.Query != "bfo" || len(s.MatchIDs) != 1 {
		t.Fatalf("expected bfo to match 1 skill, got %+v", s)
	}
	s.Escape()
	s.Escape()
	if s.Mode != "shell" {
		t.Fatalf("double esc should exit to shell, got %+v", s)
	}

	// Bare / plus non-prefix text never submits unknown slash input.
	u := NewInputState("")
	u.TypeText("：/zzz", ix)
	if u.Mode != "ext" || u.Enter(ix) || u.Submitted || u.ModelConfig {
		t.Fatalf("unknown extension must not submit: %+v", u)
	}

	// /model alone requests interactive model config and never model HTTP chat.
	mc := NewInputState("")
	mc.TypeText("：/model", ix)
	if mc.Mode != "ext" || !mc.Enter(ix) || !mc.Submitted || !mc.ModelConfig || mc.ModelConfigArgs != "" {
		t.Fatalf("/model should request interactive model config: %+v", mc)
	}

	// /model inline args preserved verbatim after /model prefix.
	mi := NewInputState("")
	mi.TypeText("：/model http://127.0.0.1:8000/v1/chat/completions local-model none", ix)
	if mi.Mode != "ext" || !mi.Enter(ix) || !mi.ModelConfig {
		t.Fatalf("inline /model should request model config: %+v", mi)
	}
	want := "http://127.0.0.1:8000/v1/chat/completions local-model none"
	if mi.ModelConfigArgs != want {
		t.Fatalf("inline args = %q want %q", mi.ModelConfigArgs, want)
	}

	// Partial /m filters ext menu to model and Enter opens config.
	pm := NewInputState("")
	pm.TypeText("：/m", ix)
	if pm.Mode != "ext" || len(pm.ExtMatches()) != 1 || pm.ExtMatches()[0].ID != "model" {
		t.Fatalf("/m should narrow to model ext item: %+v %+v", pm, pm.ExtMatches())
	}
	if !pm.Enter(ix) || !pm.ModelConfig {
		t.Fatalf("enter on narrowed model item should request config")
	}

	// Manual exact /skill-<name> args past first space resolves ChosenSkillID.
	ms := NewInputState("")
	ms.TypeText("：/skill-brief-output 帮我总结", ix)
	if ms.Mode != "ask" || ms.ChosenSkillID == "" || ms.PopupOpen {
		t.Fatalf("manual exact /skill-<name> args should bind skill in ask mode: %+v", ms)
	}
}
