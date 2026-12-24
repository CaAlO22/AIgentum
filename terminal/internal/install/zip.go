package install

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
)

// PayloadFile is a validated file inside payload.zip.
type PayloadFile struct {
	Name   string
	Data   []byte
	Mode   os.FileMode
	SHA256 string
}

// PayloadInfo is the validated payload content and optional embedded whitelist.
type PayloadInfo struct {
	Files    map[string]PayloadFile
	Manifest *PackageManifest
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// SHA256Hex returns the hex-encoded SHA-256 digest of data.
func SHA256Hex(b []byte) string { return sha256Hex(b) }

// CleanZipName normalizes and validates a zip entry path, rejecting absolute
// paths, drive letters, parent traversal, empty segments and dot segments.
func CleanZipName(raw string) (string, error) {
	if raw == "" || strings.ContainsRune(raw, 0) {
		return "", fmt.Errorf("非法空文件名或含 NUL 的 zip 路径 %q", raw)
	}
	// Backslashes are treated as separators so "..\\evil" cannot bypass checks.
	name := strings.ReplaceAll(raw, "\\", "/")
	if strings.HasPrefix(name, "/") || strings.HasPrefix(name, "//") {
		return "", fmt.Errorf("拒绝绝对路径 zip 条目 %q", raw)
	}
	if len(name) >= 2 && ((name[0] >= 'A' && name[0] <= 'Z') || (name[0] >= 'a' && name[0] <= 'z')) && name[1] == ':' {
		return "", fmt.Errorf("拒绝带盘符的 zip 路径 %q", raw)
	}
	isDir := strings.HasSuffix(name, "/")
	trimmed := strings.TrimSuffix(name, "/")
	parts := strings.Split(trimmed, "/")
	for _, p := range parts {
		if p == "" || p == "." || p == ".." {
			return "", fmt.Errorf("拒绝含非法路径段 %q 的 zip 路径 %q", p, raw)
		}
		if strings.Contains(p, ":") {
			return "", fmt.Errorf("拒绝含冒号路径段的 zip 路径 %q", raw)
		}
	}
	cleaned := strings.Join(parts, "/")
	if isDir {
		return cleaned + "/", nil
	}
	return cleaned, nil
}

var forbiddenExactNames = map[string]string{
	".aigentum.json": "用户/项目私有配置 .aigentum.json",
	"audit.md":       "内部审计文件 AUDIT.md",
	"spec.md":        "内部设计文档 spec.md",
	"todo":           "内部进度文件 todo",
	"payload.zip":    "嵌套安装包 payload.zip",
	"bash":           "外部 Shell 二进制（由用户环境提供）",
	"bash.exe":       "Git Bash 二进制（由用户环境提供）",
	"git-bash.exe":   "Git Bash 二进制（由用户环境提供）",
	"sh.exe":         "外部 Shell 二进制（由用户环境提供）",
	"git.exe":        "外部 Git 二进制（由用户环境提供）",
	"id_rsa":         "私钥文件",
	"id_ed25519":     "私钥文件",
	".env":           "环境密钥文件",
	".npmrc":         "可能包含令牌的配置",
	".netrc":         "可能包含口令的配置",
}

// wezTermBinaryNames are allowed ONLY inside the bundled runtime/ payload directory.
var wezTermBinaryNames = map[string]bool{
	"wezterm":                true,
	"wezterm.exe":            true,
	"wezterm-gui":            true,
	"wezterm-gui.exe":        true,
	"wezterm-mux-server":     true,
	"wezterm-mux-server.exe": true,
}

// CheckForbiddenName returns an error if the cleaned slash-separated relative
// path names a forbidden file, secret, log, VCS or external host binary.
func CheckForbiddenName(cleanName string) error {
	lower := strings.ToLower(cleanName)
	segs := strings.Split(lower, "/")
	for _, seg := range segs {
		if seg == ".git" {
			return fmt.Errorf("安装包禁止包含 .git 内容: %s", cleanName)
		}
		if seg == ".aigentum" {
			return fmt.Errorf("安装包禁止包含用户 .aigentum 数据目录: %s", cleanName)
		}
	}
	base := segs[len(segs)-1]
	if wezTermBinaryNames[base] {
		if !strings.HasPrefix(lower, "runtime/") {
			return fmt.Errorf("WezTerm 二进制只允许放在内嵌 runtime/ 目录中，拒绝其他位置: %s", cleanName)
		}
		return nil
	}
	if reason, ok := forbiddenExactNames[base]; ok {
		return fmt.Errorf("安装包禁止包含文件 %s（%s）", cleanName, reason)
	}
	if strings.HasPrefix(base, ".") {
		return fmt.Errorf("安装包禁止包含隐藏/配置文件 %s", cleanName)
	}
	for _, ext := range []string{".log", ".key", ".pem", ".p12", ".pfx", ".tmp", ".swp"} {
		if strings.HasSuffix(base, ext) {
			return fmt.Errorf("安装包禁止包含 %s 类型文件: %s", ext, cleanName)
		}
	}
	// Project LICENSE is intentionally not fabricated or shipped at root.
	if base == "license" || base == "license.md" || base == "license.txt" {
		if cleanName == base {
			return fmt.Errorf("项目许可证尚未确定，安装包根目录不放置 %s（请写入 THIRD_PARTY_NOTICES.md）", base)
		}
	}
	return nil
}

// ValidatePayload validates zip structure, whitelist names, sizes and optional
// embedded install-manifest.json hashes. It never writes to disk.
func ValidatePayload(data []byte, vopts ValidateOptions) (*PayloadInfo, error) {
	vopts = vopts.withDefaults()
	if len(data) == 0 {
		return nil, fmt.Errorf("安装包 payload 为空")
	}
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, fmt.Errorf("payload 不是有效的 zip: %w", err)
	}
	if len(zr.File) == 0 {
		return nil, fmt.Errorf("payload zip 为空")
	}
	if len(zr.File) > vopts.MaxEntries {
		return nil, fmt.Errorf("payload 文件数 %d 超过上限 %d", len(zr.File), vopts.MaxEntries)
	}

	info := &PayloadInfo{Files: map[string]PayloadFile{}}
	var total uint64
	for _, f := range zr.File {
		clean, err := CleanZipName(f.Name)
		if err != nil {
			return nil, err
		}
		mode := f.Mode()
		if mode&os.ModeSymlink != 0 {
			return nil, fmt.Errorf("拒绝符号链接 zip 条目（防止逃逸）: %s", clean)
		}
		isDir := f.FileInfo().IsDir() || strings.HasSuffix(clean, "/")
		if isDir {
			continue
		}
		if !mode.IsRegular() {
			return nil, fmt.Errorf("拒绝非普通文件 zip 条目 %s（模式 %v）", clean, mode)
		}
		rel := strings.TrimSuffix(clean, "/")
		if err := CheckForbiddenName(rel); err != nil {
			return nil, err
		}
		if _, dup := info.Files[rel]; dup {
			return nil, fmt.Errorf("zip 内存在重复路径条目: %s", rel)
		}
		if f.UncompressedSize64 > uint64(vopts.MaxFileSize) {
			return nil, fmt.Errorf("文件 %s 解压后大小 %d 超过单文件上限 %d", rel, f.UncompressedSize64, vopts.MaxFileSize)
		}
		total += f.UncompressedSize64
		if total > uint64(vopts.MaxTotalSize) {
			return nil, fmt.Errorf("payload 解压总大小超过上限 %d 字节", vopts.MaxTotalSize)
		}
		rc, err := f.Open()
		if err != nil {
			return nil, fmt.Errorf("读取 zip 条目 %s 失败: %w", rel, err)
		}
		content, err := io.ReadAll(io.LimitReader(rc, vopts.MaxFileSize+1))
		_ = rc.Close()
		if err != nil {
			return nil, fmt.Errorf("解压 zip 条目 %s 失败: %w", rel, err)
		}
		if int64(len(content)) > vopts.MaxFileSize {
			return nil, fmt.Errorf("文件 %s 实际解压大小超过单文件上限 %d", rel, vopts.MaxFileSize)
		}
		info.Files[rel] = PayloadFile{
			Name:   rel,
			Data:   content,
			Mode:   mode.Perm(),
			SHA256: sha256Hex(content),
		}
	}

	if _, ok := info.Files["ag.exe"]; !ok {
		if _, ok := info.Files["ag"]; !ok {
			return nil, fmt.Errorf("payload 缺少终端主程序 ag 或 ag.exe")
		}
	}

	if mf, ok := info.Files[PackageManifestName]; ok {
		var pm PackageManifest
		if err := json.Unmarshal(mf.Data, &pm); err != nil {
			return nil, fmt.Errorf("解析 %s 失败: %w", PackageManifestName, err)
		}
		listed := map[string]PackageFileEntry{}
		for _, entry := range pm.Files {
			cn, err := CleanZipName(entry.Path)
			if err != nil || strings.HasSuffix(cn, "/") {
				return nil, fmt.Errorf("%s 含非法路径 %q", PackageManifestName, entry.Path)
			}
			if cn == PackageManifestName {
				continue
			}
			if err := CheckForbiddenName(cn); err != nil {
				return nil, err
			}
			listed[cn] = entry
		}
		for name, entry := range listed {
			pf, exists := info.Files[name]
			if !exists {
				return nil, fmt.Errorf("%s 声明的文件 %s 不在 zip 中", PackageManifestName, name)
			}
			if entry.SHA256 != "" && !strings.EqualFold(entry.SHA256, pf.SHA256) {
				return nil, fmt.Errorf("文件 %s 的 SHA-256 与白名单清单不符", name)
			}
			if entry.Size != 0 && entry.Size != int64(len(pf.Data)) {
				return nil, fmt.Errorf("文件 %s 的大小与白名单清单不符", name)
			}
		}
		for name := range info.Files {
			if name == PackageManifestName {
				continue
			}
			if _, ok := listed[name]; !ok {
				return nil, fmt.Errorf("文件 %s 未列入 %s 白名单", name, PackageManifestName)
			}
		}
		info.Manifest = &pm
	}

	return info, nil
}

// findBinary returns payload bytes for a command name like "ag", preferring the
// target OS extension and falling back to the alternate extension.
func (p *PayloadInfo) findBinary(base, goos string) (data []byte, found bool) {
	primary := exeName(base, goos)
	alt := base
	if goos != "windows" {
		alt = base + ".exe"
	}
	if pf, ok := p.Files[primary]; ok && !strings.Contains(primary, "/") {
		return pf.Data, true
	}
	if pf, ok := p.Files[alt]; ok {
		return pf.Data, true
	}
	return nil, false
}

// NonBinaryFiles returns payload entries that should be extracted under Prefix
// (documentation, sample config, icon, share/* resources, etc.), excluding root
// binaries and install-manifest.json.
func (p *PayloadInfo) NonBinaryFiles() map[string]PayloadFile {
	out := map[string]PayloadFile{}
	for name, pf := range p.Files {
		if name == PackageManifestName {
			continue
		}
		if !strings.Contains(name, "/") {
			lower := strings.ToLower(name)
			if lower == "ag" || lower == "ag.exe" || lower == "agw.exe" || lower == "agh" || lower == "agh.exe" || lower == "ag-core" || lower == "ag-core.exe" {
				continue
			}
		}
		out[name] = pf
	}
	return out
}
