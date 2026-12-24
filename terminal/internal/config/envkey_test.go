package config

import (
	"strings"
	"testing"
)

func TestNormalizeEnvVarName(t *testing.T) {
	cases := []struct {
		in      string
		want    string
		wantErr bool
	}{
		{in: "DEEPSEEK_API_KEY", want: "DEEPSEEK_API_KEY"},
		{in: "  $ARK_API_KEY  ", want: "ARK_API_KEY"},
		{in: "${OPENAI_API_KEY}", want: "OPENAI_API_KEY"},
		{in: "%USER_LLM_KEY%", want: "USER_LLM_KEY"},
		{in: "none", want: ""},
		{in: "NONE", want: ""},
		{in: "-", want: ""},
		{in: "   ", want: ""},
		{in: "9bad_key", wantErr: true},
		{in: "bad-key", wantErr: true},
		{in: "${", wantErr: true},
	}
	for _, tc := range cases {
		got, err := NormalizeEnvVarName(tc.in)
		if tc.wantErr && err == nil {
			t.Errorf("NormalizeEnvVarName(%q) expected error, got %q", tc.in, got)
		}
		if !tc.wantErr && err != nil {
			t.Errorf("NormalizeEnvVarName(%q) unexpected error: %v", tc.in, err)
		}
		if !tc.wantErr && got != tc.want {
			t.Errorf("NormalizeEnvVarName(%q) = %q want %q", tc.in, got, tc.want)
		}
	}
}

func TestLookupEnvKeyPriorityAndFallback(t *testing.T) {
	proc := map[string]string{"PROC_KEY": "proc-val", "BOTH_KEY": "proc-wins", "EMPTY_KEY": ""}
	persist := map[string]string{"BOTH_KEY": "user-loses", "USER_ONLY_KEY": "user-wins", "EMPTY_KEY": "user-fills-empty"}
	procLookup := func(k string) (string, bool) { v, ok := proc[k]; return v, ok }
	persistLookup := func(k string) (string, string, bool) {
		v, ok := persist[k]
		if !ok {
			return "", "", false
		}
		return v, "用户环境变量", true
	}

	if v, src, ok := lookupEnvKeyWith("PROC_KEY", procLookup, persistLookup); !ok || v != "proc-val" || src != "当前进程环境" {
		t.Fatalf("PROC_KEY unexpected: %v %q %v", ok, src, v != "")
	}
	if v, src, ok := lookupEnvKeyWith("BOTH_KEY", procLookup, persistLookup); !ok || v != "proc-wins" || src != "当前进程环境" {
		t.Fatalf("process env must win: v=%q src=%q ok=%v", v, src, ok)
	}
	if v, src, ok := lookupEnvKeyWith("USER_ONLY_KEY", procLookup, persistLookup); !ok || v != "user-wins" || src != "用户环境变量" {
		t.Fatalf("persistent fallback failed: v=%q src=%q ok=%v", v, src, ok)
	}
	if v, _, ok := lookupEnvKeyWith("EMPTY_KEY", procLookup, persistLookup); !ok || v != "user-fills-empty" {
		t.Fatalf("empty process env should fall back to persistent non-empty")
	}
	if _, _, ok := lookupEnvKeyWith("MISSING_KEY", procLookup, persistLookup); ok {
		t.Fatal("missing key should return ok=false")
	}
}

func TestBuildKeyEnvCandidates(t *testing.T) {
	proc := map[string]bool{"ZETA_TOKEN": true, "MY_CUSTOM_CRED": true}
	user := map[string]bool{"alpha_api_key": true, "ZETA_TOKEN": true, "unset_api_key": false}
	machine := map[string]bool{"sys_key_one": true}
	cands := buildKeyEnvCandidates(proc, user, machine, []string{"MY_CUSTOM_CRED"})

	names := map[string]EnvKeyCandidate{}
	for _, c := range cands {
		names[c.Name] = c
	}
	if _, ok := names["PATH"]; ok {
		t.Fatal("PATH should not be in candidates")
	}
	if c, ok := names["MY_CUSTOM_CRED"]; !ok || !c.IsSet {
		t.Fatalf("extra custom name missing or not set: %+v", cands)
	}
	if c, ok := names["alpha_api_key"]; !ok || !c.IsSet || c.Source != "用户环境变量" {
		t.Fatalf("alpha_api_key candidate wrong: %+v", c)
	}
	// Set ones come before unset ones; names de-duplicated case-insensitively.
	seen := map[string]bool{}
	lastSet := true
	for _, c := range cands {
		key := strings.ToLower(c.Name)
		if seen[key] {
			t.Fatalf("duplicate candidate %q", c.Name)
		}
		seen[key] = true
		if !lastSet && c.IsSet {
			t.Fatal("set candidates should be sorted before unset ones")
		}
		lastSet = c.IsSet
	}
	if len(cands) == 0 || cands[len(cands)-1].IsSet {
		t.Fatalf("expected non-empty candidates ending with unset item, got %+v", cands)
	}
}
