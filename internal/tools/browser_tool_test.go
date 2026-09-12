package tools

import (
	"testing"

	"aigentum/internal/browser"
)

func TestBrowserToolDisabledWithoutEnable(t *testing.T) {
	d := NewDispatcher(nil)
	if _, err := d.Execute(ToolBrowser, `{"action":"text"}`); err == nil {
		t.Fatal("browser tool must be unavailable without EnableBrowser")
	}
}

func TestBrowserToolArgValidation(t *testing.T) {
	d := NewDispatcher(nil)
	d.EnableBrowser(browser.Options{Headless: true})
	defer d.Close()

	// 全部为参数校验错误（在启动浏览器之前返回）
	cases := []string{
		`{"action":"navigate"}`, // 缺 url
		`{"action":"search"}`,   // 缺 query
		`{"action":"click"}`,    // 缺 selector
		`{"action":"type"}`,     // 缺 selector
		`{"action":"eval"}`,     // 缺 expression
		`{"action":"bogus"}`,    // 未知动作
	}
	for i, c := range cases {
		if _, err := d.Execute(ToolBrowser, c); err == nil {
			t.Fatalf("case %d (%s): expected validation error", i, c)
		}
	}
}

func TestBrowserSafeActions(t *testing.T) {
	for _, a := range []string{"navigate", "search", "text", "close"} {
		if !BrowserSafeActions[a] {
			t.Fatalf("%s should be safe", a)
		}
	}
	for _, a := range []string{"click", "type", "eval"} {
		if BrowserSafeActions[a] {
			t.Fatalf("%s should require approval", a)
		}
	}
}

func TestBrowserNeedsApprovalMatrix(t *testing.T) {
	// temp profile：仅交互动作需审批
	safe := []string{"navigate", "search", "text", "close"}
	for _, a := range safe {
		if BrowserNeedsApproval(a, "") || BrowserNeedsApproval(a, "temp") {
			t.Fatalf("temp/%s should be approval-free", a)
		}
	}
	for _, a := range []string{"click", "type", "eval"} {
		if !BrowserNeedsApproval(a, "temp") {
			t.Fatalf("temp/%s should require approval", a)
		}
	}
	// user profile：携带登录态，除 close 外全部需审批
	for _, a := range []string{"navigate", "search", "text", "click", "type", "eval"} {
		if !BrowserNeedsApproval(a, "user") {
			t.Fatalf("user/%s should require approval", a)
		}
	}
	if BrowserNeedsApproval("close", "user") {
		t.Fatal("user/close should be approval-free")
	}
}

func TestBrowserToolProfileSwitchRequiresConfig(t *testing.T) {
	d := NewDispatcher(nil)
	d.EnableBrowser(browser.Options{Headless: true}) // 未配置 UserDataDir
	defer d.Close()
	if _, err := d.Execute(ToolBrowser, `{"action":"navigate","url":"https://example.com","profile":"user"}`); err == nil {
		t.Fatal("profile=user without user_data_dir config must fail before launching")
	}
}
