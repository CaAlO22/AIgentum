// keys.go：主机密钥（ssh-ed25519）的持久化与 authorized_keys 解析。
// 主机密钥以 hex(seed) 形式存于本地文件，缺失时自动生成，
// 保证客户端 known_hosts 指纹稳定。
package sshserver

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// LoadOrCreateHostKey 读取 path 处的 ed25519 主机密钥；文件不存在时
// 生成新密钥并落盘（目录 0700 / 文件 0600）。created 表示是否新生成。
func LoadOrCreateHostKey(path string) (key ed25519.PrivateKey, created bool, err error) {
	if data, readErr := os.ReadFile(path); readErr == nil {
		seed, decErr := hex.DecodeString(strings.TrimSpace(string(data)))
		if decErr != nil || len(seed) != ed25519.SeedSize {
			return nil, false, fmt.Errorf("sshserver: invalid host key file %s (want %d hex chars)", path, 2*ed25519.SeedSize)
		}
		return ed25519.NewKeyFromSeed(seed), false, nil
	} else if !os.IsNotExist(readErr) {
		return nil, false, fmt.Errorf("sshserver: read host key: %w", readErr)
	}

	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, false, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, false, err
	}
	if err := os.WriteFile(path, []byte(hex.EncodeToString(priv.Seed())+"\n"), 0o600); err != nil {
		return nil, false, fmt.Errorf("sshserver: write host key: %w", err)
	}
	return priv, true, nil
}

// Fingerprint 返回公钥指纹，格式 "SHA256:base64（无填充）"。
func Fingerprint(pub ed25519.PublicKey) string {
	sum := sha256.Sum256(pub)
	return "SHA256:" + base64.RawStdEncoding.EncodeToString(sum[:])
}

// LoadAuthorizedKeys 解析 authorized_keys 文件（OpenSSH 公钥行格式：
// "<算法> <base64 blob> [注释]"）。仅收录 ssh-ed25519 行，
// 其余算法行忽略。文件不存在返回空列表。
func LoadAuthorizedKeys(path string) ([]ed25519.PublicKey, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var keys []ed25519.PublicKey
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		if fields[0] != "ssh-ed25519" {
			continue
		}
		blob, err := base64.StdEncoding.DecodeString(fields[1])
		if err != nil {
			continue
		}
		key, ok := parseEd25519Blob(blob)
		if !ok {
			continue
		}
		keys = append(keys, key)
	}
	return keys, nil
}

// parseEd25519Blob 解析 ssh-ed25519 公钥 blob：string 算法名 + string 密钥。
func parseEd25519Blob(blob []byte) (ed25519.PublicKey, bool) {
	r := newPktReader(blob)
	algo := r.str()
	key := r.str()
	if !r.ok() || string(algo) != "ssh-ed25519" || len(key) != ed25519.PublicKeySize {
		return nil, false
	}
	return ed25519.PublicKey(key), true
}
