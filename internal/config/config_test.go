package config

import (
	"os"
	"path/filepath"
	"testing"
)

func write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

const sampleConfig = `{
  "models": {
    "primary": "p-model",
    "sub": [{"name": "s1", "note": "n1"}, {"name": "s2"}]
  },
  "api": {
    "endpoint": "https://example.test/v1/chat/completions",
    "api_key": "${TEST_AIGENTUM_KEY}"
  }
}`

func TestLoadProjectPriorityAndDefaults(t *testing.T) {
	dir := t.TempDir()
	write(t, filepath.Join(dir, ProjectConfigName), sampleConfig)
	t.Setenv("TEST_AIGENTUM_KEY", "sk-secret")
	t.Setenv(TrustEnvVar, "1") // 项目级配置默认不信任，测试中显式批准

	// 用户级也存在：项目级必须胜出
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	write(t, filepath.Join(home, ".config", "aigentum", "config.json"),
		`{"models":{"primary":"loser"},"api":{"endpoint":"x","api_key":"y"}}`)

	cfg, path, err := Load(dir)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if filepath.Base(path) != ProjectConfigName {
		t.Fatalf("expected project config to win, got %s", path)
	}
	if cfg.Models.Primary != "p-model" {
		t.Fatalf("primary = %q", cfg.Models.Primary)
	}
	if cfg.API.APIKey != "sk-secret" {
		t.Fatalf("env expansion failed: %q", cfg.API.APIKey)
	}
	// 默认值
	if cfg.Models.ContextWindow != DefaultContextWindow {
		t.Fatalf("default context window = %d, want %d", cfg.Models.ContextWindow, DefaultContextWindow)
	}
	if cfg.Fusion.TimeoutSeconds != 600 {
		t.Fatalf("default timeout = %d", cfg.Fusion.TimeoutSeconds)
	}
	if cfg.Fusion.WorktreeBase != ".ai" {
		t.Fatalf("default worktree_base = %q", cfg.Fusion.WorktreeBase)
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}
	names := cfg.SubModelNames()
	if len(names) != 2 || names[0] != "s1" {
		t.Fatalf("SubModelNames = %v", names)
	}
	if _, ok := cfg.FindSubModel("s2"); !ok {
		t.Fatal("FindSubModel(s2) not found")
	}
}

func TestLoadFallbackToUserConfig(t *testing.T) {
	dir := t.TempDir() // 无项目级配置
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	write(t, filepath.Join(home, ".config", "aigentum", "config.json"),
		`{"models":{"primary":"user-model"},"api":{"endpoint":"e","api_key":"k"}}`)

	cfg, _, err := Load(dir)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Models.Primary != "user-model" {
		t.Fatalf("primary = %q", cfg.Models.Primary)
	}
}

func TestLoadMissingConfig(t *testing.T) {
	dir := t.TempDir()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	if _, _, err := Load(dir); err == nil {
		t.Fatal("expected error when no config exists")
	}
}

func TestExpandEnv(t *testing.T) {
	t.Setenv("AIGENTUM_X", "v1")
	if got := ExpandEnv("${AIGENTUM_X}-suffix"); got != "v1-suffix" {
		t.Fatalf("got %q", got)
	}
	if got := ExpandEnv("${UNDEFINED_VAR_XYZ}"); got != "${UNDEFINED_VAR_XYZ}" {
		t.Fatalf("undefined should be preserved, got %q", got)
	}
}

func TestValidateMissingFields(t *testing.T) {
	c := &Config{}
	if err := c.Validate(); err == nil {
		t.Fatal("expected validation error")
	}
}

const subOverrideConfig = `{
  "models": {
    "primary": "p-model",
    "context": 265000,
    "sub": [
      {
        "name": "s1",
        "note": "with overrides",
        "endpoint": "https://sub1.example.test/v1/chat/completions",
        "api_key": "${TEST_SUB_KEY}",
        "context": 128000
      },
      { "name": "s2", "note": "no overrides" }
    ]
  },
  "api": {
    "endpoint": "https://main.example.test/v1/chat/completions",
    "api_key": "main-key"
  }
}`

func TestApplyModelOverrides(t *testing.T) {
	dir := t.TempDir()
	write(t, filepath.Join(dir, ProjectConfigName), subOverrideConfig)
	t.Setenv("TEST_SUB_KEY", "sk-sub-secret")
	// 隔离用户级配置目录，并显式信任本次的项目级配置
	t.Setenv(TrustEnvVar, "1")
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	cfg, _, err := Load(dir)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	// 子模型 api_key 的 ${ENV_VAR} 展开
	if sub, _ := cfg.FindSubModel("s1"); sub.APIKey != "sk-sub-secret" {
		t.Fatalf("sub api_key env expansion failed: %q", sub.APIKey)
	}

	// 子模型 s1：三项独立配置全部生效
	cfg.ApplyModelOverrides("s1")
	if cfg.API.Endpoint != "https://sub1.example.test/v1/chat/completions" {
		t.Fatalf("endpoint override = %q", cfg.API.Endpoint)
	}
	if cfg.API.APIKey != "sk-sub-secret" {
		t.Fatalf("api_key override = %q", cfg.API.APIKey)
	}
	if cfg.Models.ContextWindow != 128000 {
		t.Fatalf("context override = %d", cfg.Models.ContextWindow)
	}
}

func TestApplyModelOverridesFallback(t *testing.T) {
	dir := t.TempDir()
	write(t, filepath.Join(dir, ProjectConfigName), subOverrideConfig)
	t.Setenv("TEST_SUB_KEY", "sk-sub-secret")
	// 隔离用户级配置目录，并显式信任本次的项目级配置
	t.Setenv(TrustEnvVar, "1")
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	cfg, _, err := Load(dir)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	// 子模型 s2 未配置独立值：沿用主配置
	cfg.ApplyModelOverrides("s2")
	if cfg.API.Endpoint != "https://main.example.test/v1/chat/completions" {
		t.Fatalf("s2 endpoint should fall back to main, got %q", cfg.API.Endpoint)
	}
	if cfg.API.APIKey != "main-key" {
		t.Fatalf("s2 api_key should fall back to main, got %q", cfg.API.APIKey)
	}
	if cfg.Models.ContextWindow != 265000 {
		t.Fatalf("s2 context should fall back to models.context, got %d", cfg.Models.ContextWindow)
	}

	// 主模型与空模型名：不覆盖
	cfg.ApplyModelOverrides("p-model")
	cfg.ApplyModelOverrides("")
	if cfg.API.Endpoint != "https://main.example.test/v1/chat/completions" {
		t.Fatalf("primary model must keep main config, got %q", cfg.API.Endpoint)
	}

	// 未知模型：沿用主配置
	cfg.ApplyModelOverrides("not-in-roster")
	if cfg.API.Endpoint != "https://main.example.test/v1/chat/completions" {
		t.Fatalf("unknown model must keep main config, got %q", cfg.API.Endpoint)
	}
}

func TestBrowserDefaults(t *testing.T) {
	var b Browser
	if b.IsHeadless() {
		t.Fatal("headless must default to false (visible window)")
	}
	no := false
	if (Browser{Headless: &no}).IsHeadless() {
		t.Fatal("explicit headless=false should stay false")
	}
	yes := true
	if !(Browser{Headless: &yes}).IsHeadless() {
		t.Fatal("explicit headless=true should be honored")
	}
}
