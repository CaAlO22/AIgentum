package main

import (
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"aigentum/terminal/internal/config"
	"aigentum/terminal/internal/testfake"
)

const fakeAPIKey = "fake-key-123"

type settingsProbe struct {
	InstanceID     string            `json:"instance_id"`
	BridgeDir      string            `json:"bridge_dir"`
	ShellKind      string            `json:"shell_kind"`
	ShellPath      string            `json:"shell_path"`
	ShellSupported bool              `json:"shell_supported"`
	CWD            string            `json:"cwd"`
	DefaultProg    []string          `json:"default_prog"`
	Env            map[string]string `json:"env"`
}

func readSettingsProbe(g *guiInst) (settingsProbe, error) {
	var s settingsProbe
	b, err := os.ReadFile(g.lr.Settings)
	if err != nil {
		return s, err
	}
	err = json.Unmarshal(b, &s)
	return s, err
}

func providerExtraEnv(pe *platformEnv, extra map[string]string) map[string]string {
	out := mergeEnv(pe.baseExtraEnv(), extra)
	if out["AIGENTUM_TERMINAL_KEY"] == "" {
		out["AIGENTUM_TERMINAL_KEY"] = fakeAPIKey
	}
	return out
}

func newFixedFake(answer string) *testfake.Server {
	return testfake.NewRaw(func(w http.ResponseWriter, _ *http.Request) {
		writeSSE(w, sseTextAnswer(answer))
	})
}

// scriptServer 按队列依次返回预置 SSE；队空或配置了 onReq 时优先调用 onReq 计算回复。
type scriptServer struct {
	srv   *testfake.Server
	mu    sync.Mutex
	queue []string
	onReq func(idx int, raw []byte, req chatRequest) string
	calls int
}

func newScriptServer(onReq func(idx int, raw []byte, req chatRequest) string) *scriptServer {
	s := &scriptServer{onReq: onReq}
	s.srv = testfake.NewRaw(func(w http.ResponseWriter, r *http.Request) {
		var raw []byte
		if r.Body != nil {
			raw, _ = io.ReadAll(io.LimitReader(r.Body, 16<<20))
			_ = r.Body.Close()
		}
		cr, _ := parseChatRequest(raw)
		s.mu.Lock()
		idx := s.calls
		s.calls++
		s.mu.Unlock()
		var resp string
		if s.onReq != nil {
			resp = s.onReq(idx, raw, cr)
		}
		if resp == "" {
			s.mu.Lock()
			if len(s.queue) > 0 {
				resp = s.queue[0]
				s.queue = s.queue[1:]
			}
			s.mu.Unlock()
		}
		if resp == "" {
			resp = sseTextAnswer("SCRIPT_FALLBACK_ANSWER")
		}
		writeSSE(w, resp)
	})
	return s
}

func (s *scriptServer) push(resp ...string) {
	s.mu.Lock()
	s.queue = append(s.queue, resp...)
	s.mu.Unlock()
}

func (s *scriptServer) count() int { return s.srv.Count() }

func sseWithCallID(name, argsJSON, id string) string {
	return sseToolDelta(0, id, name, argsJSON, true) + sseFinish("tool_calls") + "data: [DONE]\n\n"
}

func sameDirPath(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	pa, pb := normalizeHostPath(a), normalizeHostPath(b)
	fa, ea := os.Stat(pa)
	fb, eb := os.Stat(pb)
	if ea == nil && eb == nil {
		return os.SameFile(fa, fb)
	}
	return strings.EqualFold(filepath.Clean(pa), filepath.Clean(pb))
}

// normalizeHostPath 把 MSYS/Git Bash 子进程 pwd 输出的 /tmp/...、/c/... 映射回 Windows 路径以便 os.SameFile 比较。
func normalizeHostPath(p string) string {
	p = strings.TrimSpace(p)
	if runtime.GOOS != "windows" {
		return filepath.FromSlash(p)
	}
	u := filepath.ToSlash(p)
	if strings.HasPrefix(u, "/cygdrive/") && len(u) >= 11 {
		u = strings.ToUpper(u[11:12]) + ":/" + strings.TrimPrefix(u[12:], "/")
	} else if len(u) >= 3 && u[0] == '/' && ((u[1] >= 'a' && u[1] <= 'z') || (u[1] >= 'A' && u[1] <= 'Z')) && u[2] == '/' {
		u = strings.ToUpper(u[1:2]) + ":/" + u[3:]
	} else if u == "/tmp" || strings.HasPrefix(u, "/tmp/") {
		rest := strings.TrimPrefix(strings.TrimPrefix(u, "/tmp"), "/")
		if rest == "" {
			return os.TempDir()
		}
		return filepath.Join(os.TempDir(), filepath.FromSlash(rest))
	}
	return filepath.FromSlash(u)
}

func diagContextMessage(r chatRequest) string {
	for _, m := range r.Messages {
		if m.Role == "user" && strings.Contains(m.Content, "[上一条命令诊断材料") {
			return m.Content
		}
	}
	return ""
}

func lastUserMessage(r chatRequest) string {
	for i := len(r.Messages) - 1; i >= 0; i-- {
		if r.Messages[i].Role == "user" {
			return r.Messages[i].Content
		}
	}
	return ""
}

func contextOutputSection(ctxMsg string) string {
	idx := strings.Index(ctxMsg, "合并输出:\n")
	if idx < 0 {
		return ""
	}
	return ctxMsg[idx+len("合并输出:\n"):]
}

func toolLinkageOK(r chatRequest) bool {
	ids := map[string]bool{}
	for _, m := range r.Messages {
		if m.Role == "assistant" {
			for _, tc := range m.ToolCalls {
				ids[tc.ID] = true
			}
		}
	}
	for _, m := range r.Messages {
		if m.Role == "tool" && (m.ToolCallID == "" || !ids[m.ToolCallID]) {
			return false
		}
	}
	return true
}

func toolJSON(r chatRequest) (map[string]any, bool) {
	var m map[string]any
	if err := json.Unmarshal([]byte(r.lastToolContent()), &m); err != nil {
		return nil, false
	}
	return m, true
}

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

func launchProviderGUI(c *caseCtx, tag string, cfg config.Config, cwd string, extra map[string]string) (*guiInst, *guiPane, error) {
	return launchReadyOpts(c, tag, guiLaunchOpts{
		cfg: cfg, cwd: cwd, extraEnv: providerExtraEnv(c.pe, extra),
	})
}

func waitLineExact(p *guiPane, exact string, timeout time.Duration) (string, error) {
	return p.waitForText(func(s string) bool {
		for _, line := range strings.Split(s, "\n") {
			if strings.TrimSpace(line) == exact {
				return true
			}
		}
		return false
	}, timeout)
}

func readAccentFile(bridgeDir string) string {
	b, err := os.ReadFile(filepath.Join(bridgeDir, "accent"))
	if err != nil {
		return ""
	}
	return strings.ToLower(strings.TrimSpace(string(b)))
}

func lastNonEmptyLine(s string) string {
	lines := strings.Split(s, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		t := strings.TrimRight(lines[i], " ")
		if strings.TrimSpace(t) != "" {
			return t
		}
	}
	return ""
}

func lastPromptEditLine(p *guiPane, plain string) (string, bool) {
	last := strings.TrimRight(lastNonEmptyLine(plain), " ")
	if !strings.HasPrefix(last, p.g.ps1) {
		return "", false
	}
	return strings.TrimPrefix(last, p.g.ps1), true
}

func intVal(p *int) int {
	if p == nil {
		return -999999
	}
	return *p
}

func lastPromptLineWithPS1(p *guiPane, plain string) string {
	lines := strings.Split(plain, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		t := strings.TrimRight(lines[i], " ")
		if strings.Contains(t, p.g.ps1) {
			return t
		}
	}
	return ""
}
