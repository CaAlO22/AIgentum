package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// UpdateProvider merges a provider configuration into the JSON config file at explicitPath
// (or the default user config path when explicitPath is empty). Unrelated sections are preserved,
// and the merged candidate is validated with Load before replacing the target atomically.
func UpdateProvider(explicitPath string, p ProviderConfig) (*Result, error) {
	target, _ := ResolvePath(explicitPath)
	p.URL = NormalizeChatCompletionsURL(p.URL)
	p.Model = strings.TrimSpace(p.Model)
	normEnv, err := NormalizeEnvVarName(p.APIKeyEnv)
	if err != nil {
		return nil, err
	}
	p.APIKeyEnv = normEnv
	if p.URL != "" && p.Model == "" {
		return nil, errors.New("填写模型接口地址时 model 不能为空")
	}

	return updateSection(target, "provider", map[string]any{
		"url": p.URL, "model": p.Model, "api_key_env": p.APIKeyEnv,
	})
}

// updateSection preserves unknown fields, validates the whole candidate and
// only then replaces the original file. A nil value deletes a key.
func updateSection(target, section string, changes map[string]any) (*Result, error) {
	m := map[string]any{"version": float64(1)}
	if data, err := os.ReadFile(target); err == nil {
		if len(data) > 1<<20 {
			return nil, errors.New("现有配置文件超过 1 MiB，未覆盖")
		}
		dec := json.NewDecoder(bytes.NewReader(data))
		dec.UseNumber()
		if derr := dec.Decode(&m); derr != nil || m == nil || dec.Decode(new(any)) != io.EOF {
			return nil, fmt.Errorf("现有配置文件不是有效 JSON，未覆盖（请先修复或备份后删除）：%s", target)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("无法读取现有配置文件 %s：%v", target, err)
	}
	if v, ok := m["version"]; ok && fmt.Sprint(v) != "1" {
		return nil, errors.New("配置版本不受支持，未覆盖")
	}
	m["version"] = 1

	fields, ok := m[section].(map[string]any)
	if !ok {
		if m[section] != nil {
			return nil, fmt.Errorf("%s 配置格式错误，未覆盖", section)
		}
		fields = map[string]any{}
	}
	for key, value := range changes {
		if value == nil {
			delete(fields, key)
		} else {
			fields[key] = value
		}
	}
	m[section] = fields

	dir := filepath.Dir(target)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("创建配置目录 %s 失败：%v", dir, err)
	}
	tmp, err := os.CreateTemp(dir, ".ag-config-check-*.json")
	if err != nil {
		return nil, fmt.Errorf("创建临时配置文件失败：%v", err)
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)

	enc := json.NewEncoder(tmp)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	encErr := enc.Encode(m)
	closeErr := tmp.Close()
	if encErr != nil || closeErr != nil {
		return nil, fmt.Errorf("写入临时配置文件失败：%v / %v", encErr, closeErr)
	}

	check := Load(tmpPath)
	if len(check.Errors) > 0 {
		var b strings.Builder
		b.WriteString("配置校验未通过，未写入文件：")
		for i, iss := range check.Errors {
			if i > 0 {
				b.WriteString("；")
			}
			b.WriteString(iss.Field + " " + iss.Message)
		}
		return nil, errors.New(b.String())
	}
	if section == "provider" && changes["url"] != "" && check.Config.Provider.URL == "" {
		return nil, errors.New("模型地址被判定为示例或未启用地址（url 与 model 必须同时有效），未写入文件")
	}
	if err := os.Chmod(tmpPath, 0o600); err != nil {
		return nil, fmt.Errorf("设置配置文件权限失败：%v", err)
	}
	if err := os.Rename(tmpPath, target); err != nil {
		return nil, fmt.Errorf("替换配置文件 %s 失败：%v", target, err)
	}
	return Load(target), nil
}
