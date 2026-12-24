package ui

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/mattn/go-runewidth"

	"aigentum/terminal/internal/bridge"
	"aigentum/terminal/internal/config"
	"aigentum/terminal/internal/redact"
	"aigentum/terminal/internal/skills"
)

type pickRow struct {
	id    string
	label string
}

// runExtensionOnce 处理 ： 后紧跟 / 的回车指令：/model、/clear、/skill- 以及一次性扩展/Skill 选择器。
func (ui *sessionUI) runExtensionOnce(body string, action *bridge.Action) {
	s := strings.TrimLeft(strings.TrimPrefix(body, "/"), " \t")
	if s == "" {
		ui.pickExtensionHub(action)
		return
	}
	tokEnd := strings.IndexAny(s, " \t")
	tok, rest := s, ""
	if tokEnd >= 0 {
		tok = s[:tokEnd]
		rest = strings.TrimLeft(s[tokEnd:], " \t")
	}
	action.Kind = "done"

	switch {
	case strings.EqualFold(tok, "theme"):
		ui.runTheme(rest)
	case strings.EqualFold(tok, "model"):
		ui.runModelConfig(rest)
	case strings.EqualFold(tok, "clear") && rest == "":
		ui.ctxStore.clear()
		ui.writeOut("\x1b[2m[已清空本窗格助手上下文，后续提问不再携带此前对话。]\x1b[0m\r\n")
	case strings.EqualFold(tok, "skill"):
		ui.handleSkillEntry("", "", action)
	case strings.HasPrefix(strings.ToLower(s), "skill-"):
		sr := strings.TrimLeft(s[len("skill-"):], " \t")
		kw, args := "", ""
		if idx := strings.IndexAny(sr, " \t"); idx >= 0 {
			kw = sr[:idx]
			args = strings.TrimLeft(sr[idx:], " \t")
		} else {
			kw = sr
		}
		ui.handleSkillEntry(kw, args, action)
	default:
		safeTok := runewidth.Truncate(plainSingleLine(redact.StripANSI(tok)), 40, "…")
		ui.writeOut("\x1b[33m[未知扩展] /" + safeTok + "\x1b[0m\r\n")
		ui.writeOut("可用扩展：：/skill-关键词 匹配全局 Skill；：/model 配置模型；：/theme 更换背景；：/clear 清空本窗格上下文；输入 ：/ 回车打开扩展列表。\r\n")
	}
}

func (ui *sessionUI) runTheme(input string) {
	if input == "" {
		current := ui.cfg.Appearance.BackgroundImage
		if video := ui.cfg.Appearance.BackgroundVideo; video != "" {
			current = video
		}
		if current == "" {
			current = "跟随配色方案"
		}
		ui.writeOut("当前背景：" + plainSingleLine(current) + "\r\n")
		var ok bool
		input, ok = ui.miniInput("输入本地图片、GIF 或视频路径，clear 恢复默认，Esc 取消", "")
		if !ok || strings.TrimSpace(input) == "" {
			return
		}
	}
	ctx, cancel := context.WithCancel(ui.ctx)
	defer cancel()
	res, err := config.UpdateBackgroundContext(ctx, ui.cr.Path, ui.cwd, input, func() {
		ui.writeOut("\x1b[2m[正在检查视频，Esc 或 Ctrl+C 取消]\x1b[0m\r\n")
		go func() {
			for {
				ev := ui.rd.Next(ctx)
				switch ev.Kind {
				case EvEsc, EvCtrlC:
					cancel()
					return
				case EvEOF:
					return
				}
			}
		}()
	})
	if errors.Is(err, context.Canceled) {
		ui.writeOut("[已取消视频检查，背景未更改]\r\n")
		return
	}
	if err != nil {
		ui.writeOut("\x1b[33m[未更换背景] " + plainSingleLine(err.Error()) + "\x1b[0m\r\n")
		return
	}
	if video := res.Config.Appearance.BackgroundVideo; video != "" {
		ui.writeOut("[已设置视频背景，静音循环播放] " + plainSingleLine(video) + "\r\n")
	} else if res.Config.Appearance.BackgroundImage == "" {
		ui.writeOut("[已恢复默认背景]\r\n")
	} else {
		ui.writeOut("[已设置本地背景] " + plainSingleLine(res.Config.Appearance.BackgroundImage) + "\r\n")
	}
}

func (ui *sessionUI) exactSkills(kw string) []skills.Skill {
	var out []skills.Skill
	for _, sk := range ui.ix.Current() {
		if strings.EqualFold(sk.Name, kw) {
			out = append(out, sk)
		}
	}
	return out
}

func (ui *sessionUI) handleSkillEntry(kw, args string, action *bridge.Action) {
	_, _ = ui.ix.Refresh()
	if kw != "" {
		exact := ui.exactSkills(kw)
		if len(exact) == 1 {
			ui.runSubmittedTask(args, "ask", exact[0].ID, action)
			return
		}
	}
	sel, ok := ui.pickSkillOnce(kw)
	if !ok || sel == nil {
		ui.writeOut("\x1b[2m[已退出 Skill 选择，未发送模型请求]\x1b[0m\r\n")
		action.Kind = "done"
		return
	}
	ui.finishChosenSkill(sel, args, action)
}

func (ui *sessionUI) finishChosenSkill(sel *skills.Skill, args string, action *bridge.Action) {
	if strings.TrimSpace(args) != "" {
		ui.runSubmittedTask(args, "ask", sel.ID, action)
		return
	}
	name := redact.StripANSI(sel.Name)
	src := redact.StripANSI(sel.Source)
	ui.writeOut("\x1b[2m[已选 Skill：" + name + "（" + src + "）；已把 ：/skill-" + name + " 填到下一条命令行，补参数后回车（也可直接回车无参运行，Ctrl+U 清空）]\x1b[0m\r\n")
	action.Kind = "fill"
	action.Text = "：/skill-" + sel.Name + " "
}

func (ui *sessionUI) pickExtensionHub(action *bridge.Action) {
	all := []pickRow{
		{id: "skill", label: "/skill-   匹配全局 Skill（打开一次性候选列表）"},
		{id: "model", label: "/model    配置内嵌助手模型（接口 URL / 模型 / 密钥环境变量）"},
		{id: "clear", label: "/clear    清空本窗格最近对话上下文"},
		{id: "theme", label: "/theme    更换背景（图片、GIF 或视频）"},
	}
	id, ok := ui.pickListOnce("选择扩展指令", "", true, func(q string) []pickRow {
		q = strings.ToLower(strings.TrimSpace(strings.TrimPrefix(q, "/")))
		if q == "" {
			return all
		}
		var out []pickRow
		for _, it := range all {
			if strings.Contains(strings.ToLower(it.label), q) {
				out = append(out, it)
			}
		}
		return out
	})
	action.Kind = "done"
	if !ok {
		ui.writeOut("\x1b[2m[已退出扩展选择，未发送模型请求]\x1b[0m\r\n")
		return
	}
	switch id {
	case "theme":
		ui.runTheme("")
	case "model":
		ui.runModelConfig("")
	case "clear":
		ui.ctxStore.clear()
		ui.writeOut("\x1b[2m[已清空本窗格助手上下文]\x1b[0m\r\n")
	case "skill":
		_, _ = ui.ix.Refresh()
		sel, ok2 := ui.pickSkillOnce("")
		if !ok2 || sel == nil {
			ui.writeOut("\x1b[2m[已退出 Skill 选择，未发送模型请求]\x1b[0m\r\n")
			return
		}
		ui.finishChosenSkill(sel, "", action)
	}
}

func (ui *sessionUI) pickSkillOnce(initialQuery string) (*skills.Skill, bool) {
	id, ok := ui.pickListOnce("选择全局 Skill（同名按来源区分，按 ID 绑定）", initialQuery, true, func(q string) []pickRow {
		ms := ui.ix.Match(q, 0)
		out := make([]pickRow, 0, len(ms))
		for _, sk := range ms {
			label := runewidth.FillRight(redact.StripANSI(sk.Name), 18) + " [" + redact.StripANSI(sk.Source) + "] " + plainSingleLine(sk.Description)
			out = append(out, pickRow{id: sk.ID, label: label})
		}
		return out
	})
	if !ok {
		return nil, false
	}
	sk, found := ui.ix.FindByID(id)
	if !found {
		return nil, false
	}
	return sk, true
}

// Keep the picker out of shell scrollback. Absolute row positions work even
// when a font or a wide character takes more cells than runewidth predicts.
func (ui *sessionUI) pickListOnce(title, initialQuery string, queryEditable bool, source func(string) []pickRow) (id string, ok bool) {
	query, sel := initialQuery, 0
	items := source(query)
	var previous []string
	var previousCols, previousRows int
	var picked string
	ui.rd.Drain()
	ui.writeOut("\x1b[?1049h\x1b[?25l\x1b[?7l")
	defer func() {
		ui.writeOut("\x1b[?7h\x1b[?25h\x1b[?1049l")
		if ok {
			ui.writeOut("已选择：" + runewidth.Truncate(plainSingleLine(picked), 120, "…") + "\r\n")
		}
	}()
	for {
		cols, rows := terminalSize(ui.in, ui.out, ui.r.cols, ui.r.maxRows)
		var b strings.Builder
		if cols != previousCols || rows != previousRows {
			b.WriteString("\x1b[H\x1b[2J")
			previous = nil
			previousCols, previousRows = cols, rows
		}
		lines := pickerLines(title, query, items, sel, cols, rows)
		for i, line := range lines {
			if i >= len(previous) || previous[i] != line {
				fmt.Fprintf(&b, "\x1b[%d;1H\x1b[2K%s", i+1, line)
			}
		}
		previous = lines
		if b.Len() > 0 {
			ui.writeOut(b.String())
		}

		ev := ui.rd.Next(ui.ctx)
		if ui.ctx.Err() != nil {
			return "", false
		}
		switch ev.Kind {
		case EvUp, EvDown:
			if len(items) > 0 {
				step := 1
				if ev.Kind == EvUp {
					step = -1
				}
				sel = (sel + step + len(items)) % len(items)
			}
		case EvEnter, EvTab:
			if len(items) > 0 {
				picked = items[sel].label
				return items[sel].id, true
			}
		case EvEsc, EvCtrlC, EvEOF:
			return "", false
		case EvBackspace, EvRune, EvPaste:
			if !queryEditable {
				continue
			}
			switch {
			case ev.Kind == EvBackspace && query != "":
				rs := []rune(query)
				query = string(rs[:len(rs)-1])
			case ev.Kind == EvRune && ev.Rune >= 32 && ev.Rune != 127:
				query += string(ev.Rune)
			case ev.Kind == EvPaste:
				query += plainSingleLine(redact.StripANSI(ev.Text))
			default:
				continue
			}
			sel = 0
			items = source(query)
		}
	}
}

func pickerLines(title, query string, items []pickRow, sel, cols, rows int) []string {
	width := max(1, cols-1)
	fit := func(s string) string {
		return runewidth.Truncate(plainSingleLine(redact.StripANSI(s)), width, "…")
	}
	header := min(2, max(0, rows-1))
	count := min(8, max(1, rows-header))
	lines := make([]string, header+count)
	if header > 0 {
		top := fmt.Sprintf("匹配 %d", len(items))
		if query != "" {
			top += "  过滤: " + query
		}
		lines[0] = fit(top + "  " + title)
	}
	if header > 1 {
		lines[1] = fit("一次性选择  ↑↓ 移动  Enter/Tab 选定  Esc 退出  输入过滤  Backspace 删字")
	}
	start := max(0, sel-count+1)
	for i, item := range items[start:min(len(items), start+count)] {
		marker := "  "
		if start+i == sel {
			marker = "> "
		}
		lines[header+i] = fit(marker + item.label)
	}
	if len(items) == 0 {
		lines[header] = fit("  （无匹配项）可修改过滤词或按 Esc 退出")
	}
	return lines
}
