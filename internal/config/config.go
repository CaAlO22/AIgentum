// Package config 负责加载与解析 AIgentum 的 JSON 配置文件。
// 查找优先级：项目级 <repo_root>/.aigentum.json > 用户级 ~/.config/aigentum/config.json
package config

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// ConfigFileNames 定义项目级配置文件名。
const ProjectConfigName = ".aigentum.json"

// SubModel 描述一个可用于委托的高性价比子模型。
// Endpoint/APIKey/Context 均为可选覆盖项：为空（或 0）时沿用主配置
// （api.endpoint / api.api_key / models.context），否则使用子模型自己的值。
type SubModel struct {
	Name     string `json:"name"`
	Note     string `json:"note"`
	Endpoint string `json:"endpoint"` // 可选：子模型专属 API 端点
	APIKey   string `json:"api_key"`  // 可选：子模型专属密钥，支持 ${ENV_VAR} 展开
	Context  int    `json:"context"`  // 可选：子模型上下文窗口（token）
}

// Models 模型名册。
type Models struct {
	Primary string     `json:"primary"`
	Sub     []SubModel `json:"sub"`
	// ContextWindow 模型上下文窗口（token 数）。驱动前端上下文占用展示
	// 与引擎历史裁剪预算。默认 265000。
	ContextWindow int `json:"context"`
}

// API 端点与密钥配置。APIKey 支持 ${ENV_VAR} 形式的环境变量展开。
type API struct {
	Endpoint string `json:"endpoint"`
	APIKey   string `json:"api_key"`
}

// Fusion 多模型并行竞争工作流的配置。
type Fusion struct {
	TimeoutSeconds    int    `json:"timeout_seconds"`
	MaxTokensPerAgent int    `json:"max_tokens_per_agent"`
	WorktreeBase      string `json:"worktree_base"`
}

// Remote ag-remote SSH 服务的配置。
// 仅从用户级配置（~/.config/aigentum/config.json）读取：
// 主机密钥与登录凭据属于机器/用户级设置，与项目无关。
type Remote struct {
	Listen         string `json:"listen"`          // 监听地址，默认 ":2222"
	Password       string `json:"password"`        // 登录密码，支持 ${ENV_VAR} 展开
	HostKey        string `json:"hostkey"`         // ssh-ed25519 主机密钥文件路径
	AuthorizedKeys string `json:"authorized_keys"` // authorized_keys 公钥白名单文件路径
}

// Browser 浏览器工具配置（browser 工具）。
type Browser struct {
	Executable   string `json:"executable"`    // 浏览器可执行文件路径（空则自动探测；AIGENTUM_BROWSER 优先）
	Headless     *bool  `json:"headless"`      // 无头模式，默认 false（显示窗口，便于用户检查）
	UserDataDir  string `json:"user_data_dir"` // 用户浏览器 profile 目录（browser 工具 profile="user" 时使用，带登录态）
	SearchEngine string `json:"search_engine"` // search 动作默认引擎：bing | duckduckgo | google
}

// IsHeadless 返回是否无头（默认 false：显示窗口）。
func (b Browser) IsHeadless() bool { return b.Headless != nil && *b.Headless }

// Config 顶层配置结构。
type Config struct {
	Models  Models  `json:"models"`
	API     API     `json:"api"`
	Fusion  Fusion  `json:"fusion"`
	Browser Browser `json:"browser"`
	Remote  Remote  `json:"remote"`

	// LoadNotice 加载过程中需要告知用户的提示
	// （例如项目级配置未被信任、已回退到用户级配置）。
	// 仅由 Load 填充，不参与序列化。
	LoadNotice string `json:"-"`
}

// envVarPattern 匹配 ${VAR} 形式的环境变量引用。
var envVarPattern = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)\}`)

// ExpandEnv 展开 ${VAR} 形式的环境变量。
func ExpandEnv(s string) string {
	return envVarPattern.ReplaceAllStringFunc(s, func(m string) string {
		name := strings.TrimSuffix(strings.TrimPrefix(m, "${"), "}")
		if v, ok := os.LookupEnv(name); ok {
			return v
		}
		return m
	})
}

// DefaultContextWindow 缺省上下文窗口（token）。
const DefaultContextWindow = 265_000

// applyDefaults 填充缺省值。
func (c *Config) applyDefaults() {
	if c.Models.ContextWindow <= 0 {
		c.Models.ContextWindow = DefaultContextWindow
	}
	for i := range c.Models.Sub {
		c.Models.Sub[i].APIKey = ExpandEnv(c.Models.Sub[i].APIKey)
	}
	if c.Fusion.TimeoutSeconds <= 0 {
		c.Fusion.TimeoutSeconds = 600
	}
	if c.Fusion.MaxTokensPerAgent <= 0 {
		c.Fusion.MaxTokensPerAgent = 80000
	}
	if c.Fusion.WorktreeBase == "" {
		c.Fusion.WorktreeBase = ".ai"
	}
	if c.Browser.SearchEngine == "" {
		c.Browser.SearchEngine = "bing"
	}
	c.Remote.Password = ExpandEnv(c.Remote.Password)
}

// Validate 检查配置完整性。
func (c *Config) Validate() error {
	if c.Models.Primary == "" {
		return fmt.Errorf("config error: models.primary is required")
	}
	if c.API.Endpoint == "" {
		return fmt.Errorf("config error: api.endpoint is required")
	}
	if c.API.APIKey == "" {
		return fmt.Errorf("config error: api.api_key is required")
	}
	return nil
}

// FindProjectConfig 从 dir 开始逐级向上查找项目级配置文件。
func FindProjectConfig(dir string) (string, bool) {
	cur, err := filepath.Abs(dir)
	if err != nil {
		return "", false
	}
	for {
		candidate := filepath.Join(cur, ProjectConfigName)
		if st, err := os.Stat(candidate); err == nil && !st.IsDir() {
			return candidate, true
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return "", false
		}
		cur = parent
	}
}

// userConfigPath 返回用户级配置文件路径。
func userConfigPath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("cannot resolve user home dir: %w", err)
	}
	return filepath.Join(home, ".config", "aigentum", "config.json"), nil
}

// UserConfigPath 返回用户级配置文件路径（ag-remote 等独立前端使用）。
func UserConfigPath() (string, error) { return userConfigPath() }

// LoadFile 从指定路径加载并解析配置。
func LoadFile(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read config %s: %w", path, err)
	}
	var c Config
	if err := json.Unmarshal(data, &c); err != nil {
		return nil, fmt.Errorf("parse config %s: %w", path, err)
	}
	c.applyDefaults()
	c.API.APIKey = ExpandEnv(c.API.APIKey)
	return &c, nil
}

// Load 按优先级加载配置：项目级优先，用户级兜底。dir 通常是进程工作目录。
//
// 项目级配置必须先经信任（见 TrustProjectConfig）。未获信任时回退到
// 用户级配置，并把说明放进返回值的 LoadNotice 字段供调用方展示——
// 这样即使前端是 pipe 模式（stdout 被协议占用），用户也能看到提示。
func Load(dir string) (*Config, string, error) {
	if path, ok := FindProjectConfig(dir); ok {
		trusted, notice := TrustProjectConfig(path)
		if trusted {
			c, err := LoadFile(path)
			if err != nil {
				return nil, path, err
			}
			c.LoadNotice = notice
			return c, path, nil
		}
		// 未信任：回退用户级配置并附带说明。
		c, upath, uerr := loadUserConfig()
		if uerr == nil {
			c.LoadNotice = notice
			return c, upath, nil
		}
		// 用户级配置也不存在：无法继续，把原因与解决办法一并报出。
		return nil, path, fmt.Errorf("%s\n\n%w", notice, uerr)
	}
	return loadUserConfig()
}

// loadUserConfig 加载用户级配置。
func loadUserConfig() (*Config, string, error) {
	if path, err := userConfigPath(); err == nil {
		if st, statErr := os.Stat(path); statErr == nil && !st.IsDir() {
			c, loadErr := LoadFile(path)
			if loadErr != nil {
				return nil, path, loadErr
			}
			return c, path, nil
		}
	}
	home := "<home>"
	if p, err := userConfigPath(); err == nil {
		home = p
	}
	return nil, "", fmt.Errorf(
		"no configuration found: looked for ./%s (or any parent directory) and %s",
		ProjectConfigName, home)
}

// SubModelNames 返回子模型名列表。
func (c *Config) SubModelNames() []string {
	names := make([]string, 0, len(c.Models.Sub))
	for _, m := range c.Models.Sub {
		names = append(names, m.Name)
	}
	return names
}

// FindSubModel 按名称查找子模型。
func (c *Config) FindSubModel(name string) (SubModel, bool) {
	for _, m := range c.Models.Sub {
		if m.Name == name {
			return m, true
		}
	}
	return SubModel{}, false
}

// ApplyModelOverrides 按指定模型解析生效配置：当 model 是名册中的子模型且
// 配置了独立的 endpoint/api_key/context 时，覆盖主配置的对应字段（原地修改）；
// 其余情况（主模型、未知模型、子模型字段留空）一律沿用主配置。
// 在 ag-core 加载配置后调用，使引擎与协议上报都使用该模型实际生效的值。
func (c *Config) ApplyModelOverrides(model string) {
	if model == "" || model == c.Models.Primary {
		return
	}
	sub, ok := c.FindSubModel(model)
	if !ok {
		return
	}
	if sub.Endpoint != "" {
		c.API.Endpoint = sub.Endpoint
	}
	if sub.APIKey != "" {
		c.API.APIKey = sub.APIKey
	}
	if sub.Context > 0 {
		c.Models.ContextWindow = sub.Context
	}
}
