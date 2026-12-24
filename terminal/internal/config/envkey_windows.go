//go:build windows

package config

import (
	"os"
	"regexp"
	"strings"

	"golang.org/x/sys/windows/registry"
)

const machineEnvRegPath = `SYSTEM\CurrentControlSet\Control\Session Manager\Environment`

var percentEnvRE = regexp.MustCompile(`%([A-Za-z_][A-Za-z0-9_]*)%`)

// expandPercentEnv 展开持久环境变量值中的 %NAME% 引用（如 REG_EXPAND_SZ），不打印值。
func expandPercentEnv(s string) string {
	return percentEnvRE.ReplaceAllStringFunc(s, func(tok string) string {
		name := tok[1 : len(tok)-1]
		if v, ok := os.LookupEnv(name); ok {
			return v
		}
		return tok
	})
}

func lookupPersistentEnv(name string) (string, string, bool) {
	sources := []struct {
		root  registry.Key
		path  string
		label string
	}{
		{registry.CURRENT_USER, `Environment`, "用户环境变量"},
		{registry.LOCAL_MACHINE, machineEnvRegPath, "系统环境变量"},
	}
	for _, s := range sources {
		k, err := registry.OpenKey(s.root, s.path, registry.QUERY_VALUE)
		if err != nil {
			continue
		}
		val, _, gerr := k.GetStringValue(name)
		k.Close()
		if gerr == nil && strings.TrimSpace(val) != "" {
			return expandPercentEnv(val), s.label, true
		}
	}
	return "", "", false
}

func persistentEnvIsSetMaps() (map[string]bool, map[string]bool) {
	user := readRegEnvIsSet(registry.CURRENT_USER, `Environment`)
	machine := readRegEnvIsSet(registry.LOCAL_MACHINE, machineEnvRegPath)
	return user, machine
}

func readRegEnvIsSet(root registry.Key, path string) map[string]bool {
	out := map[string]bool{}
	k, err := registry.OpenKey(root, path, registry.QUERY_VALUE)
	if err != nil {
		return out
	}
	defer k.Close()
	names, err := k.ReadValueNames(4096)
	if err != nil && len(names) == 0 {
		return out
	}
	for _, n := range names {
		if n == "" || strings.HasPrefix(n, "=") {
			continue
		}
		val, _, gerr := k.GetStringValue(n)
		if gerr != nil {
			continue
		}
		out[n] = strings.TrimSpace(expandPercentEnv(val)) != ""
	}
	return out
}
