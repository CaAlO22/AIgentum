package main

import (
	"encoding/base64"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"aigentum/terminal/internal/bridge"
	"aigentum/terminal/internal/config"
	"aigentum/terminal/internal/testfake"
)

type diagOutcome struct {
	kind     string // shell / previewMenu / missingMenu / timeoutMenu / timeout
	httpFrom int
	httpNow  int
	lastReq  []byte
	screen   string
	err      error
}

func openFirstReadyPane(g *guiInst, timeout time.Duration) (*guiPane, error) {
	p, err := g.firstPane()
	if err != nil {
		return nil, err
	}
	if err := p.waitFor(g.ps1, timeout); err != nil {
		return nil, fmt.Errorf("首次 shell 提示符未出现: %w", err)
	}
	if err := p.waitShellIdle(timeout); err != nil {
		return nil, err
	}
	return p, nil
}

func launchReady(c *caseCtx, tag string, cfg config.Config, cwd string, extraEnv map[string]string) (*guiInst, *guiPane, error) {
	return launchReadyOpts(c, tag, guiLaunchOpts{
		cfg: cfg, cwd: cwd, cwdExplicit: cwd != "", extraEnv: extraEnv,
	})
}

func launchReadyOpts(c *caseCtx, tag string, o guiLaunchOpts) (*guiInst, *guiPane, error) {
	if o.homeRoot == "" {
		o.homeRoot = c.newHome(tag)
	}
	if o.cwd != "" {
		o.cwdExplicit = true
	}
	g, err := c.launch(o)
	if err != nil {
		return nil, nil, err
	}
	p, err := openFirstReadyPane(g, 25*time.Second)
	if err != nil {
		return g, nil, err
	}
	return g, p, nil
}

func mergeEnv(base map[string]string, extra map[string]string) map[string]string {
	out := map[string]string{}
	for k, v := range base {
		out[k] = v
	}
	for k, v := range extra {
		out[k] = v
	}
	return out
}

// runDiagnoseFlow 在普通提示行回车提交 ？/？补充 发起一次性诊断，按 menuKeys 顺序处理途中出现的确认菜单（y/d/f/m/esc），
// 直到回到 shell 提示符或停在某个需要调用方判断的菜单（menuKeys 用尽）。
func runDiagnoseFlow(p *guiPane, srv *testfake.Server, supplement string, menuKeys []string, timeout time.Duration) diagOutcome {
	out := diagOutcome{httpFrom: srv.Count()}
	var seq []string
	seq = append(seq, menuKeys...)
	// 新交互：？ 或 ？补充 在普通提示行作为整行回车提交，ag __exec 一次性诊断并在结束后回 Shell。
	if err := p.sendRaw("？" + supplement + "\r"); err != nil {
		out.err = err
		return out
	}
	time.Sleep(120 * time.Millisecond)

	deadline := time.Now().Add(timeout)
	var lastAction time.Time
	prevMenuKind := ""
	taskStarted := false
	for time.Now().Before(deadline) {
		plain, _ := p.text(false)
		out.screen = plain
		out.httpNow = srv.Count()
		curMenu := ""
		// 只匹配屏幕当前活跃尾部（最后一个提示符或“选择:”行之后），
		// 避免旧菜单残留在可见缓冲区被误判为当前菜单。
		tailStart := 0
		if idx := strings.LastIndex(plain, p.g.ps1); idx >= 0 {
			tailStart = idx + len(p.g.ps1)
		}
		if idx := strings.LastIndex(plain, "选择:"); idx >= 0 && idx+len("选择:") > tailStart {
			tailStart = idx + len("选择:")
		}
		compact := compactScreenText(plain[tailStart:])
		if strings.Contains(compact, "以下脱敏/裁剪后的内容将随诊断发送") ||
			(strings.Contains(compact, "[Y]确认发送以上内容") && strings.Contains(compact, "[D]删减：不带命令输出")) {
			curMenu = "previewMenu"
		} else if strings.Contains(compact, "上一条命令输出读取超时或不可用") ||
			strings.Contains(compact, "[F]仅发送命令、目录、退出码") {
			curMenu = "timeoutMenu"
		} else if strings.Contains(compact, "缺少上下文时不会静默上传屏幕") {
			curMenu = "missingMenu"
		}
		if curMenu != "" || strings.Contains(compact, "正在读取上一条命令输出") ||
			strings.Contains(compact, "已取消诊断") || strings.Contains(compact, "[未完成]") ||
			strings.Contains(compact, "已拦截") || srv.Count() > out.httpFrom {
			taskStarted = true
		}
		if curMenu != "" {
			out.kind = curMenu
			if curMenu != prevMenuKind {
				prevMenuKind = curMenu
				// 新菜单出现：若仍有脚本按键则等待消抖后按下，否则交还调用方。
				lastAction = time.Time{}
			}
			if len(seq) > 0 {
				if time.Since(lastAction) > 250*time.Millisecond {
					key := seq[0]
					seq = seq[1:]
					lastAction = time.Now()
					switch key {
					case "esc":
						_ = p.sendEsc()
					default:
						_ = p.sendRaw(key)
					}
					time.Sleep(150 * time.Millisecond)
					continue
				}
				time.Sleep(80 * time.Millisecond)
				continue
			}
			// seq 为空：若刚按过键（3s 内）继续等待菜单消失或进入下一阶段；否则交还当前菜单。
			if lastAction.IsZero() || time.Since(lastAction) > 3*time.Second {
				out.screen = plain
				out.lastReq = lastRequest(srv)
				out.httpNow = srv.Count()
				return out
			}
		} else {
			prevMenuKind = ""
			out.kind = ""
			// 只在见到本次诊断确实启动过（HTTP 已发出/进入读取或菜单/明确取消）且回到提示符后才判完成；
			// 避免 ? 刚提交、ag __exec 首帧未出时拿残留提示符提前返回 shell（导致 0 HTTP 误报）。
			if p.shellIdle(plain) && taskStarted {
				out.kind = "shell"
				out.screen = plain
				out.httpNow = srv.Count()
				out.lastReq = lastRequest(srv)
				return out
			}
		}
		time.Sleep(160 * time.Millisecond)
	}
	out.httpNow = srv.Count()
	out.lastReq = lastRequest(srv)
	if out.kind == "" {
		out.kind = "timeout"
	}
	out.err = fmt.Errorf("诊断流程未按预期收敛，最后状态 kind=%s，屏幕尾部:\n%s", out.kind, tailStr(out.screen, 1500))
	return out
}

func lastRequest(srv *testfake.Server) []byte {
	if srv == nil {
		return nil
	}
	reqs := srv.Requests()
	if len(reqs) == 0 {
		return nil
	}
	return reqs[len(reqs)-1]
}

// injectUserVarOSC 通过后台延迟子进程直接向 pane 的 /dev/tty 写 OSC SetUserVar（避免 precmd 覆盖）。
func injectUserVarOSC(p *guiPane, name, value string) error {
	token := base64.StdEncoding.EncodeToString([]byte(value))
	// 先跑一次普通命令确保当前处于空闲提示符后再调度延迟写入。
	cmd := fmt.Sprintf("( sleep 0.8; printf '\\033]1337;SetUserVar=%s=%s\\007' > /dev/tty ) >/dev/null 2>&1 &", name, token)
	return p.sendRaw(cmd + "\r")
}

func compactScreenText(s string) string {
	return strings.Map(func(r rune) rune {
		switch r {
		case ' ', '\n', '\r', '\t':
			return -1
		}
		return r
	}, s)
}

// emitRawOSC 由后台子进程延迟直接向 /dev/tty 输出任意字节（base64 传输避免控制字符被 readline 吞掉）。
func emitRawOSC(p *guiPane, rawOSC string) error {
	b64 := base64.StdEncoding.EncodeToString([]byte(rawOSC))
	cmd := fmt.Sprintf("( sleep 0.8; printf '%%s' '%s' | base64 -d > /dev/tty ) >/dev/null 2>&1 &", b64)
	return p.sendRaw(cmd + "\r")
}

func readShellHistory(c *caseCtx, p *guiPane) (string, error) {
	outFile := filepath.ToSlash(filepath.Join(c.pe.scratch, strings.ToLower(c.id)+"-history-"+fmt.Sprint(time.Now().UnixNano())+".txt"))
	if _, err := p.runShell(fmt.Sprintf("fc -ln -80 > %s", shq(outFile)), 15*time.Second); err != nil {
		return "", err
	}
	b, err := os.ReadFile(outFile)
	return string(b), err
}

func ptrInt(v int) *int { return &v }

var _ = bridge.CaptureComplete
