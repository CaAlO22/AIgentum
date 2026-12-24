package ui

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"

	"aigentum/terminal/internal/bridge"
	"aigentum/terminal/internal/config"
	"aigentum/terminal/internal/redact"
	"aigentum/terminal/internal/skills"
)

type ExecOptions struct {
	In         *os.File
	Out        io.Writer
	Mode       string // 草稿缺少前缀时的回退模式：ask 或 diagnose
	Nonce      string
	ActionFile string
	DraftFile  string
	CWD        string
	ConfigPath string
	Reader     *Reader // 测试可注入；为空时从 In 创建
}

type sessionUI struct {
	in        *os.File
	out       io.Writer
	outMu     sync.Mutex
	rd        *Reader
	r         *renderer
	ctx       context.Context
	cancel    context.CancelFunc
	cfg       config.Config
	cr        *config.Result
	ix        *skills.Index
	ctxStore  *paneContextStore
	bridgeDir string
	instID    string
	paneID    string
	sessionID string
	cwd       string
}

var (
	paneIDRE  = regexp.MustCompile(`^[A-Za-z0-9_-]{1,32}$`)
	tokenIDRE = regexp.MustCompile(`^[A-Za-z0-9_-]{4,64}$`)
)

// RunExec 是 ag __exec 内部入口：由 Shell 在回车提交时把整行带行首全角 ：/？ 的草稿交给它，
// 一次性处理扩展指令或短任务，流式输出后直接退出并把终端还给普通 Shell 提示符。
func RunExec(opts ExecOptions) int {
	in := opts.In
	if in == nil {
		in = os.Stdin
	}
	out := opts.Out
	if out == nil {
		out = os.Stdout
	}
	paneID := os.Getenv("AIGENTUM_PANE_ID")
	if !paneIDRE.MatchString(paneID) {
		paneID = os.Getenv("WEZTERM_PANE")
	}
	if !paneIDRE.MatchString(paneID) {
		paneID = "0"
	}
	sessionID := os.Getenv("AIGENTUM_SESSION")
	if !tokenIDRE.MatchString(sessionID) {
		sessionID = ""
	}
	nonce := opts.Nonce

	var line string
	if opts.DraftFile != "" {
		if data, err := os.ReadFile(opts.DraftFile); err == nil {
			_ = os.Remove(opts.DraftFile)
			if len(data) > 64*1024 {
				fmt.Fprint(out, "\r\n[未提交] 输入行内容过大（超过 64 KiB），已退回普通 Shell。\r\n")
				return 1
			}
			line = strings.TrimPrefix(string(data), "\xef\xbb\xbf")
		}
	}

	restore, cols, rows := setupTerminal(in, out)
	defer restore()

	ui := &sessionUI{
		in: in, out: out, r: newRenderer(out, "", cols), paneID: paneID,
		sessionID: sessionID,
		bridgeDir: os.Getenv("AIGENTUM_BRIDGE_DIR"), instID: os.Getenv("AIGENTUM_INSTANCE_ID"),
	}
	ui.r.setRows(rows)

	ctx, cancel := context.WithCancel(context.Background())
	ui.ctx, ui.cancel = ctx, cancel
	defer cancel()

	sigCh := make(chan os.Signal, 2)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(sigCh)
	go func() {
		select {
		case <-sigCh:
			cancel()
		case <-ctx.Done():
		}
	}()

	if opts.Reader != nil {
		ui.rd = opts.Reader
	} else {
		ui.rd = NewReader(in)
	}
	defer ui.rd.Close()

	cwd := opts.CWD
	if cwd == "" {
		cwd, _ = os.Getwd()
	}
	ui.cwd = cwd

	cfgExplicit := opts.ConfigPath
	if cfgExplicit == "" {
		cfgExplicit = os.Getenv("AIGENTUM_TERMINAL_CONFIG")
	}
	ui.cr = config.Load(cfgExplicit)
	ui.cfg = ui.cr.Config
	ui.ix = skills.NewIndex(ui.cfg.Skills.Roots)
	_, _ = ui.ix.Refresh()
	if bridgeDirOK(ui.bridgeDir) {
		ui.r.setAccent(readAccent(ui.bridgeDir, os.Getenv("AG_ACCENT"), ui.cfg))
	} else {
		ui.r.setAccent(os.Getenv("AG_ACCENT"))
	}
	ui.ctxStore = newPaneContextStore(ui.bridgeDir, sessionID, paneID)

	action := bridge.Action{Kind: "cancel", PaneID: paneID, SessionID: sessionID, Nonce: nonce}
	code := 0

	if sessionID == "" || !tokenIDRE.MatchString(nonce) {
		ui.writeOut("\r\n助手会话标识无效，已退回普通提示符。\r\n")
		return 1
	}

	ui.writeOut("\r\n")
	ui.rd.Drain()
	switch {
	case strings.ContainsAny(line, "\r\n"):
		ui.writeOut("\r\n\x1b[33m[已拦截] 行首 ：/？ 的内容包含换行，不会自动发给模型或当作 Shell 执行；请改成单行提问后回车。\x1b[0m\r\n")
		action.Kind = "done"
	case strings.HasPrefix(line, "："):
		body := strings.TrimPrefix(line, "：")
		action.Kind = "done"
		if strings.HasPrefix(body, "/") {
			ui.runExtensionOnce(body, &action)
		} else if strings.TrimSpace(body) == "" {
			ui.writeOut("\r\n提示：输入 ：你的问题 后回车提问；？ 或 ？补充 回车解释上一条命令；：/ 扩展列表；：/model 配置模型；：/theme 更换背景；：/clear 清空本窗格上下文。\r\n")
		} else {
			ui.runSubmittedTask(body, "ask", "", &action)
		}
	case strings.HasPrefix(line, "？"):
		body := strings.TrimPrefix(line, "？")
		action.Kind = "done"
		ui.runSubmittedTask(body, "diagnose", "", &action)
	default:
		body := line
		mode := opts.Mode
		if mode != "diagnose" {
			mode = "ask"
		}
		action.Kind = "done"
		if mode == "ask" && strings.TrimSpace(body) == "" {
			ui.writeOut("\r\n提示：请输入 ：你的问题 后回车。\r\n")
		} else {
			ui.runSubmittedTask(body, mode, "", &action)
		}
	}

	ui.rd.Drain()
	if opts.ActionFile != "" {
		if err := bridge.WriteAction(opts.ActionFile, action); err != nil {
			ui.writeOut("\r\n[回填动作未写入：" + redact.StripANSI(err.Error()) + "]\r\n")
			code = 1
		}
	}
	return code
}

func bridgeDirOK(p string) bool {
	if p == "" {
		return false
	}
	fi, err := os.Stat(p)
	return err == nil && fi.IsDir()
}

func readAccent(bridgeDir, fallback string, cfg config.Config) string {
	if data, err := os.ReadFile(filepath.Join(bridgeDir, "accent")); err == nil {
		s := strings.TrimSpace(string(data))
		if strings.HasPrefix(s, "#") && len(s) == 7 {
			return s
		}
	}
	if fallback != "" && strings.HasPrefix(fallback, "#") && len(fallback) == 7 {
		return fallback
	}
	if cfg.Appearance.Colors.Accent != "" {
		return cfg.Appearance.Colors.Accent
	}
	if cfg.Appearance.Scheme == "light" {
		return "#1f6feb"
	}
	return "#7dcfff"
}
