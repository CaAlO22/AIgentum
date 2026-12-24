package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
)

type HostConfig struct {
	WezTerm string `json:"wezterm"`
	Shell   string `json:"shell"`
}

type Colors struct {
	Foreground string `json:"foreground"`
	Background string `json:"background"`
	Cursor     string `json:"cursor"`
	Selection  string `json:"selection"`
	Accent     string `json:"accent"`
}

type Appearance struct {
	BackgroundImage string  `json:"background_image,omitempty"`
	BackgroundVideo string  `json:"background_video,omitempty"`
	Scheme          string  `json:"scheme"`
	Font            string  `json:"font"`
	FontSize        float64 `json:"font_size"`
	Colors          Colors  `json:"colors"`
}

type ProviderConfig struct {
	URL       string `json:"url"`
	Model     string `json:"model"`
	APIKeyEnv string `json:"api_key_env"`
}

type SkillsConfig struct {
	Roots []string `json:"roots"`
	Auto  bool     `json:"auto"`
}

type Limits struct {
	MaxCommands           int `json:"max_commands"`
	MaxRequests           int `json:"max_requests"`
	CommandTimeoutSeconds int `json:"command_timeout_seconds"`
	RequestTimeoutSeconds int `json:"request_timeout_seconds"`
	ContextBytes          int `json:"context_bytes"`
}

type Config struct {
	Version    int            `json:"version"`
	Host       HostConfig     `json:"host"`
	Appearance Appearance     `json:"appearance"`
	Provider   ProviderConfig `json:"provider"`
	Skills     SkillsConfig   `json:"skills"`
	Limits     Limits         `json:"limits"`
}

type Issue struct {
	Field   string `json:"field"`
	Message string `json:"message"`
}

type Result struct {
	Config   Config  `json:"config"`
	Path     string  `json:"path"`
	Explicit bool    `json:"explicit"`
	Exists   bool    `json:"exists"`
	Warnings []Issue `json:"warnings"`
	Errors   []Issue `json:"errors"`
}

func (r *Result) Enabled() bool {
	return r.Config.Provider.URL != "" && r.Config.Provider.Model != ""
}

var (
	envNameRE  = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	hexColorRE = regexp.MustCompile(`^#[0-9A-Fa-f]{6}$`)
)

func DefaultRoots(home string) []string {
	return []string{
		filepath.Join(home, ".agents", "skills"),
		filepath.Join(home, ".claude", "skills"),
		filepath.Join(home, ".codex", "skills"),
		filepath.Join(home, ".aigentum", "skills"),
	}
}

func Default() Config {
	home, _ := os.UserHomeDir()
	return Config{
		Version: 1,
		Appearance: Appearance{
			Scheme:   "dark",
			FontSize: 12,
		},
		Provider: ProviderConfig{APIKeyEnv: "AIGENTUM_TERMINAL_KEY"},
		Skills: SkillsConfig{
			Roots: DefaultRoots(home),
			Auto:  true,
		},
		Limits: Limits{
			MaxCommands:           3,
			MaxRequests:           6,
			CommandTimeoutSeconds: 30,
			RequestTimeoutSeconds: 60,
			ContextBytes:          16384,
		},
	}
}

func ConfigHome() string {
	if dir := os.Getenv("AIGENTUM_TERMINAL_HOME"); dir != "" {
		return dir
	}
	home, _ := os.UserHomeDir()
	if runtime.GOOS == "windows" {
		appData := os.Getenv("APPDATA")
		if appData == "" {
			appData = filepath.Join(home, "AppData", "Roaming")
		}
		return filepath.Join(appData, "AIgentum", "terminal")
	}
	if xdg := os.Getenv("XDG_CONFIG_HOME"); xdg != "" {
		return filepath.Join(xdg, "aigentum", "terminal")
	}
	return filepath.Join(home, ".config", "aigentum", "terminal")
}

func DataHome() string {
	if dir := os.Getenv("AIGENTUM_TERMINAL_HOME"); dir != "" {
		return dir
	}
	home, _ := os.UserHomeDir()
	if runtime.GOOS == "windows" {
		local := os.Getenv("LOCALAPPDATA")
		if local == "" {
			local = filepath.Join(home, "AppData", "Local")
		}
		return filepath.Join(local, "AIgentum", "terminal")
	}
	if xdg := os.Getenv("XDG_DATA_HOME"); xdg != "" {
		return filepath.Join(xdg, "aigentum", "terminal")
	}
	return filepath.Join(home, ".local", "share", "aigentum", "terminal")
}

func ResolvePath(explicit string) (string, bool) {
	if explicit != "" {
		if abs, err := filepath.Abs(explicit); err == nil {
			return abs, true
		}
		return explicit, true
	}
	return filepath.Join(ConfigHome(), "config.json"), false
}

type rawProvider struct {
	URL       *string `json:"url"`
	Model     *string `json:"model"`
	APIKeyEnv *string `json:"api_key_env"`
}

type rawSkills struct {
	Roots *[]string `json:"roots"`
	Auto  *bool     `json:"auto"`
}

type rawConfig struct {
	Version *int `json:"version"`
	Host    *struct {
		WezTerm *string `json:"wezterm"`
		Shell   *string `json:"shell"`
	} `json:"host"`
	Appearance *struct {
		BackgroundImage string            `json:"background_image"`
		BackgroundVideo string            `json:"background_video"`
		Scheme          *string           `json:"scheme"`
		Font            *string           `json:"font"`
		FontSize        *float64          `json:"font_size"`
		Colors          map[string]string `json:"colors"`
	} `json:"appearance"`
	Provider *rawProvider `json:"provider"`
	Skills   *rawSkills   `json:"skills"`
	Limits   *struct {
		MaxCommands           *float64 `json:"max_commands"`
		MaxRequests           *float64 `json:"max_requests"`
		CommandTimeoutSeconds *float64 `json:"command_timeout_seconds"`
		RequestTimeoutSeconds *float64 `json:"request_timeout_seconds"`
		ContextBytes          *float64 `json:"context_bytes"`
	} `json:"limits"`
}

func expandPath(p, baseDir, home string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return ""
	}
	if p == "~" {
		return home
	}
	if strings.HasPrefix(p, "~/") || strings.HasPrefix(p, `~\`) {
		return filepath.Join(home, p[2:])
	}
	if !filepath.IsAbs(p) {
		return filepath.Join(baseDir, p)
	}
	return filepath.Clean(p)
}

func cleanText(s string, max int) bool {
	return len(s) <= max && !strings.ContainsFunc(s, func(r rune) bool { return r < 32 || r == 127 })
}

func Load(explicit string) *Result {
	cfg := Default()
	path, isExplicit := ResolvePath(explicit)
	res := &Result{Config: cfg, Path: path, Explicit: isExplicit}
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) && !isExplicit {
			return res
		}
		res.Errors = append(res.Errors, Issue{Field: "config", Message: fmt.Sprintf("无法读取配置文件 %s：%v", path, err)})
		return res
	}
	res.Exists = true
	if len(data) > 1<<20 {
		res.Errors = append(res.Errors, Issue{Field: "config", Message: "配置文件超过 1 MiB 限制"})
		return res
	}
	var raw rawConfig
	dec := json.NewDecoder(strings.NewReader(string(data)))
	if err := dec.Decode(&raw); err != nil {
		res.Errors = append(res.Errors, Issue{Field: "config", Message: fmt.Sprintf("配置不是有效 JSON：%v", err)})
		return res
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		res.Errors = append(res.Errors, Issue{Field: "config", Message: "配置文件包含多余内容"})
		return res
	}
	home, _ := os.UserHomeDir()
	baseDir := filepath.Dir(path)
	if raw.Version == nil || *raw.Version != 1 {
		res.Errors = append(res.Errors, Issue{Field: "version", Message: "配置 version 必须为 1"})
	}
	if raw.Host != nil {
		if raw.Host.WezTerm != nil {
			res.Config.Host.WezTerm = expandPath(*raw.Host.WezTerm, baseDir, home)
		}
		if raw.Host.Shell != nil {
			res.Config.Host.Shell = expandPath(*raw.Host.Shell, baseDir, home)
		}
	}
	if raw.Appearance != nil {
		res.Config.Appearance.BackgroundImage = raw.Appearance.BackgroundImage
		res.Config.Appearance.BackgroundVideo = raw.Appearance.BackgroundVideo
		if raw.Appearance.Scheme != nil {
			s := strings.TrimSpace(*raw.Appearance.Scheme)
			if s == "" || !cleanText(s, 128) {
				res.Warnings = append(res.Warnings, Issue{Field: "appearance.scheme", Message: "主题名无效，回退 dark"})
			} else {
				res.Config.Appearance.Scheme = s
			}
		}
		if raw.Appearance.Font != nil {
			if !cleanText(*raw.Appearance.Font, 128) {
				res.Warnings = append(res.Warnings, Issue{Field: "appearance.font", Message: "字体名含无效字符，忽略"})
			} else {
				res.Config.Appearance.Font = *raw.Appearance.Font
			}
		}
		if raw.Appearance.FontSize != nil {
			v := *raw.Appearance.FontSize
			if v <= 0 || v > 200 || v != v {
				res.Warnings = append(res.Warnings, Issue{Field: "appearance.font_size", Message: "字号必须为正数且不超过 200，回退 12"})
			} else {
				res.Config.Appearance.FontSize = v
			}
		}
		setColor := func(field string, dst *string, val string) {
			if !hexColorRE.MatchString(val) {
				res.Warnings = append(res.Warnings, Issue{Field: field, Message: "颜色须为 #RRGGBB，已忽略该项"})
				return
			}
			*dst = strings.ToUpper(val)
		}
		if v, ok := raw.Appearance.Colors["foreground"]; ok {
			setColor("appearance.colors.foreground", &res.Config.Appearance.Colors.Foreground, v)
		}
		if v, ok := raw.Appearance.Colors["background"]; ok {
			setColor("appearance.colors.background", &res.Config.Appearance.Colors.Background, v)
		}
		if v, ok := raw.Appearance.Colors["cursor"]; ok {
			setColor("appearance.colors.cursor", &res.Config.Appearance.Colors.Cursor, v)
		}
		if v, ok := raw.Appearance.Colors["selection"]; ok {
			setColor("appearance.colors.selection", &res.Config.Appearance.Colors.Selection, v)
		}
		if v, ok := raw.Appearance.Colors["accent"]; ok {
			setColor("appearance.colors.accent", &res.Config.Appearance.Colors.Accent, v)
		}
	}
	if raw.Provider != nil {
		p := ProviderConfig{APIKeyEnv: ""}
		if raw.Provider.APIKeyEnv != nil {
			p.APIKeyEnv = strings.TrimSpace(*raw.Provider.APIKeyEnv)
		} else {
			p.APIKeyEnv = "AIGENTUM_TERMINAL_KEY"
		}
		if raw.Provider.URL != nil {
			p.URL = strings.TrimSpace(*raw.Provider.URL)
		}
		if raw.Provider.Model != nil {
			p.Model = strings.TrimSpace(*raw.Provider.Model)
		}
		if p.URL != "" {
			u, err := url.Parse(p.URL)
			bad := false
			reason := ""
			if err != nil || u.Hostname() == "" || u.User != nil || (u.Scheme != "https" && u.Scheme != "http") {
				bad, reason = true, "必须是合法 http(s) 地址，且不能内嵌用户名密码"
			} else if u.Scheme == "http" && !isLoopbackHost(u.Hostname()) {
				bad, reason = true, "非回环服务必须使用 HTTPS"
			} else if p.Model != "" && !cleanText(p.Model, 256) {
				bad, reason = true, "model 不能包含控制字符"
			}
			if bad {
				res.Errors = append(res.Errors, Issue{Field: "provider.url", Message: reason + "，已禁用模型"})
				p.URL, p.Model = "", ""
			} else if strings.EqualFold(u.Hostname(), "example.invalid") || p.Model == "" {
				p.URL, p.Model = "", ""
			}
		} else if p.Model != "" {
			p.Model = ""
		}
		if p.APIKeyEnv != "" && !envNameRE.MatchString(p.APIKeyEnv) {
			res.Errors = append(res.Errors, Issue{Field: "provider.api_key_env", Message: "api_key_env 不是有效环境变量名"})
			p.APIKeyEnv = ""
		}
		res.Config.Provider = p
	}
	if raw.Skills != nil {
		if raw.Skills.Roots != nil {
			roots := make([]string, 0, len(*raw.Skills.Roots))
			for _, r := range *raw.Skills.Roots {
				if strings.TrimSpace(r) == "" {
					res.Warnings = append(res.Warnings, Issue{Field: "skills.roots", Message: "忽略空目录路径"})
					continue
				}
				roots = append(roots, expandPath(r, baseDir, home))
			}
			res.Config.Skills.Roots = roots
		}
		if raw.Skills.Auto != nil {
			res.Config.Skills.Auto = *raw.Skills.Auto
		}
	}
	if raw.Limits != nil {
		l := *raw.Limits
		posInt := func(field string, v *float64, cur int) int {
			if v == nil {
				return cur
			}
			if *v <= 0 || *v > 1<<30 || *v != *v || *v != float64(int(*v)) {
				res.Warnings = append(res.Warnings, Issue{Field: field, Message: fmt.Sprintf("必须是有限正整数，回退默认值 %d", cur)})
				return cur
			}
			return int(*v)
		}
		res.Config.Limits.MaxCommands = min(3, posInt("limits.max_commands", l.MaxCommands, cfg.Limits.MaxCommands))
		res.Config.Limits.MaxRequests = min(6, posInt("limits.max_requests", l.MaxRequests, cfg.Limits.MaxRequests))
		res.Config.Limits.CommandTimeoutSeconds = posInt("limits.command_timeout_seconds", l.CommandTimeoutSeconds, cfg.Limits.CommandTimeoutSeconds)
		res.Config.Limits.RequestTimeoutSeconds = posInt("limits.request_timeout_seconds", l.RequestTimeoutSeconds, cfg.Limits.RequestTimeoutSeconds)
		res.Config.Limits.ContextBytes = posInt("limits.context_bytes", l.ContextBytes, cfg.Limits.ContextBytes)
	}
	return res
}

func isLoopbackHost(h string) bool {
	h = strings.ToLower(h)
	return h == "localhost" || h == "::1" || strings.HasPrefix(h, "127.")
}
