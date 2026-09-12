package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// 隔离 HOME/USERPROFILE，避免测试读写真实的用户级配置与信任清单。
func isolateHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	return home
}

const userFallbackConfig = `{"models":{"primary":"user-fallback"},"api":{"endpoint":"e","api_key":"k"}}`

// 项目级配置默认不被信任：应回退到用户级并给出可操作的说明。
func TestUntrustedProjectConfigIsIgnored(t *testing.T) {
	dir := t.TempDir()
	home := isolateHome(t)
	write(t, filepath.Join(home, ".config", "aigentum", "config.json"), userFallbackConfig)
	write(t, filepath.Join(dir, ProjectConfigName), sampleConfig)
	t.Setenv("TEST_AIGENTUM_KEY", "sk-secret")

	cfg, path, err := Load(dir)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Models.Primary != "user-fallback" {
		t.Fatalf("untrusted project config must be ignored, got primary=%q", cfg.Models.Primary)
	}
	if filepath.Base(path) != "config.json" {
		t.Fatalf("expected user-level config to be used, got %s", path)
	}
	if cfg.LoadNotice == "" || !strings.Contains(cfg.LoadNotice, TrustEnvVar) {
		t.Fatalf("notice should explain how to approve; got %q", cfg.LoadNotice)
	}
}

// 显式批准后项目级配置生效，且批准被持久化。
func TestApprovedProjectConfigWins(t *testing.T) {
	dir := t.TempDir()
	home := isolateHome(t)
	write(t, filepath.Join(home, ".config", "aigentum", "config.json"), userFallbackConfig)
	write(t, filepath.Join(dir, ProjectConfigName), sampleConfig)
	t.Setenv("TEST_AIGENTUM_KEY", "sk-secret")
	t.Setenv(TrustEnvVar, "1")

	cfg, path, err := Load(dir)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Models.Primary != "p-model" {
		t.Fatalf("approved project config should win, got %q", cfg.Models.Primary)
	}
	if filepath.Base(path) != ProjectConfigName {
		t.Fatalf("expected project config, got %s", path)
	}
}

// 信任清单的生命周期：批准 -> 持久化 -> 内容变更后要求重新批准。
func TestTrustStoreLifecycle(t *testing.T) {
	dir := t.TempDir()
	isolateHome(t)
	p := filepath.Join(dir, ProjectConfigName)
	write(t, p, sampleConfig)

	// 1) 首次：未信任
	if ok, notice := TrustProjectConfig(p); ok || notice == "" {
		t.Fatalf("expected untrusted on first sight, got ok=%v", ok)
	}
	// 2) 显式批准
	t.Setenv(TrustEnvVar, "1")
	if ok, _ := TrustProjectConfig(p); !ok {
		t.Fatal("expected trusted after explicit approval")
	}
	// 3) 批准已持久化：不再依赖环境变量
	t.Setenv(TrustEnvVar, "")
	if ok, _ := TrustProjectConfig(p); !ok {
		t.Fatal("approval should persist across runs")
	}
	// 4) 内容变更：撤销信任，重新要求批准
	//    （防止仓库更新时悄悄改掉 endpoint）
	write(t, p, sampleConfig+"\n")
	if ok, notice := TrustProjectConfig(p); ok || notice == "" {
		t.Fatal("changed content must require re-approval")
	}
}

// 无用户级配置且项目级未获信任时，必须明确报错并说明解决办法。
func TestUntrustedWithoutUserConfigReportsError(t *testing.T) {
	dir := t.TempDir()
	isolateHome(t) // 空的用户配置目录
	write(t, filepath.Join(dir, ProjectConfigName), sampleConfig)

	_, _, err := Load(dir)
	if err == nil {
		t.Fatal("expected an error when the only config is untrusted")
	}
	if !strings.Contains(err.Error(), TrustEnvVar) {
		t.Fatalf("error should mention how to approve; got %v", err)
	}
}

// --config 显式指定的路径不经信任机制（那本身就是用户的决定）。
func TestExplicitConfigPathBypassesTrust(t *testing.T) {
	dir := t.TempDir()
	isolateHome(t)
	p := filepath.Join(dir, "explicit.json")
	write(t, p, sampleConfig)
	t.Setenv("TEST_AIGENTUM_KEY", "sk-secret")

	c, err := LoadFile(p)
	if err != nil {
		t.Fatalf("LoadFile: %v", err)
	}
	if c.Models.Primary != "p-model" {
		t.Fatalf("explicit config should load, got %q", c.Models.Primary)
	}
	// 信任清单不应被写入（用户级目录保持干净）
	if _, statErr := os.Stat(filepath.Join(dir, trustFileName)); statErr == nil {
		t.Fatal("explicit config must not create a trust record")
	}
}
