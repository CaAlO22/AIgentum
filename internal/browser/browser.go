package browser

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"aigentum/internal/proctree"
)

// Options 浏览器配置（来自 .aigentum.json 的 browser 段）。
type Options struct {
	Executable   string // 浏览器可执行文件路径（空则自动探测；环境变量 AIGENTUM_BROWSER 优先）
	Headless     bool   // 无头模式（false 时显示窗口，便于用户检查）
	UserDataDir  string // 用户浏览器 profile 目录（profile="user" 时使用，带登录态）
	SearchEngine string // search 动作默认引擎：bing | duckduckgo | google
}

// Profile 浏览器身份：临时干净实例或用户真实 profile。
const (
	ProfileTemp = "temp" // 临时 user-data-dir，干净无登录态，退出即删
	ProfileUser = "user" // 使用配置的 user_data_dir，带用户登录态
)

// Manager 管理浏览器进程与 CDP 会话：惰性启动，跨工具调用复用。
type Manager struct {
	opts Options

	mu      sync.Mutex
	cmd     *exec.Cmd
	cdp     *cdpClient
	userDir string
	ownDir  bool   // userDir 是否为临时自建目录（仅此时 Close 才删除）
	profile string // 当前运行的 profile
}

// NewManager 创建管理器（不启动浏览器）。
func NewManager(opts Options) *Manager {
	if opts.SearchEngine == "" {
		opts.SearchEngine = "bing"
	}
	return &Manager{opts: opts, profile: ProfileTemp}
}

// SwitchProfile 切换浏览器身份。与当前不同时关闭旧实例，
// 下次调用动作时以新身份重启。
func (m *Manager) SwitchProfile(profile string) error {
	if profile == "" {
		profile = ProfileTemp
	}
	if profile != ProfileTemp && profile != ProfileUser {
		return fmt.Errorf("browser: unknown profile %q (temp|user)", profile)
	}
	if profile == ProfileUser && m.opts.UserDataDir == "" {
		return fmt.Errorf("browser: profile \"user\" requires browser.user_data_dir in .aigentum.json " +
			"(point it at your browser profile directory to reuse your login state)")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if profile != m.profile {
		m.closeLocked()
		m.profile = profile
	}
	return nil
}

// Close 关闭 CDP 会话并终止浏览器进程。临时目录会被删除；用户 profile 目录保留。
func (m *Manager) Close() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.closeLocked()
}

func (m *Manager) closeLocked() {
	if m.cdp != nil {
		m.cdp.close()
		m.cdp = nil
	}
	if m.cmd != nil && m.cmd.Process != nil {
		// 必须杀整棵进程树：Chrome 的 renderer / gpu / utility 子进程会
		// 继续持有 user-data-dir 里的文件句柄，只杀顶层进程会让随后的
		// RemoveAll 在 Windows 上卡住（表现为测试挂起）。
		_ = proctree.KillTree(m.cmd.Process.Pid)
		_, _ = m.cmd.Process.Wait()
		m.cmd = nil
	}
	if m.userDir != "" && m.ownDir {
		_ = os.RemoveAll(m.userDir)
	}
	m.userDir = ""
	m.ownDir = false
}

// ---- 动作 ----

// Navigate 打开 URL（缺省补 https://）并等待加载完成。
func (m *Manager) Navigate(rawURL string) (string, error) {
	rawURL = strings.TrimSpace(rawURL)
	if rawURL == "" {
		return "", fmt.Errorf("browser: url is required")
	}
	if !strings.Contains(rawURL, "://") {
		rawURL = "https://" + rawURL
	}
	if err := m.ensure(); err != nil {
		return "", err
	}
	if _, err := m.cdp.call("Page.navigate", map[string]any{"url": rawURL}); err != nil {
		return "", err
	}
	if err := m.waitReady(); err != nil {
		return "", err
	}
	return m.Text()
}

// Search 用公开搜索页查询（无需 API key），返回结果页文本。
func (m *Manager) Search(query, engineName string) (string, error) {
	query = strings.TrimSpace(query)
	if query == "" {
		return "", fmt.Errorf("browser: query is required")
	}
	if engineName == "" {
		engineName = m.opts.SearchEngine
	}
	var searchURL string
	switch strings.ToLower(engineName) {
	case "duckduckgo", "ddg":
		searchURL = "https://html.duckduckgo.com/html/?q=" + url.QueryEscape(query)
	case "google":
		searchURL = "https://www.google.com/search?q=" + url.QueryEscape(query)
	default: // bing
		searchURL = "https://www.bing.com/search?q=" + url.QueryEscape(query)
	}
	return m.Navigate(searchURL)
}

// Text 提取当前页面的标题、URL、正文文本与前 50 条链接。
func (m *Manager) Text() (string, error) {
	if err := m.ensure(); err != nil {
		return "", err
	}
	const expr = `JSON.stringify({
  title: document.title,
  url: location.href,
  text: (document.body ? document.body.innerText : "").slice(0, 20000),
  links: Array.from(document.querySelectorAll("a[href]"))
    .map(a => ({text: (a.innerText || "").trim().slice(0, 80), href: a.href}))
    .filter(l => l.text && l.href.startsWith("http"))
    .slice(0, 50)
})`
	out, err := m.evalString(expr)
	if err != nil {
		return "", err
	}
	var page struct {
		Title string `json:"title"`
		URL   string `json:"url"`
		Text  string `json:"text"`
		Links []struct {
			Text string `json:"text"`
			Href string `json:"href"`
		} `json:"links"`
	}
	if err := json.Unmarshal([]byte(out), &page); err != nil {
		return "", fmt.Errorf("browser: parse page text: %w", err)
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, "title: %s\nurl: %s\n--- text ---\n%s", page.Title, page.URL, page.Text)
	if len(page.Links) > 0 {
		sb.WriteString("\n--- links ---\n")
		for _, l := range page.Links {
			fmt.Fprintf(&sb, "- %s: %s\n", l.Text, l.Href)
		}
	}
	return strings.TrimRight(sb.String(), "\n"), nil
}

// Click 点击匹配 CSS 选择器的第一个元素。
func (m *Manager) Click(selector string) (string, error) {
	if strings.TrimSpace(selector) == "" {
		return "", fmt.Errorf("browser: selector is required")
	}
	if err := m.ensure(); err != nil {
		return "", err
	}
	sel, _ := json.Marshal(selector)
	expr := fmt.Sprintf(`(() => {
  const el = document.querySelector(%s);
  if (!el) return "ERROR: no element matches selector %s";
  el.scrollIntoView({block: "center"});
  el.click();
  return "OK: clicked " + (el.innerText || el.tagName).trim().slice(0, 80);
})()`, sel, sel)
	return m.evalString(expr)
}

// Type 聚焦匹配元素、清空后用 Input.insertText 输入文本；submit 为 true 时追加回车。
func (m *Manager) Type(selector, text string, submit bool) (string, error) {
	if strings.TrimSpace(selector) == "" {
		return "", fmt.Errorf("browser: selector is required")
	}
	if err := m.ensure(); err != nil {
		return "", err
	}
	sel, _ := json.Marshal(selector)
	focus := fmt.Sprintf(`(() => {
  const el = document.querySelector(%s);
  if (!el) return "ERROR: no element matches selector %s";
  el.focus();
  if ("value" in el) el.value = "";
  return "OK";
})()`, sel, sel)
	if out, err := m.evalString(focus); err != nil {
		return "", err
	} else if strings.HasPrefix(out, "ERROR") {
		return "", fmt.Errorf("browser: %s", out)
	}
	if text != "" {
		if _, err := m.cdp.call("Input.insertText", map[string]any{"text": text}); err != nil {
			return "", err
		}
	}
	if submit {
		for _, typ := range []string{"rawKeyDown", "keyUp"} {
			if _, err := m.cdp.call("Input.dispatchKeyEvent", map[string]any{
				"type": typ, "key": "Enter", "code": "Enter",
				"windowsVirtualKeyCode": 13, "text": "\r",
			}); err != nil {
				return "", err
			}
		}
		time.Sleep(500 * time.Millisecond) // 等待表单提交/跳转
		_ = m.waitReady()
	}
	return fmt.Sprintf("OK: typed %d chars into %s", len(text), selector), nil
}

// Eval 在当前页面执行任意 JS 表达式（returnByValue）。
func (m *Manager) Eval(expression string) (string, error) {
	if strings.TrimSpace(expression) == "" {
		return "", fmt.Errorf("browser: expression is required")
	}
	if err := m.ensure(); err != nil {
		return "", err
	}
	return m.evalString(expression)
}

// ---- 内部 ----

// evalString 执行 JS 并把返回值转成字符串（对象则 JSON 化）。
func (m *Manager) evalString(expression string) (string, error) {
	res, err := m.cdp.call("Runtime.evaluate", map[string]any{
		"expression":    expression,
		"returnByValue": true,
		"awaitPromise":  true,
	})
	if err != nil {
		return "", err
	}
	var out struct {
		Result struct {
			Type  string          `json:"type"`
			Value json.RawMessage `json:"value"`
		} `json:"result"`
		ExceptionDetails *struct {
			Text string `json:"text"`
		} `json:"exceptionDetails"`
	}
	if err := json.Unmarshal(res, &out); err != nil {
		return "", fmt.Errorf("browser: decode eval result: %w", err)
	}
	if out.ExceptionDetails != nil {
		return "", fmt.Errorf("browser: js exception: %s", out.ExceptionDetails.Text)
	}
	var s string
	if err := json.Unmarshal(out.Result.Value, &s); err == nil {
		return s, nil
	}
	if len(out.Result.Value) == 0 || string(out.Result.Value) == "null" {
		return "(no value)", nil
	}
	return string(out.Result.Value), nil
}

// waitReady 轮询 document.readyState 直至 complete（最长 15s）。
func (m *Manager) waitReady() error {
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		out, err := m.evalString("document.readyState")
		if err == nil && (out == "complete" || out == "interactive") {
			return nil
		}
		time.Sleep(200 * time.Millisecond)
	}
	return fmt.Errorf("browser: page load timed out")
}

// ensure 惰性启动浏览器并建立 CDP 会话。
func (m *Manager) ensure() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.cdp != nil {
		if err, ok := m.cdp.readErr.Load().(error); ok && err != nil {
			m.closeLocked() // 连接已断：重启
		} else {
			return nil
		}
	}

	exe, err := findExecutable(m.opts.Executable)
	if err != nil {
		return err
	}

	// 按 profile 选择 user-data-dir：temp 用临时目录（自建自删），
	// user 用配置的 profile 目录（带登录态，保留不删）。
	var userDir string
	ownDir := false
	if m.profile == ProfileUser {
		userDir = m.opts.UserDataDir
		if st, err := os.Stat(userDir); err != nil || !st.IsDir() {
			return fmt.Errorf("browser: user_data_dir %q is not an existing directory", userDir)
		}
	} else {
		userDir, err = os.MkdirTemp("", "aigentum-browser-*")
		if err != nil {
			return err
		}
		ownDir = true
	}

	args := []string{
		"--remote-debugging-port=0",
		"--user-data-dir=" + userDir,
		"--no-first-run",
		"--no-default-browser-check",
		"--disable-background-networking",
	}
	if m.opts.Headless {
		args = append(args, "--headless=new")
	}
	args = append(args, "about:blank")

	cmd := exec.Command(exe, args...)
	if err := cmd.Start(); err != nil {
		if ownDir {
			os.RemoveAll(userDir)
		}
		return fmt.Errorf("browser: launch %s: %w", exe, err)
	}
	m.cmd = cmd
	m.userDir = userDir
	m.ownDir = ownDir

	port, err := m.waitPort(userDir, 10*time.Second)
	if err != nil {
		m.closeLocked()
		if m.profile == ProfileUser {
			return fmt.Errorf("%w (profile %q may already be in use by a running browser; "+
				"close the browser using it, or point user_data_dir at a dedicated profile copy)", err, userDir)
		}
		return err
	}
	wsURL, err := pageTargetWS(port)
	if err != nil {
		m.closeLocked()
		return err
	}
	cdp, err := dialCDP(wsURL)
	if err != nil {
		m.closeLocked()
		return fmt.Errorf("browser: connect %s: %w", wsURL, err)
	}
	m.cdp = cdp
	if _, err := cdp.call("Page.enable", nil); err != nil {
		m.closeLocked()
		return err
	}
	if _, err := cdp.call("Runtime.enable", nil); err != nil {
		m.closeLocked()
		return err
	}
	return nil
}

// waitPort 轮询 userDir 下的 DevToolsActivePort 文件（首行为端口）。
func (m *Manager) waitPort(userDir string, timeout time.Duration) (string, error) {
	path := filepath.Join(userDir, "DevToolsActivePort")
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if m.cmd.ProcessState != nil && m.cmd.ProcessState.Exited() {
			return "", fmt.Errorf("browser: process exited before opening debug port")
		}
		if data, err := os.ReadFile(path); err == nil {
			if first, _, _ := strings.Cut(string(data), "\n"); strings.TrimSpace(first) != "" {
				return strings.TrimSpace(first), nil
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	return "", fmt.Errorf("browser: DevToolsActivePort not found within %s", timeout)
}

// pageTargetWS 查询 /json/list，返回第一个 page target 的 WebSocket 地址。
func pageTargetWS(port string) (string, error) {
	client := &http.Client{Timeout: 5 * time.Second}
	resp, err := client.Get("http://127.0.0.1:" + port + "/json/list")
	if err != nil {
		return "", fmt.Errorf("browser: query targets: %w", err)
	}
	defer resp.Body.Close()
	var targets []struct {
		Type string `json:"type"`
		WS   string `json:"webSocketDebuggerUrl"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&targets); err != nil {
		return "", fmt.Errorf("browser: decode targets: %w", err)
	}
	for _, t := range targets {
		if t.Type == "page" && t.WS != "" {
			return t.WS, nil
		}
	}
	return "", fmt.Errorf("browser: no page target found")
}

// findExecutable 按 环境变量 > 配置 > PATH > 常见安装路径 的顺序定位浏览器。
func findExecutable(configured string) (string, error) {
	if v := os.Getenv("AIGENTUM_BROWSER"); v != "" {
		return v, nil
	}
	if configured != "" {
		return configured, nil
	}
	for _, name := range []string{"chrome", "chrome.exe", "msedge", "msedge.exe", "chromium", "chromium.exe"} {
		if p, err := exec.LookPath(name); err == nil {
			return p, nil
		}
	}
	var candidates []string
	switch runtime.GOOS {
	case "windows":
		pf := os.Getenv("ProgramFiles")
		pfx := os.Getenv("ProgramFiles(x86)")
		la := os.Getenv("LOCALAPPDATA")
		candidates = []string{
			filepath.Join(pf, `Google\Chrome\Application\chrome.exe`),
			filepath.Join(pfx, `Google\Chrome\Application\chrome.exe`),
			filepath.Join(la, `Google\Chrome\Application\chrome.exe`),
			filepath.Join(pfx, `Microsoft\Edge\Application\msedge.exe`),
			filepath.Join(pf, `Microsoft\Edge\Application\msedge.exe`),
		}
	case "darwin":
		candidates = []string{
			"/Applications/Google Chrome.app/Contents/MacOS/Google Chrome",
			"/Applications/Microsoft Edge.app/Contents/MacOS/Microsoft Edge",
			"/Applications/Chromium.app/Contents/MacOS/Chromium",
		}
	default: // linux 等
		candidates = []string{
			"/usr/bin/google-chrome", "/usr/bin/chromium", "/usr/bin/chromium-browser",
			"/usr/bin/microsoft-edge", "/snap/bin/chromium",
		}
	}
	for _, p := range candidates {
		if st, err := os.Stat(p); err == nil && !st.IsDir() {
			return p, nil
		}
	}
	return "", fmt.Errorf(
		"browser: no Chrome/Edge/Chromium found; set browser.executable in .aigentum.json or the AIGENTUM_BROWSER env var")
}
