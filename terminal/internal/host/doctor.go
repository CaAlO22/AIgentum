package host

import (
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"os"
	"runtime"
	"strings"

	"aigentum/terminal/internal/config"
	"aigentum/terminal/internal/skills"
)

const Version = "0.1.0"

type CheckItem struct {
	Name    string `json:"name"`
	OK      bool   `json:"ok"`
	Level   string `json:"level"` // info, warn, error
	Message string `json:"message"`
}

type ConfigReport struct {
	Path     string         `json:"path"`
	Explicit bool           `json:"explicit"`
	Exists   bool           `json:"exists"`
	Valid    bool           `json:"valid"`
	Errors   []config.Issue `json:"errors"`
	Warnings []config.Issue `json:"warnings"`
}

type ThemeReport struct {
	Scheme string `json:"scheme"`
	Mode   string `json:"mode"` // preset, host-theme
	Status string `json:"status"`
}

type SkillRootReport struct {
	Path   string `json:"path"`
	Exists bool   `json:"exists"`
}

type SkillIssueReport struct {
	Path   string `json:"path"`
	Reason string `json:"reason"`
}

type SkillsReport struct {
	Roots      []SkillRootReport  `json:"roots"`
	Count      int                `json:"count"`
	Auto       bool               `json:"auto"`
	IssueCount int                `json:"issue_count"`
	Issues     []SkillIssueReport `json:"issues,omitempty"`
}

type ProviderReport struct {
	Enabled   bool   `json:"enabled"`
	URL       string `json:"url,omitempty"`
	Model     string `json:"model,omitempty"`
	APIKeyEnv string `json:"api_key_env"`
	APIKeySet bool   `json:"api_key_set"`
	Status    string `json:"status"`
}

type CaptureReport struct {
	Mechanism string `json:"mechanism"`
	Status    string `json:"status"`
	Detail    string `json:"detail"`
}

type DoctorReport struct {
	OK       bool           `json:"ok"`
	Version  string         `json:"version"`
	OS       string         `json:"os"`
	Arch     string         `json:"arch"`
	Host     WezTermInfo    `json:"host"`
	Shell    ShellInfo      `json:"shell"`
	Config   ConfigReport   `json:"config"`
	Theme    ThemeReport    `json:"theme"`
	Skills   SkillsReport   `json:"skills"`
	Provider ProviderReport `json:"provider"`
	Capture  CaptureReport  `json:"capture"`
	Checks   []CheckItem    `json:"checks"`
}

// BuildDoctor 只做本地检查，不发起任何网络请求。
func BuildDoctor(cfgExplicit, shellOverride string) DoctorReport {
	cr := config.Load(cfgExplicit)
	cfg := cr.Config
	hostInfo := DetectWezTerm(cfg.Host.WezTerm, cfg.Host.WezTerm != "")
	shellInfo := DetectShell(cfg.Host.Shell, shellOverride)

	errs := append([]config.Issue{}, cr.Errors...)
	if cfg.Host.WezTerm != "" && !hostInfo.Found {
		errs = append(errs, config.Issue{Field: "host.wezterm", Message: hostInfo.Error})
	}
	if cfg.Host.Shell != "" && shellInfo.Error != "" && shellOverride == "" {
		errs = append(errs, config.Issue{Field: "host.shell", Message: shellInfo.Error})
	}
	if shellOverride != "" && (!shellInfo.Found || shellInfo.Error != "") {
		errs = append(errs, config.Issue{Field: "shell", Message: shellInfo.Error})
	}

	theme := ThemeReport{Scheme: cfg.Appearance.Scheme, Mode: "host-theme", Status: "主题名在窗口加载时由宿主校验，不存在时回退深色预设并提示"}
	if cfg.Appearance.Scheme == "dark" || cfg.Appearance.Scheme == "light" {
		theme.Mode = "preset"
		theme.Status = "内置预设可用"
	}

	skillRoots := make([]SkillRootReport, 0, len(cfg.Skills.Roots))
	for _, r := range cfg.Skills.Roots {
		fi, err := os.Stat(r)
		skillRoots = append(skillRoots, SkillRootReport{Path: r, Exists: err == nil && fi.IsDir()})
	}
	ix := skills.NewIndex(cfg.Skills.Roots)
	found, issues := ix.Refresh()
	skillIssues := make([]SkillIssueReport, 0, len(issues))
	for i, is := range issues {
		if i >= 30 {
			break
		}
		skillIssues = append(skillIssues, SkillIssueReport{
			Path:   safeShortText(is.Path, 240),
			Reason: safeShortText(is.Reason, 160),
		})
	}
	skillsReport := SkillsReport{
		Roots: skillRoots, Count: len(found), Auto: cfg.Skills.Auto,
		IssueCount: len(issues), Issues: skillIssues,
	}

	keySet := false
	keySource := ""
	if cfg.Provider.APIKeyEnv != "" {
		_, keySource, keySet = config.LookupEnvKey(cfg.Provider.APIKeyEnv)
	}
	prov := ProviderReport{
		Enabled: cr.Enabled(), APIKeyEnv: cfg.Provider.APIKeyEnv, APIKeySet: keySet,
	}
	if prov.Enabled {
		prov.Model = safeShortText(cfg.Provider.Model, 120)
		prov.URL = safeURLString(cfg.Provider.URL)
		if cfg.Provider.APIKeyEnv == "" {
			prov.Status = "已启用（本地免密配置）"
		} else if keySet {
			prov.Status = "已启用（凭据变量已设置，来源：" + keySource + "）"
		} else {
			prov.Status = "已启用但缺少凭据环境变量 " + cfg.Provider.APIKeyEnv
		}
	} else {
		prov.Status = "未启用（普通终端与本地 Skill 搜索可用）"
	}

	capture := CaptureReport{
		Mechanism: "OSC 133 语义区间 + 补丁 get_rows_text_exact 精确行读取 + user-var-changed 文件桥接",
		Status:    "configured",
		Detail:    "内置补丁版 wezterm-gui 按 StableRowIndex 行区间合并软换行读取完整输出（含末行、不带下一提示符）；外部覆盖为原版 WezTerm 时回退 get_text_from_region。按窗格、会话与命令序号核验",
	}

	checks := []CheckItem{
		{Name: "host", OK: hostInfo.Found, Level: boolLevel(hostInfo.Found, "error"), Message: messageOr(hostInfo.Found, "已找到 WezTerm "+hostInfo.Version+" ("+hostInfo.GUI+")", hostInfo.Error)},
		{Name: "shell", OK: shellInfo.Found && shellInfo.Supported, Level: shellCheckLevel(shellInfo), Message: shellCheckMessage(shellInfo)},
		{Name: "config", OK: len(errs) == 0, Level: boolLevel(len(errs) == 0, "error"), Message: configCheckMessage(cr, errs)},
		{Name: "theme", OK: true, Level: "info", Message: theme.Scheme + "：" + theme.Status},
		{Name: "skills", OK: true, Level: boolLevel(len(issues) == 0, "warn"), Message: fmt.Sprintf("发现 %d 个有效 Skill，%d 个跳过项，自动加载=%v", len(found), len(issues), cfg.Skills.Auto)},
	}
	providerOK := true
	providerLevel := "info"
	switch {
	case !prov.Enabled:
		providerLevel = "info"
		prov.Status += "；不发起模型请求"
	case cfg.Provider.APIKeyEnv != "" && !keySet:
		providerOK = false
		providerLevel = "error"
		checks = append(checks, CheckItem{Name: "provider", OK: false, Level: providerLevel, Message: prov.Status + "（doctor 非零；普通 ag 仍可打开终端）"})
	default:
		providerLevel = "info"
	}
	if providerLevel != "error" {
		checks = append(checks, CheckItem{Name: "provider", OK: providerOK, Level: providerLevel, Message: prov.Status})
	}
	checks = append(checks, CheckItem{Name: "capture", OK: true, Level: "info", Message: capture.Detail})

	ok := hostInfo.Found && shellInfo.Found && len(errs) == 0 && providerOK
	if shellOverride != "" && !shellInfo.Supported {
		ok = false
	}
	return DoctorReport{
		OK: ok, Version: Version, OS: runtime.GOOS, Arch: runtime.GOARCH,
		Host: hostInfo, Shell: shellInfo,
		Config: ConfigReport{
			Path: cr.Path, Explicit: cr.Explicit, Exists: cr.Exists,
			Valid: len(errs) == 0, Errors: errs, Warnings: cr.Warnings,
		},
		Theme: theme, Skills: skillsReport, Provider: prov, Capture: capture, Checks: checks,
	}
}

func boolLevel(ok bool, bad string) string {
	if ok {
		return "info"
	}
	return bad
}

func messageOr(ok bool, good, bad string) string {
	if ok {
		return good
	}
	return bad
}

func shellCheckLevel(s ShellInfo) string {
	if !s.Found {
		return "error"
	}
	if !s.Supported {
		return "warn"
	}
	return "info"
}

func shellCheckMessage(s ShellInfo) string {
	if !s.Found {
		return s.Error
	}
	base := s.Kind + " " + s.Version + " (" + s.Path + ")"
	if s.Error != "" {
		return base + " — " + s.Error
	}
	if !s.Supported {
		return base + "（不受支持的 Shell，保留普通终端）"
	}
	return base
}

func configCheckMessage(cr *config.Result, errs []config.Issue) string {
	if len(errs) > 0 {
		parts := make([]string, 0, len(errs))
		for _, e := range errs {
			parts = append(parts, e.Field+": "+e.Message)
		}
		return strings.Join(parts, "；")
	}
	if cr.Exists {
		return fmt.Sprintf("配置有效：%s（%d 条警告）", cr.Path, len(cr.Warnings))
	}
	return fmt.Sprintf("使用默认配置（未创建配置文件）：%s", cr.Path)
}

func safeURLString(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" {
		return ""
	}
	return u.Scheme + "://" + u.Host + u.Path
}

func safeShortText(s string, max int) string {
	s = strings.Map(func(r rune) rune {
		if r < 32 || r == 127 {
			return ' '
		}
		return r
	}, s)
	r := []rune(s)
	if len(r) > max {
		return string(r[:max])
	}
	return s
}

func WriteDoctorJSON(w io.Writer, r DoctorReport) error {
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	return enc.Encode(r)
}

func WriteDoctorText(w io.Writer, r DoctorReport) {
	fmt.Fprintf(w, "AIgentum Terminal v%s (%s/%s)\n", r.Version, r.OS, r.Arch)
	for _, c := range r.Checks {
		tag := "OK"
		switch c.Level {
		case "error":
			tag = "ERR"
		case "warn":
			tag = "WARN"
		}
		fmt.Fprintf(w, "  [%s] %s: %s\n", tag, c.Name, c.Message)
	}
	fmt.Fprintf(w, "配置路径: %s\n", r.Config.Path)
	if r.Skills.IssueCount > 0 {
		fmt.Fprintf(w, "Skill 诊断: %d 项被跳过（不含正文）\n", r.Skills.IssueCount)
	}
	if r.OK {
		fmt.Fprintln(w, "结论：可启动桌面终端。")
	} else {
		fmt.Fprintln(w, "结论：存在阻塞项，请按上述提示处理后重试 ag doctor。")
	}
}
