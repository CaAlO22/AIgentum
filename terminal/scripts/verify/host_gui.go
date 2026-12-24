package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"aigentum/terminal/internal/bridge"
	"aigentum/terminal/internal/config"
	"aigentum/terminal/internal/host"
)

type guiStartError struct {
	err        error
	noGraphics bool
}

func (e *guiStartError) Error() string { return e.err.Error() }
func (e *guiStartError) Unwrap() error { return e.err }

type guiPaneInfo struct {
	PaneID    int    `json:"pane_id"`
	TabID     int    `json:"tab_id"`
	WindowID  int    `json:"window_id"`
	Workspace string `json:"workspace"`
}

type guiInst struct {
	lr          *host.LaunchResult
	wezCLI      string
	winClass    string
	sock        string
	workspace   string
	bridgeDir   string
	instID      string
	cfgPath     string
	ps1         string
	homeRoot    string
	launchTotal time.Duration
	closeOnce   sync.Once
}

type guiPane struct {
	g  *guiInst
	id int
}

type guiLaunchOpts struct {
	agBin         string
	wezCLI        string
	cfg           config.Config
	cfgPath       string
	cwd           string
	cwdExplicit   bool
	desktop       bool
	shellOverride string
	homeRoot      string
	extraEnv      map[string]string
	harnessPath   string
	harnessConfig string
	winClass      string
	ps1           string
}

func setupHostSkills(termDir, dst string) error {
	if err := copyDirTree(filepath.Join(examplesDirFor(termDir), "skills"), dst); err != nil {
		return err
	}
	entries, err := os.ReadDir(dst)
	if err != nil {
		return err
	}
	n := 0
	for _, e := range entries {
		if e.IsDir() {
			if _, err := os.Stat(filepath.Join(dst, e.Name(), "SKILL.md")); err == nil {
				n++
			}
		}
	}
	if n != 2 {
		return fmt.Errorf("隔离 Skill 目录应有 2 个示例 Skill，实际 %d", n)
	}
	return nil
}

func baseHostConfig(wezGUI, shellPath, skillRoot string) config.Config {
	cfg := config.Default()
	cfg.Version = 1
	cfg.Host.WezTerm = wezGUI
	cfg.Host.Shell = shellPath
	cfg.Skills.Roots = []string{skillRoot}
	cfg.Skills.Auto = false
	cfg.Provider.URL = ""
	cfg.Provider.Model = ""
	cfg.Provider.APIKeyEnv = "AIGENTUM_TERMINAL_KEY"
	return cfg
}

func writeConfigJSON(path string, cfg config.Config) error {
	b, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(b, '\n'), 0600)
}

func writeGUIHarness(dir string) (string, error) {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return "", err
	}
	lua := `local settings, wezterm, opts, right_click = ...
local test_move = wezterm.json_parse(opts).move
-- Exercise the configured callback without touching the system clipboard.
local function check_clipboard()
  local actions = {}
  local w = {
    get_selection_text_for_pane = function(_, p) return p.text end,
    perform_action = function(_, a, p) table.insert(actions, wezterm.json_encode(a)) end,
  }
  right_click(w, {text='测试'})
  right_click(w, {text=''})
  return #actions == 3 and actions[1] == wezterm.json_encode(wezterm.action.CopyTo('Clipboard'))
    and actions[2] == wezterm.json_encode(wezterm.action.ClearSelection)
    and actions[3] == wezterm.json_encode(wezterm.action.PasteFrom('Clipboard'))
end
local checked, clipboard = pcall(check_clipboard)
local function safe_get(t, k)
  local ok, v = pcall(function() return t[k] end)
  if ok then return v end
  return nil
end

-- Move only the isolated A03 test window. A stable client size verifies
-- there is no spurious resize/reflow during the movement.
local moves, stable = 0, true
local function move_window(window)
  local before = window:get_dimensions()
  local function step()
    moves = moves + 1
    window:set_position(64 + math.floor(60 * math.sin(moves / 4)), 40)
    local now = window:get_dimensions()
    stable = stable and before.pixel_width == now.pixel_width and before.pixel_height == now.pixel_height
    if moves < 24 then wezterm.time.call_after(0.02, step) end
  end
  step()
end
local function dump_win(window)
  if not window then return end
  local okid, wid = pcall(function() return window:window_id() end)
  if not okid or wid == nil then return end
  local dir = settings.bridge_dir
  pcall(function()
    local c = window:effective_config()
    if test_move and moves == 0 and wezterm.target_triple:find('windows') then move_window(window) end
    local cols = safe_get(c, 'colors')
    local t = {
      color_scheme = safe_get(c, 'color_scheme'),
      font_size = safe_get(c, 'font_size'),
      initial_cols = safe_get(c, 'initial_cols'),
      renderer = safe_get(c,'front_end'),
      adapter = safe_get(safe_get(c,'webgpu_preferred_adapter'),'backend'),
      moves = moves,
      stable = stable,
      backdrop = safe_get(c,'win32_system_backdrop'),
      clipboard = checked and clipboard and #(safe_get(c,'mouse_bindings') or {}) >= 3,
      fancy = safe_get(c,'use_fancy_tab_bar'),
      close_tabs = safe_get(c,'show_close_tab_button_in_tabs'),
      buttons = safe_get(c,'integrated_title_buttons'),
      render_target = safe_get(c,'freetype_render_target'),
      layers = #(safe_get(c,'background') or {}),
      background = safe_get(cols, 'background'),
      foreground = safe_get(cols, 'foreground'),
      cursor_bg = safe_get(cols, 'cursor_bg'),
    }
    local f = io.open(dir .. '/effective_' .. tostring(wid) .. '.json', 'wb')
    if f then f:write(wezterm.json_encode(t)) f:close() end
  end)
  pcall(function()
    local ov = window:get_config_overrides()
    local f = io.open(dir .. '/overrides_' .. tostring(wid) .. '.json', 'wb')
    if f then f:write(wezterm.json_encode(ov or {})) f:close() end
  end)
end

wezterm.on('window-config-reloaded', function(window, pane)
  dump_win(window)
end)
wezterm.on('update-status', function(window, pane)
  dump_win(window)
end)
local function tick()
  local ok, wins = pcall(wezterm.mux.all_windows)
  if ok and wins then
    for _, mw in ipairs(wins) do
      local okw, win = pcall(function() return mw:window() end)
      if okw and win then pcall(dump_win, win) end
    end
  end
  wezterm.time.call_after(0.25, tick)
end
wezterm.time.call_after(0.2, tick)
return {}
`
	p := filepath.Join(dir, "verify_harness.lua")
	if err := os.WriteFile(p, []byte(lua), 0600); err != nil {
		return "", err
	}
	return p, nil
}

type effectiveTheme struct {
	Adapter      string   `json:"adapter"`
	Moves        int      `json:"moves"`
	Stable       bool     `json:"stable"`
	Renderer     string   `json:"renderer"`
	Backdrop     string   `json:"backdrop"`
	Clipboard    bool     `json:"clipboard"`
	InitialCols  int      `json:"initial_cols"`
	Fancy        bool     `json:"fancy"`
	CloseTabs    bool     `json:"close_tabs"`
	Buttons      []string `json:"buttons"`
	RenderTarget string   `json:"render_target"`
	Layers       int      `json:"layers"`
	ColorScheme  string   `json:"color_scheme"`
	FontSize     float64  `json:"font_size"`
	Background   string   `json:"background"`
	Foreground   string   `json:"foreground"`
	CursorBG     string   `json:"cursor_bg"`
}

func readEffectiveTheme(bridgeDir string) (effectiveTheme, error) {
	files, _ := filepath.Glob(filepath.Join(bridgeDir, "effective_*.json"))
	var best effectiveTheme
	var bestTime time.Time
	found := false
	for _, f := range files {
		fi, err := os.Stat(f)
		if err != nil {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		var t effectiveTheme
		if json.Unmarshal(b, &t) == nil && t.ColorScheme != "" {
			if !found || fi.ModTime().After(bestTime) {
				best = t
				bestTime = fi.ModTime()
				found = true
			}
		}
	}
	if !found {
		return effectiveTheme{}, errors.New("尚未生成 effective_*.json 观测文件")
	}
	return best, nil
}

func candidateSocketDirs(homeRoot string) []string {
	realHome, _ := os.UserHomeDir()
	isoSets, _ := isolateHomeEnv(homeRoot)
	var dirs []string
	addHome := func(h string) {
		if h == "" {
			return
		}
		dirs = append(dirs, filepath.Join(h, ".local", "share", "wezterm"), filepath.Join(h, ".local", "share"))
	}
	addHome(realHome)
	for _, k := range []string{"HOME", "USERPROFILE"} {
		if h := isoSets[k]; h != "" {
			addHome(h)
		}
	}
	for _, d := range []string{isoSets["XDG_DATA_HOME"], isoSets["XDG_DATA_HOME"] + "/wezterm", os.Getenv("XDG_RUNTIME_DIR"), filepath.Join(os.Getenv("XDG_RUNTIME_DIR"), "wezterm"), isoSets["XDG_RUNTIME_DIR"]} {
		if d != "" {
			dirs = append(dirs, d)
		}
	}
	// 去重
	seen := map[string]bool{}
	out := dirs[:0]
	for _, d := range dirs {
		if !seen[d] {
			seen[d] = true
			out = append(out, d)
		}
	}
	return out
}

func findGUISocket(pid int, dirs []string) string {
	target := fmt.Sprintf("gui-sock-%d", pid)
	for _, d := range dirs {
		p := filepath.Join(d, target)
		if fi, err := os.Stat(p); err == nil && !fi.IsDir() {
			return p
		}
	}
	return ""
}

func listGUISockets(dirs []string) []string {
	var out []string
	seen := map[string]bool{}
	for _, d := range dirs {
		matches, _ := filepath.Glob(filepath.Join(d, "gui-sock-*"))
		for _, m := range matches {
			if !seen[m] {
				seen[m] = true
				out = append(out, m)
			}
		}
	}
	sort.Strings(out)
	return out
}

func startGUI(ctx context.Context, o guiLaunchOpts) (*guiInst, error) {
	_ = ctx
	startT := time.Now()
	if o.winClass == "" {
		o.winClass = fmt.Sprintf("AGVerify%X", startT.UnixNano()%0x100000000)
	}
	if o.homeRoot == "" {
		return nil, errors.New("startGUI 需要 homeRoot 隔离目录")
	}
	if o.wezCLI == "" {
		o.wezCLI = locateWezTermCLI(options{}, o.cfg.Host.WezTerm)
	}
	if o.ps1 == "" {
		o.ps1 = fmt.Sprintf("AGP%d>", startT.UnixNano()%100000)
	}
	if o.harnessConfig == "" && o.harnessPath != "" {
		o.harnessConfig = "{}"
	}

	isolatedSets, isoUnsets := isolateHomeEnv(o.homeRoot)
	homeDir := isolatedSets["HOME"]
	for k, v := range isolatedSets {
		isolatedSets[k] = filepath.ToSlash(v)
	}
	_ = os.MkdirAll(homeDir, 0700)
	bashrcBody := "export PS1=" + shq(o.ps1) + "\nexport USER_RC_MARK=loaded_once\nexport PS2='AGPS2>'\n"
	zshrcBody := "export PS1=" + shq(o.ps1) + "\nexport USER_RC_MARK=loaded_once\nPS2='AGPS2>'\n"
	_ = os.WriteFile(filepath.Join(homeDir, ".bashrc"), []byte(bashrcBody), 0600)
	_ = os.WriteFile(filepath.Join(homeDir, ".zshrc"), []byte(zshrcBody), 0600)

	cfgPath := o.cfgPath
	if cfgPath == "" {
		cfgPath = filepath.Join(o.homeRoot, "config.json")
	}
	if err := writeConfigJSON(cfgPath, o.cfg); err != nil {
		return nil, fmt.Errorf("写入隔离配置失败: %w", err)
	}

	sockDirs := candidateSocketDirs(o.homeRoot)
	envSets := map[string]string{
		"NO_PROXY": "127.0.0.1,localhost",
		"no_proxy": "127.0.0.1,localhost",
	}
	for k, v := range isolatedSets {
		envSets[k] = v
	}
	for k, v := range o.extraEnv {
		envSets[k] = v
	}
	unsets := append([]string{}, isoUnsets...)
	unsets = append(unsets, "AIGENTUM_TERMINAL_KEY", "OPENAI_API_KEY", "ANTHROPIC_API_KEY", "HTTP_PROXY", "HTTPS_PROXY", "http_proxy", "https_proxy", "BASH_ENV", "ENV", "EDITOR", "VISUAL")

	guard := pushEnv(envSets, unsets...)
	lr, err := host.Launch(host.LaunchOptions{
		ConfigPath:    cfgPath,
		CWD:           o.cwd,
		CWDExplicit:   o.cwdExplicit,
		ShellOverride: o.shellOverride,
		AgBin:         o.agBin,
		Desktop:       o.desktop,
		WindowClass:   o.winClass,
		ExtraEnv:      envSets,
		TestHarness:   o.harnessPath,
		HarnessConfig: o.harnessConfig,
	})
	guard.restore()
	if err != nil {
		return nil, &guiStartError{err: fmt.Errorf("host.Launch: %w", err), noGraphics: false}
	}
	g := &guiInst{
		lr:        lr,
		wezCLI:    o.wezCLI,
		winClass:  o.winClass,
		workspace: "aigentum-" + lr.InstanceID,
		bridgeDir: lr.BridgeDir,
		instID:    lr.InstanceID,
		cfgPath:   cfgPath,
		ps1:       o.ps1,
		homeRoot:  o.homeRoot,
	}
	g.wezCLI = o.wezCLI

	cleanupFail := func(e error, noGfx bool) (*guiInst, error) {
		g.close()
		return nil, &guiStartError{err: e, noGraphics: noGfx}
	}

	deadline := time.Now().Add(25 * time.Second)
	for time.Now().Before(deadline) {
		if s := findGUISocket(lr.PID, sockDirs); s != "" {
			g.sock = s
			break
		}
		for _, cand := range listGUISockets(sockDirs) {
			out, cerr := g.runCLIWithSock(3*time.Second, cand, "list", "--format", "json")
			if cerr == nil && strings.Contains(out, g.workspace) {
				g.sock = cand
				break
			}
		}
		if g.sock != "" {
			break
		}
		time.Sleep(150 * time.Millisecond)
	}
	if g.sock == "" {
		noGfx := runtime.GOOS != "windows" || !processAlive(lr.PID)
		return cleanupFail(fmt.Errorf("25s 内未找到实例 %d 的 WezTerm socket（noGraphics=%v）", lr.PID, noGfx), noGfx)
	}

	paneDeadline := time.Now().Add(20 * time.Second)
	var panes []guiPaneInfo
	for time.Now().Before(paneDeadline) {
		panes, err = g.panes()
		if err == nil && len(panes) >= 1 {
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	if err != nil || len(panes) == 0 {
		noGfx := runtime.GOOS != "windows" && !processAlive(lr.PID)
		return cleanupFail(fmt.Errorf("20s 内未发现窗口 pane: %v", err), noGfx)
	}
	g.launchTotal = time.Since(startT)
	return g, nil
}

func envSetsForLaunch(o guiLaunchOpts) map[string]string {
	out := map[string]string{}
	for k, v := range o.extraEnv {
		out[k] = v
	}
	return out
}

func shq(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

func (g *guiInst) runCLIWithSock(timeout time.Duration, sock string, args ...string) (string, error) {
	return g.runCLIWithSockInput(timeout, sock, "", args...)
}

func (g *guiInst) runCLIWithSockInput(timeout time.Duration, sock, stdin string, args ...string) (string, error) {
	cctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	full := append([]string{"cli", "--no-auto-start", "--class", g.winClass}, args...)
	cmd := exec.CommandContext(cctx, g.wezCLI, full...)
	cmd.Env = setEnvList(os.Environ(), "WEZTERM_UNIX_SOCKET", sock)
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		return string(out), fmt.Errorf("wezterm cli %s: %v (%s)", strings.Join(args, " "), err, tailStr(string(out), 300))
	}
	return string(out), nil
}

func (g *guiInst) cli(timeout time.Duration, stdin string, args ...string) (string, error) {
	return g.runCLIWithSockInput(timeout, g.sock, stdin, args...)
}

func (g *guiInst) panes() ([]guiPaneInfo, error) {
	out, err := g.cli(5*time.Second, "", "list", "--format", "json")
	if err != nil {
		return nil, err
	}
	var all []guiPaneInfo
	if err := json.Unmarshal([]byte(out), &all); err != nil {
		return nil, err
	}
	var res []guiPaneInfo
	for _, p := range all {
		if p.Workspace == g.workspace {
			res = append(res, p)
		}
	}
	sort.Slice(res, func(i, j int) bool { return res[i].PaneID < res[j].PaneID })
	return res, nil
}

func (g *guiInst) firstPane() (*guiPane, error) {
	panes, err := g.panes()
	if err != nil || len(panes) == 0 {
		return nil, fmt.Errorf("无窗格: %v", err)
	}
	return &guiPane{g: g, id: panes[0].PaneID}, nil
}

func (g *guiInst) paneByID(id int) *guiPane { return &guiPane{g: g, id: id} }

func (g *guiInst) close() {
	g.closeOnce.Do(func() {
		if g.lr != nil {
			cleanupGUITree(g.lr.PID)
			g.lr.Kill()
			g.lr.CleanupInstance()
		}
	})
}

func (p *guiPane) sendRaw(s string) error {
	_, err := p.g.cli(8*time.Second, s, "send-text", "--pane-id", strconv.Itoa(p.id), "--no-paste")
	return err
}

func (p *guiPane) sendPaste(s string) error {
	_, err := p.g.cli(8*time.Second, s, "send-text", "--pane-id", strconv.Itoa(p.id))
	return err
}

func (p *guiPane) text(escapes bool) (string, error) {
	args := []string{"get-text", "--pane-id", strconv.Itoa(p.id)}
	if escapes {
		args = append(args, "--escapes")
	}
	out, err := p.g.cli(8*time.Second, "", args...)
	return out, err
}

func (p *guiPane) textRange(startLine int, escapes bool) (string, error) {
	args := []string{"get-text", "--pane-id", strconv.Itoa(p.id), "--start-line", strconv.Itoa(startLine)}
	if escapes {
		args = append(args, "--escapes")
	}
	out, err := p.g.cli(8*time.Second, "", args...)
	return out, err
}

func (p *guiPane) waitFor(sub string, timeout time.Duration) error {
	_, err := p.waitForText(func(s string) bool { return strings.Contains(s, sub) }, timeout)
	return err
}

func (p *guiPane) waitForText(pred func(string) bool, timeout time.Duration) (string, error) {
	deadline := time.Now().Add(timeout)
	var last string
	for time.Now().Before(deadline) {
		s, err := p.text(false)
		if err == nil {
			last = s
			if pred(s) {
				return s, nil
			}
		}
		time.Sleep(120 * time.Millisecond)
	}
	return last, fmt.Errorf("等待条件超时 (%s): 屏幕尾部:\n%s", timeout, tailStr(last, 1500))
}

func (p *guiPane) waitForEsc(pred func(string) bool, timeout time.Duration) (string, error) {
	deadline := time.Now().Add(timeout)
	var last string
	for time.Now().Before(deadline) {
		s, err := p.text(true)
		if err == nil {
			last = s
			if pred(s) {
				return s, nil
			}
		}
		time.Sleep(120 * time.Millisecond)
	}
	return last, fmt.Errorf("等待转义条件超时 (%s): 尾部:\n%s", timeout, tailStr(last, 1200))
}

func (p *guiPane) waitBackAtShell(marker string, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	var last string
	for time.Now().Before(deadline) {
		s, err := p.text(false)
		if err == nil {
			last = s
			idxM := strings.LastIndex(s, marker)
			idxP := strings.LastIndex(s, p.g.ps1)
			if idxP >= 0 && (marker == "" || idxM >= 0 && idxP > idxM) && len(paneActionFiles(p)) == 0 {
				return nil
			}
		}
		time.Sleep(150 * time.Millisecond)
	}
	return fmt.Errorf("等待返回 shell 提示符超时 (%s, marker=%q): 尾部:\n%s", timeout, marker, tailStr(last, 1500))
}

func (p *guiPane) sendEsc() error {
	return p.sendRaw("\x1b")
}

// escapeToShell 取消当前输入/助手/菜单回到干净 shell 提示符。
// 避免向 shell readline 盲发裸 ESC（会被 readline 当作 Meta 前缀产生乱码框）。
func (p *guiPane) escapeToShell() {
	for i := 0; i < 5; i++ {
		esc, err := p.text(true)
		if err == nil && p.shellIdle(esc) {
			return
		}
		_ = p.sendRaw("\x03")
		time.Sleep(350 * time.Millisecond)
	}
}

func actionFiles(dir string) []string {
	m, _ := filepath.Glob(filepath.Join(dir, "action_*.kv"))
	return m
}

// paneActionFiles 只返回属于本 pane 的动作文件（bridgeDir 在同一实例的多个窗格间共享）。
func paneActionFiles(p *guiPane) []string {
	all := actionFiles(p.g.bridgeDir)
	wantPane := "pane=" + strconv.Itoa(p.id)
	out := make([]string, 0, len(all))
	for _, f := range all {
		b, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		for _, ln := range strings.Split(string(b), "\n") {
			if strings.TrimSpace(ln) == wantPane {
				out = append(out, f)
				break
			}
		}
	}
	return out
}

// lastRecord 返回该 pane 当前 shell session 对应的 last_ 记录。
// pane_id 必须与 WezTerm pane id 匹配；若同 pane 有多个会话记录则取 seq 最大者。
func (p *guiPane) lastRecord() (*bridge.Record, string, error) {
	files, _ := filepath.Glob(filepath.Join(p.g.bridgeDir, "last_*.json"))
	var best *bridge.Record
	var bestPath string
	paneStr := strconv.Itoa(p.id)
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		var r bridge.Record
		if json.Unmarshal(b, &r) != nil {
			continue
		}
		if r.PaneID != paneStr {
			continue
		}
		if best == nil || r.Seq > best.Seq {
			rc := r
			best = &rc
			bestPath = f
		}
	}
	return best, bestPath, nil
}

func (p *guiPane) runShell(cmd string, timeout time.Duration) (*bridge.Record, error) {
	idleCap := timeout
	if idleCap > 20*time.Second {
		idleCap = 20 * time.Second
	}
	if err := p.waitShellIdle(idleCap); err != nil {
		return nil, fmt.Errorf("runShell 前 shell 未就绪 (cmd=%q): %w", cmd, err)
	}
	prevSeq := int64(0)
	if rec, _, _ := p.lastRecord(); rec != nil {
		prevSeq = rec.Seq
	}
	if err := p.sendRaw(cmd + "\r"); err != nil {
		return nil, err
	}
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		rec, _, _ := p.lastRecord()
		if rec != nil && rec.Seq > prevSeq && rec.PaneID == strconv.Itoa(p.id) && p.promptVisibleTail() {
			time.Sleep(200 * time.Millisecond)
			if r2, _, _ := p.lastRecord(); r2 != nil {
				return r2, nil
			}
			return rec, nil
		}
		time.Sleep(120 * time.Millisecond)
	}
	txt, _ := p.text(false)
	var lines []string
	for _, ln := range strings.Split(txt, "\n") {
		if t := strings.TrimRight(ln, " \r"); strings.TrimSpace(t) != "" {
			lines = append(lines, t)
		}
	}
	if len(lines) > 8 {
		lines = lines[len(lines)-8:]
	}
	recNow, recPath, _ := p.lastRecord()
	recInfo := "nil"
	if recNow != nil {
		recInfo = fmt.Sprintf("seq=%d pane=%s cmd=%q exit=%v", recNow.Seq, recNow.PaneID, recNow.Command, recNow.ExitCode)
	}
	return nil, fmt.Errorf("runShell 超时 cmd=%q prevSeq=%d last=%s (path=%s), 非空底部行:\n%s", cmd, prevSeq, recInfo, recPath, strings.Join(lines, "\n"))
}

func (p *guiPane) promptVisibleTail() bool {
	s, err := p.text(false)
	if err != nil {
		return false
	}
	lines := strings.Split(s, "\n")
	nonEmpty := 0
	for i := len(lines) - 1; i >= 0 && nonEmpty < 5; i-- {
		t := strings.TrimSpace(lines[i])
		if t == "" {
			continue
		}
		nonEmpty++
		if strings.Contains(lines[i], p.g.ps1) {
			return true
		}
	}
	return false
}

func (g *guiInst) spawnTab(cwd string) (*guiPane, error) {
	return g.spawnOrSplit(nil, "", 0, cwd)
}

func (g *guiInst) splitPane(srcID int, direction string, percent int, cwd string) (*guiPane, error) {
	args := []string{"split-pane", "--pane-id", strconv.Itoa(srcID)}
	if direction != "" {
		args = append(args, direction)
	}
	if percent > 0 {
		args = append(args, "--percent", strconv.Itoa(percent))
	}
	return g.spawnOrSplit(args, direction, percent, cwd)
}

func (g *guiInst) spawnOrSplit(extra []string, dir string, pct int, cwd string) (*guiPane, error) {
	panes, err := g.panes()
	if err != nil {
		return nil, err
	}
	known := map[int]bool{}
	for _, p := range panes {
		known[p.PaneID] = true
	}
	var args []string
	if len(extra) == 0 {
		base := 0
		if len(panes) > 0 {
			base = panes[0].PaneID
		}
		args = []string{"spawn", "--pane-id", strconv.Itoa(base)}
		if cwd != "" {
			args = append(args, "--cwd", cwd)
		}
	} else {
		args = extra
		if cwd != "" {
			args = append(args, "--cwd", cwd)
		}
	}
	out, err := g.cli(15*time.Second, "", args...)
	if err != nil {
		return nil, err
	}
	newID := -1
	if n, cerr := strconv.Atoi(strings.TrimSpace(out)); cerr == nil {
		newID = n
	}
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		list, lerr := g.panes()
		if lerr == nil {
			for _, p := range list {
				if (newID >= 0 && p.PaneID == newID) || (newID < 0 && !known[p.PaneID]) {
					return &guiPane{g: g, id: p.PaneID}, nil
				}
			}
		}
		time.Sleep(150 * time.Millisecond)
	}
	return nil, fmt.Errorf("spawn/split 后未找到新 pane（输出 %q）", strings.TrimSpace(out))
}

func (g *guiInst) killPane(id int) error {
	_, err := g.cli(10*time.Second, "", "kill-pane", "--pane-id", strconv.Itoa(id))
	return err
}

func accentSGRForBridge(bridgeDir string) string {
	b, err := os.ReadFile(filepath.Join(bridgeDir, "accent"))
	hexStr := "#7dcfff"
	if err == nil {
		hexStr = strings.TrimSpace(string(b))
	}
	hexStr = strings.TrimPrefix(hexStr, "#")
	if len(hexStr) != 6 {
		hexStr = "7dcfff"
	}
	n, err := strconv.ParseUint(hexStr, 16, 32)
	if err != nil {
		return "\x1b[38:2::125:207:255m"
	}
	// WezTerm get-text --escapes serializes 24-bit SGR with ITU T.416 colon syntax (38:2::R:G:B).
	return fmt.Sprintf("\x1b[38:2::%d:%d:%dm", (n>>16)&0xff, (n>>8)&0xff, n&0xff)
}

// lineHasAccentPrefixFrame reports whether line starts (modulo SGR sequences and
// leading spaces) with accent+prefix. For an empty-body frame WezTerm serializes
// get-text --escapes as accent+"：\r\n" and folds the color reset into line 1's SGR
// (e.g. ESC(B ESC[0;2m), so matching an exact trailing ESC[0m misses bare prefixes.
func lineHasAccentPrefixFrame(line, accent, prefix string) bool {
	t := strings.TrimLeft(line, " \t\r")
	for {
		if strings.HasPrefix(t, accent+prefix) {
			return true
		}
		if strings.HasPrefix(t, "\x1b(B") {
			t = t[len("\x1b(B"):]
			continue
		}
		if strings.HasPrefix(t, "\x1b[") {
			j := 2
			for j < len(t) && !(t[j] >= 0x40 && t[j] <= 0x7e) {
				j++
			}
			if j < len(t) {
				t = t[j+1:]
				continue
			}
		}
		return false
	}
}

func hasLiveAssistantMark(s, bridgeDir, prefix, ps1 string) bool {
	lines := strings.Split(s, "\n")
	lastPrompt := -1
	if ps1 != "" {
		for i, ln := range lines {
			if strings.Contains(stripANSICodes(ln), ps1) {
				lastPrompt = i
			}
		}
	}
	accent := accentSGRForBridge(bridgeDir)
	for i := len(lines) - 1; i > lastPrompt; i-- {
		if lineHasAccentPrefixFrame(lines[i], accent, prefix) {
			return true
		}
	}
	return false
}

func (p *guiPane) assistantOpenOnScreen(prefix string) bool {
	s, err := p.text(true)
	if err != nil {
		return false
	}
	return hasLiveAssistantMark(s, p.g.bridgeDir, prefix, p.g.ps1)
}

func readLastLineWithPrefix(text, prefix string) string {
	lines := strings.Split(text, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		t := strings.TrimRight(lines[i], " ")
		if strings.Contains(t, prefix) {
			return t
		}
	}
	return ""
}

// ---------------- 模型请求体解析与 SSE 辅助 ----------------

type chatToolCall struct {
	ID       string `json:"id"`
	Type     string `json:"type"`
	Function struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	} `json:"function"`
}

type chatMessage struct {
	Role       string         `json:"role"`
	Content    string         `json:"content"`
	ToolCallID string         `json:"tool_call_id"`
	ToolCalls  []chatToolCall `json:"tool_calls"`
}

type chatRequest struct {
	Model    string        `json:"model"`
	Messages []chatMessage `json:"messages"`
	Tools    []struct {
		Function struct {
			Name string `json:"name"`
		} `json:"function"`
	} `json:"tools"`
}

func parseChatRequest(raw []byte) (chatRequest, error) {
	var r chatRequest
	err := json.Unmarshal(raw, &r)
	return r, err
}

func (r chatRequest) hasTool(name string) bool {
	for _, t := range r.Tools {
		if t.Function.Name == name {
			return true
		}
	}
	return false
}

func (r chatRequest) allText() string {
	var sb strings.Builder
	for _, m := range r.Messages {
		sb.WriteString(m.Content)
		sb.WriteByte('\n')
	}
	return sb.String()
}

func (r chatRequest) lastToolContent() string {
	for i := len(r.Messages) - 1; i >= 0; i-- {
		if r.Messages[i].Role == "tool" {
			return r.Messages[i].Content
		}
	}
	return ""
}

func writeSSE(w http.ResponseWriter, body string) {
	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)
	_, _ = io.WriteString(w, body)
	if fl, ok := w.(http.Flusher); ok {
		fl.Flush()
	}
}

func sseTextAnswer(text string) string {
	return sseDeltaContent(text) + sseFinish("stop") + "data: [DONE]\n\n"
}

func sseToolCall(name, argsJSON string) string {
	if argsJSON == "" {
		argsJSON = "{}"
	}
	return sseToolDelta(0, "call_"+fmt.Sprint(time.Now().UnixNano()%100000000), name, argsJSON, true) +
		sseFinish("tool_calls") + "data: [DONE]\n\n"
}

func mustJSONCompact(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return string(b)
}

func (p *guiPane) runAndCapture(cmd string, timeout time.Duration) (string, error) {
	if err := p.sendRaw(cmd + "\r"); err != nil {
		return "", err
	}
	return p.waitForText(func(s string) bool {
		return len(s) > 0
	}, timeout)
}

func waitFileNonEmpty(path string, timeout time.Duration) (string, error) {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		b, err := os.ReadFile(path)
		if err == nil && len(b) > 0 {
			return string(b), nil
		}
		time.Sleep(100 * time.Millisecond)
	}
	return "", fmt.Errorf("等待文件非空超时: %s", path)
}

var ansiStripRE = regexp.MustCompile("\x1b\\][^\x07\x1b]*(?:\x07|\x1b\\\\)|\x1b\\[[0-9;:<=>?]*[ -/]*[@-~]|\x1b[()][0-9A-Za-z]|\x1b[=>]")

func stripANSICodes(s string) string {
	return ansiStripRE.ReplaceAllString(s, "")
}

// shellIdle 判断屏幕当前停在干净的交互提示符上（无未执行编辑行、无助手界面、无残留 action 文件）。
func (p *guiPane) shellIdle(escText string) bool {
	if len(paneActionFiles(p)) > 0 {
		return false
	}
	// Only the bottom-most non-empty line reflects current shell state; earlier assistant
	// frames (accent SGR + ：/？) legitimately remain in visible scrollback above it.
	plain := stripANSICodes(escText)
	lines := strings.Split(plain, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		t := strings.TrimRight(lines[i], " \r")
		if strings.TrimSpace(t) == "" {
			continue
		}
		return strings.HasSuffix(t, p.g.ps1)
	}
	return false
}

func (p *guiPane) paneColsRows() (int, int, error) {
	out, err := p.g.cli(5*time.Second, "", "list", "--format", "json")
	if err != nil {
		return 0, 0, err
	}
	var items []struct {
		PaneID int `json:"pane_id"`
		Size   struct {
			Cols int `json:"cols"`
			Rows int `json:"rows"`
		} `json:"size"`
	}
	if err := json.Unmarshal([]byte(out), &items); err != nil {
		return 0, 0, err
	}
	for _, it := range items {
		if it.PaneID == p.id {
			return it.Size.Cols, it.Size.Rows, nil
		}
	}
	return 0, 0, fmt.Errorf("pane %d 不在 cli list 中", p.id)
}

func (p *guiPane) waitShellIdle(timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	var last string
	lastCols, lastRows := -1, -1
	sizeStable := 0
	for time.Now().Before(deadline) {
		cols, rows, serr := p.paneColsRows()
		s, err := p.text(true)
		if err == nil {
			last = s
		}
		if serr == nil && cols == lastCols && rows == lastRows {
			sizeStable++
		} else {
			sizeStable = 1
			lastCols, lastRows = cols, rows
		}
		if sizeStable >= 3 && err == nil && serr == nil && p.shellIdle(s) {
			time.Sleep(200 * time.Millisecond)
			s2, err2 := p.text(true)
			c2, r2, serr2 := p.paneColsRows()
			if err2 == nil && serr2 == nil && c2 == cols && r2 == rows && p.shellIdle(s2) {
				time.Sleep(120 * time.Millisecond)
				return nil
			}
			sizeStable = 1
		}
		time.Sleep(150 * time.Millisecond)
	}
	return fmt.Errorf("等待空闲提示符超时 (%s): 尾部:\n%s", timeout, tailStr(stripANSICodes(last), 1500))
}

func (p *guiPane) waitEditLine(expected string, timeout time.Duration) error {
	_, err := p.waitForText(func(s string) bool {
		line := readLastLineWithPrefix(s, p.g.ps1)
		return strings.TrimRight(line, " ") == p.g.ps1+expected
	}, timeout)
	return err
}
