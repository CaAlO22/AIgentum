package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestUpdateProviderPreservesOtherSectionsAndValidates(t *testing.T) {
	home := t.TempDir()
	t.Setenv("APPDATA", filepath.Join(home, "AppData", "Roaming"))
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "xdg"))
	t.Setenv("AIGENTUM_TERMINAL_HOME", filepath.Join(home, "cfg"))

	dir := t.TempDir()
	p := filepath.Join(dir, "config.json")
	seed := `{"version":1,"appearance":{"scheme":"light","font_size":15},"skills":{"roots":["` +
		strings.ReplaceAll(filepath.ToSlash(dir), `\`, `\\`) + `/skills"],"auto":false},"provider":{"url":"http://127.0.0.1:1111/v1/chat/completions","model":"old-m","api_key_env":"OLD_KEY"}}`
	if err := os.WriteFile(p, []byte(seed), 0o600); err != nil {
		t.Fatal(err)
	}

	res, err := UpdateProvider(p, ProviderConfig{URL: "http://127.0.0.1:8000/v1/chat/completions", Model: "new-model", APIKeyEnv: "MY_TERM_KEY"})
	if err != nil || res == nil || !res.Enabled() {
		t.Fatalf("UpdateProvider valid failed: res=%+v err=%v", res, err)
	}
	if res.Config.Provider.Model != "new-model" || res.Config.Provider.APIKeyEnv != "MY_TERM_KEY" {
		t.Fatalf("provider not updated: %+v", res.Config.Provider)
	}
	if res.Config.Appearance.Scheme != "light" || res.Config.Appearance.FontSize != 15 || res.Config.Skills.Auto || len(res.Config.Skills.Roots) != 1 {
		t.Fatalf("non-provider sections lost: %+v", res.Config)
	}
	raw, _ := os.ReadFile(p)
	if strings.Contains(string(raw), "sk-real-") {
		t.Fatal("plaintext key must never be stored")
	}

	// Non-HTTPS remote URL must be rejected and original file left untouched.
	before, _ := os.ReadFile(p)
	if _, err := UpdateProvider(p, ProviderConfig{URL: "http://example.com/v1/chat/completions", Model: "m", APIKeyEnv: "K"}); err == nil {
		t.Fatal("expected non-https non-loopback URL rejection")
	}
	after, _ := os.ReadFile(p)
	if string(before) != string(after) {
		t.Fatal("rejected update modified config file")
	}

	// URL without model must be rejected.
	if _, err := UpdateProvider(p, ProviderConfig{URL: "http://127.0.0.1:9000/v1/chat/completions", Model: ""}); err == nil {
		t.Fatal("expected URL without model rejection")
	}
	// Missing default config file gets created cleanly via default path when explicitPath is empty.
	res2, err := UpdateProvider("", ProviderConfig{URL: "http://127.0.0.1:1234/v1/chat/completions", Model: "local", APIKeyEnv: ""})
	if err != nil || !res2.Enabled() || res2.Path != filepath.Join(os.Getenv("AIGENTUM_TERMINAL_HOME"), "config.json") {
		t.Fatalf("default path update failed: res=%+v err=%v", res2, err)
	}
}
