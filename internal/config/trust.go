package config

// 项目级配置的信任机制。
//
// 为什么需要：FindProjectConfig 从当前目录一路向上遍历到文件系统根，
// 命中第一个 .aigentum.json 即采用。这意味着——克隆一个陌生仓库，
// 或者在任意祖先目录放一个配置文件，就能指定 api.endpoint 与 api_key；
// 用户的全部代码、对话与工具输出随后被发往该地址，而用户毫无感知。
//
// 因此项目级配置默认不信任，首次遇到需显式批准。批准记录以
// 「绝对路径 + 内容哈希」的形式保存在用户级配置目录：
// 内容一旦变更就重新要求批准，防止仓库更新时悄悄改掉 endpoint。
//
// 用户级配置（~/.config/aigentum/config.json）与 --config 显式指定的
// 路径不在此机制管辖范围内——那两者本身就是用户自己的决定。

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// TrustEnvVar 置为真值即批准当前的项目级配置（一次性，之后持久记住）。
const TrustEnvVar = "AIGENTUM_TRUST_PROJECT_CONFIG"

// trustFileName 信任清单文件名，存于用户级配置目录。
const trustFileName = "trusted_configs.json"

// trustStore 信任清单：配置绝对路径 -> 内容 SHA256（十六进制）。
type trustStore map[string]string

// TrustProjectConfig 判断项目级配置是否可信任。
// 返回是否信任，以及（不信任时）应展示给用户的说明。
func TrustProjectConfig(path string) (bool, string) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return false, fmt.Sprintf("cannot resolve config path %q: %v", path, err)
	}
	sum, err := fileHash(abs)
	if err != nil {
		return false, fmt.Sprintf("cannot read project config %s: %v", abs, err)
	}

	store, _ := loadTrustStore()
	prev, seen := store[abs]
	if seen && prev == sum {
		return true, ""
	}

	if trustRequested() {
		if store == nil {
			store = trustStore{}
		}
		store[abs] = sum
		if err := store.save(); err != nil {
			// 持久化失败不阻断：本次按用户显式授权放行，但要告知。
			return true, fmt.Sprintf(
				"trusted %s for this run, but the decision could not be saved (%v); "+
					"you will be asked again next time.", abs, err)
		}
		return true, ""
	}

	return false, untrustedNotice(abs, seen)
}

// trustRequested 用户是否通过环境变量显式请求信任本次配置。
func trustRequested() bool {
	v := strings.TrimSpace(os.Getenv(TrustEnvVar))
	if v == "" {
		return false
	}
	if b, err := strconv.ParseBool(v); err == nil {
		return b
	}
	return !strings.EqualFold(v, "0") && !strings.EqualFold(v, "false") && !strings.EqualFold(v, "no")
}

// untrustedNotice 生成"配置未被信任"的说明文本。
func untrustedNotice(abs string, changed bool) string {
	reason := "first seen"
	if changed {
		reason = "its content changed since you approved it"
	}
	return fmt.Sprintf(
		"Project config not trusted (%s), so it was IGNORED:\n"+
			"    %s\n"+
			"  The user-level config is being used instead.\n"+
			"  Review the file above, then approve it with:\n"+
			"    %s=1 ag-cui\n"+
			"  (approval is recorded as path + content hash; later changes require re-approval)",
		reason, abs, TrustEnvVar)
}

// trustStorePath 返回信任清单的路径。
func trustStorePath() (string, error) {
	cfgPath, err := userConfigPath()
	if err != nil {
		return "", err
	}
	return filepath.Join(filepath.Dir(cfgPath), trustFileName), nil
}

// loadTrustStore 读取信任清单；文件不存在时返回空清单。
func loadTrustStore() (trustStore, error) {
	path, err := trustStorePath()
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return trustStore{}, nil
		}
		return nil, err
	}
	var ts trustStore
	if err := json.Unmarshal(data, &ts); err != nil {
		return nil, err
	}
	if ts == nil {
		ts = trustStore{}
	}
	return ts, nil
}

// save 写回信任清单（仅当前用户可读写）。
func (ts trustStore) save() error {
	path, err := trustStorePath()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(ts, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, data, 0o600)
}

// fileHash 计算文件内容的 SHA256（十六进制）。
func fileHash(path string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]), nil
}
