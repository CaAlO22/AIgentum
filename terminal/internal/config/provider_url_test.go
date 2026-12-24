package config

import "testing"

func TestNormalizeChatCompletionsURL(t *testing.T) {
	cases := map[string]string{
		"https://api.xiaomimimo.com/v1":                    "https://api.xiaomimimo.com/v1/chat/completions",
		"https://api.xiaomimimo.com/v1/":                   "https://api.xiaomimimo.com/v1/chat/completions",
		" https://api.xiaomimimo.com/v1/chat/completions ": "https://api.xiaomimimo.com/v1/chat/completions",
		"https://api.xiaomimimo.com/v1/chat/completions/":  "https://api.xiaomimimo.com/v1/chat/completions",
		"https://api.example.com":                          "https://api.example.com/v1/chat/completions",
		"https://api.example.com/":                         "https://api.example.com/v1/chat/completions",
		"https://api.example.com/openai/v1":                "https://api.example.com/openai/v1/chat/completions",
		"https://api.example.com/v1?api-version=2025-01":   "https://api.example.com/v1/chat/completions?api-version=2025-01",
		"http://127.0.0.1:1234/v1":                         "http://127.0.0.1:1234/v1/chat/completions",
		"":                                                 "",
		"not-a-url":                                        "not-a-url",
	}
	for in, want := range cases {
		if got := NormalizeChatCompletionsURL(in); got != want {
			t.Errorf("NormalizeChatCompletionsURL(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestUpdateProviderNormalizesBaseURL(t *testing.T) {
	dir := t.TempDir()
	p := dir + "/cfg.json"
	res, err := UpdateProvider(p, ProviderConfig{URL: "http://127.0.0.1:8765/v1", Model: "m1", APIKeyEnv: "MY_K"})
	if err != nil {
		t.Fatalf("UpdateProvider: %v", err)
	}
	if res.Config.Provider.URL != "http://127.0.0.1:8765/v1/chat/completions" {
		t.Fatalf("saved URL = %q", res.Config.Provider.URL)
	}
	got := Load(p).Config.Provider.URL
	if got != "http://127.0.0.1:8765/v1/chat/completions" {
		t.Fatalf("reloaded URL = %q", got)
	}
}
