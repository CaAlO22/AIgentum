package config

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func writeTempConfig(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(p, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestDefaultsWithoutFile(t *testing.T) {
	t.Setenv("AIGENTUM_TERMINAL_HOME", t.TempDir())
	r := Load("")
	if r.Exists || len(r.Errors) != 0 || len(r.Warnings) != 0 {
		t.Fatalf("unexpected result: %+v", r)
	}
	if r.Enabled() || !r.Config.Skills.Auto || len(r.Config.Skills.Roots) != 4 {
		t.Fatalf("unexpected defaults: %+v", r.Config)
	}
	if r.Config.Limits.MaxCommands != 3 || r.Config.Limits.MaxRequests != 6 {
		t.Fatalf("limits: %+v", r.Config.Limits)
	}
}

func TestExampleConfigFixture(t *testing.T) {
	r := Load(filepath.Join("..", "..", "..", "docs", "terminal", "examples", "config.json"))
	if !r.Exists {
		t.Fatalf("example missing: %+v", r.Errors)
	}
	if len(r.Errors) != 0 {
		t.Fatalf("example errors: %+v", r.Errors)
	}
	if r.Enabled() {
		t.Fatal("example.invalid must be disabled")
	}
}

func TestInvalidFieldsAndProviderSafety(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "cfg.json")
	os.WriteFile(p, []byte(`{"version":1,"appearance":{"font_size":-3,"colors":{"accent":"blue","background":"#112233"}},"provider":{"url":"http://public.example.com/v1/chat/completions","model":"m"},"skills":{"roots":[],"auto":false},"limits":{"max_commands":0,"max_requests":4}}`), 0600)
	r := Load(p)
	if len(r.Errors) == 0 {
		t.Fatal("expected insecure http provider error")
	}
	if r.Enabled() {
		t.Fatal("insecure provider must be disabled")
	}
	if r.Config.Appearance.Colors.Accent != "" || r.Config.Appearance.Colors.Background != "#112233" {
		t.Fatalf("colors: %+v", r.Config.Appearance.Colors)
	}
	if r.Config.Appearance.FontSize != 12 || r.Config.Limits.MaxCommands != 3 || r.Config.Limits.MaxRequests != 4 {
		t.Fatalf("fallback: %+v", r.Config)
	}
	if r.Config.Skills.Roots == nil || len(r.Config.Skills.Roots) != 0 || r.Config.Skills.Auto {
		t.Fatalf("skills override: %+v", r.Config.Skills)
	}

	p2 := writeTempConfig(t, `{"version":1,"provider":{"url":"http://127.0.0.1:1234/v1/chat/completions","model":"local","api_key_env":""}}`)
	r2 := Load(p2)
	if len(r2.Errors) != 0 || !r2.Enabled() || r2.Config.Provider.APIKeyEnv != "" {
		t.Fatalf("loopback http should be enabled without key: %+v", r2)
	}
}

func TestPathPrecedenceAndRelativePaths(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	if runtime.GOOS == "windows" {
		t.Setenv("USERPROFILE", home)
	}
	appHome := filepath.Join(home, "apphome")
	t.Setenv("AIGENTUM_TERMINAL_HOME", appHome)
	os.MkdirAll(appHome, 0700)
	os.WriteFile(filepath.Join(appHome, "config.json"), []byte(`{"version":1,"skills":{"roots":["./sk"]}}`), 0600)
	r := Load("")
	want := filepath.Join(appHome, "sk")
	if len(r.Config.Skills.Roots) != 1 || r.Config.Skills.Roots[0] != want {
		t.Fatalf("relative root: %+v want %s", r.Config.Skills.Roots, want)
	}
	custom := writeTempConfig(t, `{"version":2}`)
	r2 := Load(custom)
	if !r2.Explicit || len(r2.Errors) == 0 {
		t.Fatalf("explicit version error expected: %+v", r2)
	}
}
