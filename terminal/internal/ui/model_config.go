package ui

import (
	"fmt"
	"os"
	"strings"

	"github.com/mattn/go-runewidth"

	"aigentum/terminal/internal/config"
	"aigentum/terminal/internal/redact"
	"aigentum/terminal/internal/skills"
)

func splitModelArgs(s string) ([]string, error) {
	var out []string
	var cur []rune
	inQuote := rune(0)
	hasToken := false
	for _, r := range s {
		if inQuote != 0 {
			if r == inQuote {
				inQuote = 0
			} else {
				cur = append(cur, r)
			}
			continue
		}
		switch r {
		case '"', '\'':
			inQuote = r
			hasToken = true
		case ' ', '\t', '\n', '\r':
			if hasToken || len(cur) > 0 {
				out = append(out, string(cur))
				cur = nil
				hasToken = false
			}
		default:
			cur = append(cur, r)
			hasToken = true
		}
	}
	if inQuote != 0 {
		return nil, fmt.Errorf("参数包含未闭合的引号")
	}
	if hasToken || len(cur) > 0 {
		out = append(out, string(cur))
	}
	return out, nil
}

func (ui *sessionUI) runModelConfig(args string) bool {
	cur := ui.cfg.Provider
	args = strings.TrimSpace(args)
	if args != "" {
		fields, err := splitModelArgs(args)
		if err != nil {
			ui.writeOut("\r\n[未保存] " + err.Error() + "\r\n")
			return false
		}
		p := config.ProviderConfig{URL: cur.URL, Model: cur.Model, APIKeyEnv: cur.APIKeyEnv}
		switch {
		case len(fields) == 1 && (strings.EqualFold(fields[0], "clear") || strings.EqualFold(fields[0], "off")):
			p.URL, p.Model = "", ""
		case len(fields) == 2 || len(fields) == 3:
			p.URL = fields[0]
			p.Model = fields[1]
			if len(fields) == 3 {
				envName, nerr := config.NormalizeEnvVarName(fields[2])
				if nerr != nil {
					ui.writeOut("\r\n[未保存] " + nerr.Error() + "\r\n")
					return false
				}
				p.APIKeyEnv = envName
			}
		default:
			ui.writeOut("\r\n[未保存] 用法：/model 回车逐项设置；或 /model <url> <模型名> [密钥环境变量名]（url 支持 /v1 基础地址或完整 /chat/completions 路径；密钥变量支持裸名、$NAME 或 %NAME%，写 none 表示免密本地服务；/model clear 关闭模型）。\r\n")
			return false
		}
		return ui.applyModelProvider(p, "")
	}

	ui.writeOut("\r\n" + ui.r.accent + "── 配置内嵌助手模型（独立于 agh，不会修改 agh 配置）──\x1b[0m\r\n")
	ui.writeOut("配置文件: " + redact.StripANSI(ui.cr.Path) + "\r\n")
	ui.writeOut("说明：密钥不写入 JSON 文件；第 3 项可填系统/用户环境变量名（直接读取），第 4 项临时密钥只在本次会话生效。\r\n")

	u, ok := ui.readModelField("1/4 接口 URL（/v1 基础地址或完整路径）", cur.URL, false)
	if !ok {
		return false
	}
	m, ok := ui.readModelField("2/4 模型名称 model", cur.Model, false)
	if !ok {
		return false
	}
	e, ok := ui.readModelEnvKeyField("3/4 密钥环境变量名", cur.APIKeyEnv)
	if !ok {
		return false
	}
	k, ok := ui.readModelField("4/4 临时密钥（可留空跳过，不写入文件，输入显示 *）", "", true)
	if !ok {
		return false
	}
	return ui.applyModelProvider(config.ProviderConfig{URL: u, Model: m, APIKeyEnv: e}, k)
}

func (ui *sessionUI) applyModelProvider(p config.ProviderConfig, sessionKey string) bool {
	res, err := config.UpdateProvider(ui.cr.Path, p)
	if err != nil {
		ui.writeOut("\r\n[未保存] " + redact.StripANSI(err.Error()) + "\r\n")
		return false
	}
	ui.cr = res
	ui.cfg = res.Config
	ui.ix = skills.NewIndex(ui.cfg.Skills.Roots)
	_, _ = ui.ix.Refresh()

	ui.writeOut("\r\n[已保存] 模型配置已更新到 " + redact.StripANSI(res.Path) + "\r\n")
	if strings.TrimSpace(sessionKey) != "" && res.Config.Provider.APIKeyEnv != "" {
		_ = os.Setenv(res.Config.Provider.APIKeyEnv, sessionKey)
	}
	if res.Enabled() {
		envName := res.Config.Provider.APIKeyEnv
		if envName == "" {
			ui.writeOut(fmt.Sprintf("当前模型：%s  接口：%s  密钥：免密（本地或无鉴权服务）\r\n", redact.StripANSI(res.Config.Provider.Model), redact.StripANSI(res.Config.Provider.URL)))
		} else {
			ui.writeOut(fmt.Sprintf("当前模型：%s  接口：%s  密钥来源：环境变量 %s\r\n", res.Config.Provider.Model, redact.StripANSI(res.Config.Provider.URL), envName))
			_, src, found := config.LookupEnvKey(envName)
			if found {
				ui.writeOut("密钥状态：已从" + src + "读取到值（密钥值不会显示或写入配置文件）。\r\n")
			} else {
				ui.writeOut("密钥状态：暂未检测到 " + envName + " 的值；可先在 Windows 用户/系统环境变量中设置 " + envName + "，或按上一步第 4 项重新输入临时密钥。\r\n")
			}
		}
	} else {
		ui.writeOut("当前模型未启用：普通终端和离线 Skill 搜索仍可正常使用。\r\n")
	}
	if strings.TrimSpace(sessionKey) != "" && res.Config.Provider.APIKeyEnv != "" {
		ui.writeOut("临时密钥已注入本次会话对应环境变量（未写入磁盘）；如需长期使用请将其设为 Windows 用户/系统环境变量 " + res.Config.Provider.APIKeyEnv + "。\r\n")
	}
	ui.writeOut("已处理模型配置并返回普通 Shell 提示符；提问请直接输入 ：你的问题 后回车。\r\n")
	return true
}

// filterEnvKeyCandidates 按当前输入过滤候选环境变量名（支持输入 $NAME / %NAME% 时去掉符号匹配）。
func filterEnvKeyCandidates(cands []config.EnvKeyCandidate, input string) []config.EnvKeyCandidate {
	q := strings.TrimSpace(input)
	q = strings.Trim(q, "$%{}")
	q = strings.ToLower(strings.TrimSpace(q))
	if q == "" || q == "none" {
		return cands
	}
	out := make([]config.EnvKeyCandidate, 0, len(cands))
	for _, c := range cands {
		if strings.Contains(strings.ToLower(c.Name), q) {
			out = append(out, c)
		}
	}
	return out
}

// readModelEnvKeyField 输入密钥环境变量名：支持直接输入系统/用户环境变量名、候选列表 Tab 补全与实时来源提示。
func (ui *sessionUI) readModelEnvKeyField(label, initial string) (string, bool) {
	const maxCandRows = 4

	cands := config.ListKeyEnvCandidates(initial)
	cols := 80
	if ui.r != nil && ui.r.cols > 0 {
		cols = ui.r.cols
	}
	maxW := cols - 4
	if maxW < 24 {
		maxW = 24
	}
	fit := func(s string) string {
		s = redact.StripANSI(s)
		return runewidth.Truncate(s, maxW, "…")
	}

	val := []rune(initial)
	pos := len(val)
	selIdx := 0
	enterErr := ""
	blockRows := 0

	render := func() {
		filtered := filterEnvKeyCandidates(cands, string(val))
		if len(filtered) == 0 {
			selIdx = 0
		} else {
			if selIdx < 0 {
				selIdx = 0
			}
			if selIdx >= len(filtered) {
				selIdx = len(filtered) - 1
			}
		}

		r := []rune(val)
		if pos > len(r) {
			pos = len(r)
		}
		if pos < 0 {
			pos = 0
		}
		left := string(r[:pos])
		right := string(r[pos:])
		prefix := label + ": "
		prefixW := runewidth.StringWidth(prefix)
		left = runewidth.Truncate(left, maxW-prefixW-4, "")
		usedW := prefixW + runewidth.StringWidth(left)
		right = runewidth.Truncate(right, maxW-usedW-2, "")
		inputLine := fit(prefix + left + right)
		cursorCol := runewidth.StringWidth(prefix) + runewidth.StringWidth(left)

		var statusLine string
		norm, nerr := config.NormalizeEnvVarName(string(val))
		switch {
		case enterErr != "":
			statusLine = "提示：请输入有效的环境变量名（none 或留空免密），或按 Tab 选下方候选"
		case nerr != nil:
			statusLine = "检查未通过：变量名格式不对（字母/数字/下划线，不以数字开头）"
		case norm == "":
			statusLine = "状态：免密模式（不会读取环境变量密钥）"
		default:
			_, src, ok := config.LookupEnvKey(norm)
			if ok {
				statusLine = "状态：已检测到 " + norm + "（来自" + src + "，密钥值已隐藏）"
			} else {
				statusLine = "状态：暂未检测到 " + norm + " 的值（可继续输入系统环境变量名，或按 Tab 选候选）"
			}
		}

		hintLine := "操作：直接输入环境变量名 | Tab 选候选 | ↑/↓ 移动 | none 免密 | Ctrl+U 清空"
		listTitle := "系统/用户环境变量候选（共 " + fmt.Sprint(len(filtered)) + " 个匹配，值不显示）："

		lines := []string{inputLine, fit(statusLine), fit(hintLine), fit(listTitle)}
		start := 0
		if selIdx >= maxCandRows {
			start = selIdx - maxCandRows + 1
		}
		for i := 0; i < maxCandRows; i++ {
			idx := start + i
			if idx < len(filtered) {
				c := filtered[idx]
				marker := "  "
				if idx == selIdx {
					marker = "> "
				}
				state := "未设值"
				if c.IsSet {
					state = "已设置"
				}
				lines = append(lines, fit(fmt.Sprintf("%s%s（%s，%s）", marker, c.Name, c.Source, state)))
			} else {
				lines = append(lines, "")
			}
		}

		blockRows = len(lines)
		var b strings.Builder
		b.WriteString("\r")
		for i, ln := range lines {
			b.WriteString(ln + "\x1b[K")
			if i < len(lines)-1 {
				b.WriteString("\r\n")
			}
		}
		b.WriteString(fmt.Sprintf("\x1b[%dA", blockRows-1))
		b.WriteString(fmt.Sprintf("\r\x1b[%dG", cursorCol+1))
		ui.writeOut(b.String())
	}

	exitBelow := func() {
		if blockRows > 0 {
			ui.writeOut(fmt.Sprintf("\r\x1b[%dB\r\n", blockRows-1))
		}
	}

	ui.writeOut("\r\n" + label + "（可填系统或用户环境变量名）\r\n")
	render()
	for {
		ev := ui.rd.Next(ui.ctx)
		switch ev.Kind {
		case EvEnter:
			norm, nerr := config.NormalizeEnvVarName(string(val))
			if nerr != nil {
				enterErr = nerr.Error()
				render()
				continue
			}
			exitBelow()
			return norm, true
		case EvEsc, EvCtrlC, EvEOF:
			exitBelow()
			ui.writeOut("\r\n已取消模型配置，未修改文件。\r\n")
			return "", false
		case EvTab:
			filtered := filterEnvKeyCandidates(cands, string(val))
			if len(filtered) > 0 {
				if selIdx >= 0 && selIdx < len(filtered) {
					val = []rune(filtered[selIdx].Name)
					pos = len(val)
					enterErr = ""
					render()
				}
			}
			continue
		case EvUp:
			filtered := filterEnvKeyCandidates(cands, string(val))
			if len(filtered) > 0 {
				selIdx = (selIdx - 1 + len(filtered)) % len(filtered)
				enterErr = ""
				render()
			}
			continue
		case EvDown:
			filtered := filterEnvKeyCandidates(cands, string(val))
			if len(filtered) > 0 {
				selIdx = (selIdx + 1) % len(filtered)
				enterErr = ""
				render()
			}
			continue
		}

		changed := false
		switch ev.Kind {
		case EvRune:
			if ev.Rune >= 32 || ev.Rune == '\t' {
				val = append(append(append([]rune{}, val[:pos]...), ev.Rune), val[pos:]...)
				pos++
				changed = true
			}
		case EvPaste:
			txt := strings.NewReplacer("\r", "", "\n", " ").Replace(ev.Text)
			add := []rune(txt)
			val = append(append(append([]rune{}, val[:pos]...), add...), val[pos:]...)
			pos += len(add)
			changed = true
		case EvBackspace:
			if pos > 0 {
				val = append(append([]rune{}, val[:pos-1]...), val[pos:]...)
				pos--
				changed = true
			}
		case EvDelete:
			if pos < len(val) {
				val = append(append([]rune{}, val[:pos]...), val[pos+1:]...)
				changed = true
			}
		case EvLeft:
			if pos > 0 {
				pos--
			}
		case EvRight:
			if pos < len(val) {
				pos++
			}
		case EvHome:
			pos = 0
		case EvEnd:
			pos = len(val)
		case EvCtrlU:
			val = nil
			pos = 0
			changed = true
		}
		if changed {
			enterErr = ""
			selIdx = 0
		}
		render()
	}
}

func (ui *sessionUI) readModelField(label, initial string, secret bool) (string, bool) {
	val := []rune(initial)
	pos := len(val)
	render := func() {
		shown := string(val)
		if secret {
			shown = strings.Repeat("*", len(val))
		}
		// Render cursor position via simple prefix redraw so editing is predictable.
		r := []rune(shown)
		visPos := pos
		if visPos > len(r) {
			visPos = len(r)
		}
		left := string(r[:visPos])
		right := string(r[visPos:])
		ui.writeOut("\r\x1b[2K" + label + ": " + left + right)
		if len(right) > 0 {
			ui.writeOut(fmt.Sprintf("\x1b[%dD", runewidth.StringWidth(right)))
		}
	}
	ui.writeOut("\r\n" + label + "\r\n")
	render()
	for {
		ev := ui.rd.Next(ui.ctx)
		switch ev.Kind {
		case EvEnter:
			ui.writeOut("\r\n")
			return string(val), true
		case EvEsc, EvCtrlC, EvEOF:
			ui.writeOut("\r\n已取消模型配置，未修改文件。\r\n")
			return "", false
		case EvRune:
			if ev.Rune >= 32 || ev.Rune == '\t' {
				val = append(append(append([]rune{}, val[:pos]...), ev.Rune), val[pos:]...)
				pos++
			}
			render()
		case EvPaste:
			txt := strings.NewReplacer("\r", "", "\n", " ").Replace(ev.Text)
			add := []rune(txt)
			val = append(append(append([]rune{}, val[:pos]...), add...), val[pos:]...)
			pos += len(add)
			render()
		case EvBackspace:
			if pos > 0 {
				val = append(append([]rune{}, val[:pos-1]...), val[pos:]...)
				pos--
			}
			render()
		case EvDelete:
			if pos < len(val) {
				val = append(append([]rune{}, val[:pos]...), val[pos+1:]...)
			}
			render()
		case EvLeft:
			if pos > 0 {
				pos--
			}
			render()
		case EvRight:
			if pos < len(val) {
				pos++
			}
			render()
		case EvHome:
			pos = 0
			render()
		case EvEnd:
			pos = len(val)
			render()
		case EvCtrlU:
			val = nil
			pos = 0
			render()
		}
	}
}
