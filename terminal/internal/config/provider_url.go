package config

import (
	"net/url"
	"strings"
)

// NormalizeChatCompletionsURL 把 OpenAI 兼容接口的基础地址（如 https://host/v1 或裸域名）
// 规范化为完整 Chat Completions 端点；已经是 .../chat/completions 的地址保持不变，并保留 query 参数。
func NormalizeChatCompletionsURL(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	u, err := url.Parse(s)
	if err != nil || u.Hostname() == "" {
		return s
	}
	const suffix = "/chat/completions"
	p := strings.TrimRight(u.Path, "/")
	u.RawPath = ""
	u.Fragment = ""
	switch {
	case strings.HasSuffix(strings.ToLower(p), strings.ToLower(suffix)):
		u.Path = p[:len(p)-len(suffix)] + suffix
	case p == "":
		u.Path = "/v1" + suffix
	default:
		u.Path = p + suffix
	}
	return u.String()
}
