package bridge

import (
	"strings"

	"aigentum/terminal/internal/skills"
)

type InputState struct {
	Mode            string   `json:"mode"` // shell, ask, diagnose, ext, pick, pending
	Body            string   `json:"body"`
	Query           string   `json:"query"`
	ExtQuery        string   `json:"ext_query,omitempty"`
	Buffer          string   `json:"buffer"`
	Cursor          int      `json:"cursor"` // rune index in Body
	Selected        int      `json:"selected"`
	PopupOpen       bool     `json:"popup_open"`
	PendingPaste    bool     `json:"pending_paste"`
	PendingMode     string   `json:"pending_mode,omitempty"`
	ChosenSkillID   string   `json:"chosen_skill_id,omitempty"`
	Hint            string   `json:"hint,omitempty"`
	Submitted       bool     `json:"submitted"`
	ModelConfig     bool     `json:"model_config,omitempty"`
	ModelConfigArgs string   `json:"model_config_args,omitempty"`
	MatchIDs        []string `json:"-"`
}

type ExtItem struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Desc string `json:"desc"`
}

var extCatalog = []ExtItem{
	{ID: "skill", Name: "/skill-", Desc: "匹配全局 Skill（补全 /skill- 后继续输入关键词）"},
	{ID: "model", Name: "/model", Desc: "配置内嵌助手的模型接口与模型名称"},
}

func NewInputState(initial string) *InputState {
	return &InputState{Mode: "shell", Buffer: initial}
}

func (s *InputState) prefix() string {
	if s.Mode == "diagnose" || (s.Mode == "pending" && s.PendingMode == "diagnose") {
		return "？"
	}
	return "："
}

func (s *InputState) effectiveMode() string {
	if s.Mode == "pending" && s.PendingMode != "" {
		return s.PendingMode
	}
	return s.Mode
}

func (s *InputState) syncMatches(ix *skills.Index) {
	s.MatchIDs = s.MatchIDs[:0]
	if s.Mode != "pick" || ix == nil {
		return
	}
	for _, sk := range ix.Match(s.Query, 0) {
		s.MatchIDs = append(s.MatchIDs, sk.ID)
	}
}

func (s *InputState) Matches(ix *skills.Index) []string {
	if ix == nil {
		return nil
	}
	found := ix.Match(s.Query, 0)
	out := make([]string, 0, len(found))
	for _, sk := range found {
		out = append(out, sk.Name)
	}
	return out
}

func (s *InputState) ExtMatches() []ExtItem {
	q := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(s.ExtQuery, "/")))
	out := make([]ExtItem, 0, len(extCatalog))
	for _, it := range extCatalog {
		if q == "" {
			out = append(out, it)
			continue
		}
		name := strings.ToLower(strings.TrimPrefix(it.Name, "/"))
		if strings.HasPrefix(name, q) || strings.Contains(name, q) || strings.Contains(strings.ToLower(it.Desc), q) {
			out = append(out, it)
		}
	}
	return out
}

func (s *InputState) SelectedExt() *ExtItem {
	m := s.ExtMatches()
	if len(m) == 0 {
		return nil
	}
	if s.Selected < 0 || s.Selected >= len(m) {
		s.Selected = 0
	}
	it := m[s.Selected]
	return &it
}

func tokenEnd(body string) int {
	r := []rune(body)
	for i, ch := range r {
		if ch == ' ' || ch == '\t' || ch == '\n' {
			return i
		}
	}
	return len(r)
}

func resolveSkillTokenID(ix *skills.Index, name string) string {
	if ix == nil || name == "" {
		return ""
	}
	sk, _, err := ix.ResolveExplicit("/skill-" + name)
	if err != nil || sk == nil {
		return ""
	}
	return sk.ID
}

func (s *InputState) recomputeMode(ix *skills.Index) {
	eff := s.effectiveMode()
	if eff == "diagnose" {
		s.Mode = "diagnose"
		s.PopupOpen = false
		s.Buffer = s.prefix() + s.Body
		s.syncMatches(ix)
		return
	}
	if strings.HasPrefix(s.Body, "/") {
		r := []rune(s.Body)
		stop := tokenEnd(s.Body)
		tokenStr := string(r[:stop])
		if strings.HasPrefix(tokenStr, "/skill-") {
			namePart := strings.TrimPrefix(tokenStr, "/skill-")
			if s.ChosenSkillID != "" && s.Cursor > stop {
				s.Mode = "ask"
				s.PopupOpen = false
			} else if s.Cursor > stop {
				s.ChosenSkillID = resolveSkillTokenID(ix, namePart)
				s.Mode = "ask"
				s.PopupOpen = false
			} else {
				s.ChosenSkillID = ""
				s.Mode = "pick"
				s.Query = namePart
				s.PopupOpen = true
				s.Selected = 0
			}
		} else {
			if s.ChosenSkillID != "" && s.Cursor > stop {
				// Retain an already-bound candidate selection while editing its arguments.
				s.Mode = "ask"
				s.PopupOpen = false
			} else {
				s.ChosenSkillID = ""
				s.Mode = "ext"
				s.ExtQuery = strings.TrimPrefix(tokenStr, "/")
				s.PopupOpen = true
				s.Selected = 0
			}
		}
	} else {
		s.Mode = "ask"
		s.PopupOpen = false
	}
	s.Buffer = s.prefix() + s.Body
	s.syncMatches(ix)
}

func (s *InputState) insertString(text string) {
	r := []rune(s.Body)
	if s.Cursor < 0 || s.Cursor > len(r) {
		s.Cursor = len(r)
	}
	add := []rune(text)
	nr := make([]rune, 0, len(r)+len(add))
	nr = append(nr, r[:s.Cursor]...)
	nr = append(nr, add...)
	nr = append(nr, r[s.Cursor:]...)
	s.Body = string(nr)
	s.Cursor += len(add)
}

func (s *InputState) TypeText(text string, ix *skills.Index) {
	for _, r := range text {
		s.TypeRune(r, ix)
	}
}

func (s *InputState) TypeRune(r rune, ix *skills.Index) {
	switch s.Mode {
	case "shell":
		if s.Buffer == "" && (r == '：' || r == '？') {
			if r == '：' {
				s.Mode = "ask"
			} else {
				s.Mode = "diagnose"
			}
			s.Body = ""
			s.Cursor = 0
			s.Buffer = string(r)
			return
		}
		s.Buffer += string(r)
	case "ask", "diagnose", "ext", "pick", "pending":
		if s.Mode == "pending" {
			s.Mode = s.effectiveMode()
		}
		s.insertString(string(r))
		s.Hint = ""
		s.recomputeMode(ix)
	}
}

func (s *InputState) Backspace(ix *skills.Index) {
	switch s.Mode {
	case "shell":
		r := []rune(s.Buffer)
		if len(r) > 0 {
			s.Buffer = string(r[:len(r)-1])
		}
	case "ask", "diagnose", "ext", "pick", "pending":
		r := []rune(s.Body)
		if len(r) == 0 {
			s.CtrlC()
			return
		}
		if s.Cursor <= 0 {
			return
		}
		if s.Cursor > len(r) {
			s.Cursor = len(r)
		}
		s.Body = string(append(append([]rune{}, r[:s.Cursor-1]...), r[s.Cursor:]...))
		s.Cursor--
		if s.Mode == "pending" {
			s.Mode = s.effectiveMode()
		}
		s.Hint = ""
		s.recomputeMode(ix)
	}
}

func (s *InputState) MoveLeft() {
	if s.Mode == "shell" || s.Cursor <= 0 {
		return
	}
	s.Cursor--
	if s.ChosenSkillID != "" && s.Cursor <= tokenEnd(s.Body) {
		s.recomputeMode(nil)
	}
}

func (s *InputState) MoveRight() {
	if s.Mode == "shell" || s.Cursor >= len([]rune(s.Body)) {
		return
	}
	s.Cursor++
}

func (s *InputState) Escape() {
	if (s.Mode == "pick" || s.Mode == "ext") && s.PopupOpen {
		s.PopupOpen = false
		return
	}
	s.CtrlC()
}

func (s *InputState) CtrlC() {
	s.Mode = "shell"
	s.Body = ""
	s.Buffer = ""
	s.Cursor = 0
	s.PopupOpen = false
	s.PendingPaste = false
	s.PendingMode = ""
	s.ChosenSkillID = ""
	s.Hint = ""
	s.Query = ""
	s.ExtQuery = ""
	s.ModelConfig = false
	s.ModelConfigArgs = ""
}

func (s *InputState) Paste(text string, ix *skills.Index) {
	if s.Mode == "shell" {
		if s.Buffer == "" && (strings.HasPrefix(text, "：") || strings.HasPrefix(text, "？")) {
			mode := "ask"
			prefix := "："
			if strings.HasPrefix(text, "？") {
				mode = "diagnose"
				prefix = "？"
			}
			s.Body = strings.TrimPrefix(text, prefix)
			s.Cursor = len([]rune(s.Body))
			s.Buffer = text
			s.Mode = "pending"
			s.PendingMode = mode
			s.PendingPaste = true
			s.PopupOpen = false
			return
		}
		s.Buffer += text
		return
	}
	s.insertString(text)
	if s.Mode == "pending" {
		s.Mode = s.effectiveMode()
	}
	s.PendingPaste = true
	if strings.ContainsAny(s.Body, "\r\n") {
		s.ChosenSkillID = ""
		s.PopupOpen = false
		s.Buffer = s.prefix() + s.Body
		return
	}
	s.recomputeMode(ix)
}

func (s *InputState) AcceptCandidate(ix *skills.Index) bool {
	if s.Mode != "pick" || !s.PopupOpen || ix == nil {
		return false
	}
	found := ix.Match(s.Query, 0)
	if len(found) == 0 {
		s.Hint = "没有匹配的 Skill；可继续输入过滤或按 Esc 收起"
		return false
	}
	if s.Selected < 0 || s.Selected >= len(found) {
		s.Selected = 0
	}
	chosen := found[s.Selected]
	s.ChosenSkillID = chosen.ID
	s.Body = "/skill-" + chosen.Name + " "
	s.Cursor = len([]rune(s.Body))
	s.Buffer = "：" + s.Body
	s.Mode = "ask"
	s.PopupOpen = false
	s.Query = ""
	s.MatchIDs = nil
	s.Hint = "已选择 Skill，可继续输入参数后回车"
	return true
}

func (s *InputState) AcceptExt(ix *skills.Index) bool {
	if s.Mode != "ext" || !s.PopupOpen {
		return false
	}
	it := s.SelectedExt()
	if it == nil {
		return false
	}
	if it.ID == "skill" {
		s.ChosenSkillID = ""
		s.Body = "/skill-"
		s.Cursor = len([]rune(s.Body))
		s.recomputeMode(ix)
		s.Hint = "已开启 Skill 匹配：继续输入关键词，Tab/Enter 补全候选"
		return true
	}
	s.Body = "/model"
	s.Cursor = len([]rune(s.Body))
	s.recomputeMode(ix)
	s.Hint = "按 Enter 开始配置模型，或输入 /model <url> <模型> [密钥环境变量名] 后直接回车"
	return true
}

func (s *InputState) Enter(ix *skills.Index) bool {
	if s.Mode == "shell" {
		return false
	}
	if s.Mode == "pick" && s.PopupOpen {
		s.AcceptCandidate(ix)
		return false
	}
	if s.Mode == "ext" {
		it := s.SelectedExt()
		if it == nil {
			s.Hint = "未知扩展：输入 /skill- 匹配技能，或 /model 配置模型；Esc 退出"
			return false
		}
		if it.ID == "model" {
			s.ModelConfig = true
			s.ModelConfigArgs = ""
			if s.Body == "/model" || strings.HasPrefix(s.Body, "/model ") || strings.HasPrefix(s.Body, "/model\t") {
				s.ModelConfigArgs = strings.TrimSpace(strings.TrimPrefix(s.Body, "/model"))
			}
			s.Submitted = true
			return true
		}
		// Selected /skill- hub entry: only complete into skill matching, never submit yet.
		s.AcceptExt(ix)
		return false
	}
	if strings.TrimSpace(s.Body) == "" && s.ChosenSkillID == "" && s.effectiveMode() != "diagnose" {
		s.CtrlC()
		return false
	}
	if s.Submitted {
		return false
	}
	s.Submitted = true
	return true
}

type CaseInput struct {
	Initial string   `json:"initial"`
	Event   string   `json:"event"`
	Text    string   `json:"text"`
	Mode    string   `json:"mode"`
	Body    string   `json:"body"`
	Query   string   `json:"query"`
	Matches []string `json:"matches"`
}

func SimulateCase(c CaseInput, ix *skills.Index) *InputState {
	s := NewInputState(c.Initial)
	if c.Event == "paste" {
		s.Paste(c.Text, ix)
	} else {
		s.TypeText(c.Text, ix)
	}
	return s
}
