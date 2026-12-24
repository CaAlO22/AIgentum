package config

import (
	"fmt"
	"os"
	"sort"
	"strings"
)

// EnvKeyCandidate 描述一个可用作密钥来源的环境变量候选（不含任何密钥值）。
type EnvKeyCandidate struct {
	Name   string
	Source string
	IsSet  bool
}

// NormalizeEnvVarName 规范化用户输入的环境变量名：支持裸名、$NAME、${NAME}、%NAME%；空串、none 或 - 表示免密（返回空串）。
func NormalizeEnvVarName(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" || strings.EqualFold(s, "none") || s == "-" {
		return "", nil
	}
	switch {
	case strings.HasPrefix(s, "${") && strings.HasSuffix(s, "}") && len(s) > 3:
		s = strings.TrimSpace(s[2 : len(s)-1])
	case strings.HasPrefix(s, "$") && len(s) > 1:
		s = strings.TrimSpace(s[1:])
	case strings.HasPrefix(s, "%") && strings.HasSuffix(s, "%") && len(s) > 2:
		s = strings.TrimSpace(s[1 : len(s)-1])
	}
	if !envNameRE.MatchString(s) {
		return "", fmt.Errorf("环境变量名 %q 无效：应由字母、数字、下划线组成且不以数字开头（例如 DEEPSEEK_API_KEY）", raw)
	}
	return s, nil
}

// LookupEnvKey 查找环境变量对应的密钥值：优先当前进程环境（含会话临时密钥），再回退持久用户/系统环境变量（Windows 注册表）。
// 返回值依次为密钥值、来源标签、是否存在；绝不向外打印 value。
func LookupEnvKey(name string) (string, string, bool) {
	return lookupEnvKeyWith(name, os.LookupEnv, lookupPersistentEnv)
}

func lookupEnvKeyWith(name string, procLookup func(string) (string, bool), persistentLookup func(string) (string, string, bool)) (string, string, bool) {
	name = strings.TrimSpace(name)
	if name == "" {
		return "", "", false
	}
	if v, ok := procLookup(name); ok && strings.TrimSpace(v) != "" {
		return v, "当前进程环境", true
	}
	if persistentLookup != nil {
		if v, src, ok := persistentLookup(name); ok && strings.TrimSpace(v) != "" {
			return v, src, true
		}
	}
	return "", "", false
}

// LooksLikeKeyEnvName 判断环境变量名是否像凭据/密钥类变量（用于在配置表单中给出精简候选，而不是列出 PATH 等所有变量）。
func LooksLikeKeyEnvName(name string) bool {
	u := strings.ToUpper(name)
	for _, kw := range []string{"KEY", "TOKEN", "SECRET", "API", "AUTH", "CREDENTIAL", "PASSWORD"} {
		if strings.Contains(u, kw) {
			return true
		}
	}
	return false
}

// ListKeyEnvCandidates 返回当前会话、用户和系统环境中疑似凭据类的环境变量名候选；已设置值的排在前面，按名称排序。
func ListKeyEnvCandidates(extraNames ...string) []EnvKeyCandidate {
	procIsSet := map[string]bool{}
	for _, kv := range os.Environ() {
		idx := strings.IndexByte(kv, '=')
		if idx <= 0 {
			continue
		}
		name := kv[:idx]
		val := kv[idx+1:]
		procIsSet[name] = strings.TrimSpace(val) != ""
	}
	userIsSet, machineIsSet := persistentEnvIsSetMaps()
	return buildKeyEnvCandidates(procIsSet, userIsSet, machineIsSet, extraNames)
}

func buildKeyEnvCandidates(procIsSet, userIsSet, machineIsSet map[string]bool, extraNames []string) []EnvKeyCandidate {
	extra := map[string]bool{}
	for _, n := range extraNames {
		n = strings.TrimSpace(n)
		if n != "" {
			extra[strings.ToLower(n)] = true
		}
	}

	type merged struct {
		name       string
		procSet    bool
		procHas    bool
		userSet    bool
		userHas    bool
		machineSet bool
		machineHas bool
	}
	byLower := map[string]*merged{}
	upsert := func(m map[string]bool, kind string) {
		for name, isSet := range m {
			if strings.HasPrefix(name, "=") {
				continue
			}
			key := strings.ToLower(name)
			if !LooksLikeKeyEnvName(name) && !extra[key] {
				continue
			}
			e := byLower[key]
			if e == nil {
				e = &merged{name: name}
				byLower[key] = e
			}
			switch kind {
			case "proc":
				e.procHas, e.procSet = true, isSet
			case "user":
				e.userHas, e.userSet = true, isSet
			case "machine":
				e.machineHas, e.machineSet = true, isSet
			}
		}
	}
	upsert(userIsSet, "user")
	upsert(machineIsSet, "machine")
	upsert(procIsSet, "proc")

	out := make([]EnvKeyCandidate, 0, len(byLower))
	for _, e := range byLower {
		c := EnvKeyCandidate{Name: e.name}
		switch {
		case e.procSet:
			c.IsSet, c.Source = true, "当前会话"
		case e.userSet:
			c.IsSet, c.Source = true, "用户环境变量"
		case e.machineSet:
			c.IsSet, c.Source = true, "系统环境变量"
		case e.procHas:
			c.Source = "当前会话"
		case e.userHas:
			c.Source = "用户环境变量"
		default:
			c.Source = "系统环境变量"
		}
		out = append(out, c)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].IsSet != out[j].IsSet {
			return out[i].IsSet
		}
		li, lj := strings.ToLower(out[i].Name), strings.ToLower(out[j].Name)
		if li != lj {
			return li < lj
		}
		return out[i].Name < out[j].Name
	})
	return out
}
