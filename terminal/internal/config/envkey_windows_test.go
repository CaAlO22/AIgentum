//go:build windows

package config

import "testing"

func TestLookupPersistentEnvReadsUserTemp(t *testing.T) {
	// TEMP is a standard per-user environment variable on Windows; verify we can read
	// it from HKCU\Environment without printing the value itself.
	v, src, ok := lookupPersistentEnv("TEMP")
	if !ok || v == "" {
		t.Fatalf("expected user persistent TEMP to be readable, ok=%v src=%q", ok, src)
	}
	if src != "用户环境变量" {
		t.Fatalf("expected 用户环境变量 source, got %q", src)
	}
	// Simulate a process that does NOT have TEMP in its current environment block:
	val, _, ok := lookupEnvKeyWith("TEMP", func(string) (string, bool) { return "", false }, lookupPersistentEnv)
	if !ok || val != v {
		t.Fatal("process-missing fallback to HKCU user environment did not return persistent value")
	}
}
