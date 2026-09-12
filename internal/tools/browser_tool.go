package tools

import (
	"encoding/json"
	"fmt"
	"strings"

	"aigentum/internal/browser"
)

// ToolBrowser 浏览器工具名。
const ToolBrowser = "browser"

// browserDefinition 返回 browser 工具的 Function Calling 定义。
func browserDefinition() RawTool {
	return RawTool{
		Type: "function",
		Function: RawFunction{
			Name: ToolBrowser,
			Description: "Control a local browser (Chrome/Edge) via CDP. Use it for web research " +
				"WITHOUT any paid search API: search with action=search, open pages with navigate, " +
				"read content with text, interact with click/type, or run JS with eval. " +
				"The browser launches lazily on first use and is reused across calls. " +
				"By default a clean temporary browser (profile=\"temp\", no logins) is used; " +
				"pass profile=\"user\" to reuse your real browser profile with login state " +
				"ONLY when a site requires your accounts (requires browser.user_data_dir in config). " +
				"The browser window is visible by default so you can watch what it does.",
			Parameters: map[string]any{
				"type":     "object",
				"required": []string{"action"},
				"properties": map[string]any{
					"action": map[string]any{
						"type": "string",
						"enum": []string{"navigate", "search", "text", "click", "type", "eval", "close"},
					},
					"profile":    map[string]any{"type": "string", "description": `Browser identity: "temp" (default, clean temporary instance) | "user" (your real profile with logins; requires config)`},
					"url":        map[string]any{"type": "string", "description": "URL to open (navigate)"},
					"query":      map[string]any{"type": "string", "description": "Search keywords (search)"},
					"engine":     map[string]any{"type": "string", "description": `Search engine: "bing" (default) | "duckduckgo" | "google"`},
					"selector":   map[string]any{"type": "string", "description": "CSS selector (click/type)"},
					"text":       map[string]any{"type": "string", "description": "Text to input (type)"},
					"submit":     map[string]any{"type": "boolean", "description": "Press Enter after typing (type)"},
					"expression": map[string]any{"type": "string", "description": "JavaScript expression to evaluate (eval)"},
				},
			},
		},
	}
}

// BrowserSafeActions 无副作用的 browser 动作（temp profile 下免审批）。
var BrowserSafeActions = map[string]bool{
	"navigate": true, "search": true, "text": true, "close": true,
}

// BrowserNeedsApproval 判定一次 browser 调用是否需要用户审批：
// temp profile 下仅交互动作（click/type/eval）需要；
// user profile 携带登录态，任何动作（含 close 之外的读取）都需审批。
func BrowserNeedsApproval(action, profile string) bool {
	if profile == browser.ProfileUser {
		return action != "close"
	}
	return !BrowserSafeActions[action]
}

// EnableBrowser 启用浏览器工具（仅主代理）。opts 来自配置。
func (d *Dispatcher) EnableBrowser(opts browser.Options) {
	d.browserOpts = &opts
}

// BrowserEnabled 报告浏览器工具是否可用。
func (d *Dispatcher) BrowserEnabled() bool { return d.browserOpts != nil }

// Close 释放分发器持有的资源（浏览器进程等）。
func (d *Dispatcher) Close() {
	if d.browserMgr != nil {
		d.browserMgr.Close()
		d.browserMgr = nil
	}
}

// browserAction 执行 browser 工具。
func (d *Dispatcher) browserAction(argsJSON string) (string, error) {
	if d.browserOpts == nil {
		return "", fmt.Errorf("browser tool is not available in this agent mode")
	}
	var args struct {
		Action     string `json:"action"`
		Profile    string `json:"profile"`
		URL        string `json:"url"`
		Query      string `json:"query"`
		Engine     string `json:"engine"`
		Selector   string `json:"selector"`
		Text       string `json:"text"`
		Submit     bool   `json:"submit"`
		Expression string `json:"expression"`
	}
	if err := json.Unmarshal([]byte(argsJSON), &args); err != nil {
		return "", fmt.Errorf("invalid browser arguments JSON: %v", err)
	}

	if args.Action == "close" {
		d.Close()
		return "OK: browser closed", nil
	}
	if d.browserMgr == nil {
		d.browserMgr = browser.NewManager(*d.browserOpts)
	}
	if err := d.browserMgr.SwitchProfile(args.Profile); err != nil {
		return "", err
	}

	var out string
	var err error
	switch args.Action {
	case "navigate":
		out, err = d.browserMgr.Navigate(args.URL)
	case "search":
		out, err = d.browserMgr.Search(args.Query, args.Engine)
	case "text":
		out, err = d.browserMgr.Text()
	case "click":
		out, err = d.browserMgr.Click(args.Selector)
	case "type":
		out, err = d.browserMgr.Type(args.Selector, args.Text, args.Submit)
	case "eval":
		out, err = d.browserMgr.Eval(args.Expression)
	default:
		return "", fmt.Errorf("browser: unknown action %q (navigate|search|text|click|type|eval|close)", args.Action)
	}
	if err != nil {
		if strings.Contains(err.Error(), "websocket") || strings.Contains(err.Error(), "cdp") {
			d.Close() // 连接级错误：重置浏览器，下次调用重启
		}
		return "", err
	}
	return truncate(out), nil
}
