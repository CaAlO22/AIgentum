package ui

import (
	"strings"
	"testing"

	"aigentum/terminal/internal/config"
)

func TestConfigSubmitBlockReason(t *testing.T) {
	if got := configSubmitBlockReason(nil); got != "" {
		t.Fatalf("nil result should not block: %q", got)
	}
	if got := configSubmitBlockReason(&config.Result{Path: "x.json"}); got != "" {
		t.Fatalf("clean config should not block: %q", got)
	}
	cr := &config.Result{
		Path: `C:\Users\test\config.json`,
		Errors: []config.Issue{
			{Field: "provider.url", Message: "仅允许回环地址"},
			{Field: "version", Message: "不支持"},
			{Field: "theme", Message: "未知主题"},
			{Field: "extra", Message: "多余字段"},
		},
	}
	msg := configSubmitBlockReason(cr)
	for _, want := range []string{"配置存在错误", "provider.url", "回环地址", "theme", `配置文件: C:\Users\test\config.json`, "ag doctor --config"} {
		if !strings.Contains(msg, want) {
			t.Fatalf("block message missing %q: %q", want, msg)
		}
	}
	if strings.Contains(msg, "多余字段") || !strings.Contains(msg, "另有 1 处错误") {
		t.Fatalf("expected truncation to first 3 issues: %q", msg)
	}
}
