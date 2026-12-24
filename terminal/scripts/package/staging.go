package main

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"aigentum/terminal/assets/icon"
	"aigentum/terminal/internal/install"
)

// StagingOptions configures whitelist staging directory assembly.
type StagingOptions struct {
	TerminalDir   string
	RootDir       string
	StagingDir    string
	Edition       string // terminal or full (aigentum-* also accepted)
	Version       string
	GOOS          string
	GOARCH        string
	AgBinary      string // optional file or directory containing prebuilt/stub ag
	AgwBinary     string // optional file or directory containing prebuilt/stub Windows GUI launcher agw
	AghBinary     string // optional file or directory containing prebuilt/stub agh
	AgCoreBinary  string // optional file or directory containing prebuilt/stub ag-core
	RuntimeDir    string // directory with patched wezterm-gui / wezterm (+ DLLs/mesa) for target GOOS
	SkipSelfCheck bool
}

func exeNameFor(base, goos string) string {
	if goos == "windows" {
		return base + ".exe"
	}
	return base
}

func roleForFile(rel string) string {
	lower := strings.ToLower(rel)
	if strings.HasPrefix(lower, "runtime/") {
		return "binary:runtime"
	}
	switch lower {
	case "ag", "ag.exe", "agw.exe":
		return "binary:terminal"
	case "agh", "agh.exe":
		return "binary:agent"
	case "ag-core", "ag-core.exe":
		return "binary:core"
	case "config.example.json":
		return "config-example"
	default:
		return "resource"
	}
}

// runtimeBinaryRel returns the staging-relative paths allowed for terminal binaries in runtime/.
func isAllowedRuntimeRel(rel, goos string) bool {
	lower := strings.ToLower(rel)
	switch lower {
	case "runtime/wezterm-gui", "runtime/wezterm-gui.exe",
		"runtime/wezterm", "runtime/wezterm.exe",
		"runtime/wezterm-mux-server", "runtime/wezterm-mux-server.exe":
		// Target-appropriate binary names only (no mixing Windows and Linux executables in one package).
		return strings.HasSuffix(lower, ".exe") == (goos == "windows")
	case "runtime/openconsole.exe":
		// Sideloaded ConPTY host deployed alongside conpty.dll on Windows.
		return goos == "windows"
	}
	rest := strings.TrimPrefix(lower, "runtime/")
	if rest == lower || strings.HasPrefix(lower, ".") {
		return false
	}
	if strings.HasPrefix(rest, "mesa/") {
		rest = strings.TrimPrefix(rest, "mesa/")
		if strings.Contains(rest, "/") {
			return false
		}
	} else if strings.Contains(rest, "/") {
		return false
	}
	return goos == "windows" && strings.HasSuffix(rest, ".dll")
}

// copyRuntimeIntoStaging copies the patched terminal runtime files from runtimeDir into stagingDir/runtime.
func copyRuntimeIntoStaging(runtimeDir, rootDir, stagingDir, goos, goarch string) (string, error) {
	rtDir := strings.TrimSpace(runtimeDir)
	if rtDir == "" {
		if goos != runtimeGOOS() || goarch != runtimeGOARCH() {
			return "", fmt.Errorf("交叉打包 %s/%s 必须显式提供目标平台的预编译终端 runtime 目录（RuntimeDir / --runtime-dir）", goos, goarch)
		}
		rtDir = filepath.Join(rootDir, "wezterm", "target", "release")
	}
	absRt, err := filepath.Abs(rtDir)
	if err != nil {
		return "", err
	}
	guiName := "wezterm-gui"
	if goos == "windows" {
		guiName = "wezterm-gui.exe"
	}
	if fi, err := os.Stat(filepath.Join(absRt, guiName)); err != nil || !fi.Mode().IsRegular() {
		return "", fmt.Errorf("runtime 目录 %s 缺少编译好的终端主程序 %s（请先编译补丁版 WezTerm，或通过 --runtime-dir 指定）", absRt, guiName)
	}

	destRoot := filepath.Join(stagingDir, "runtime")
	copied := 0
	entries, err := os.ReadDir(absRt)
	if err != nil {
		return "", err
	}
	for _, e := range entries {
		if e.IsDir() || e.Type()&os.ModeSymlink != 0 {
			continue
		}
		rel := filepath.ToSlash(filepath.Join("runtime", e.Name()))
		if !isAllowedRuntimeRel(rel, goos) {
			continue
		}
		if err := copyFile(filepath.Join(absRt, e.Name()), filepath.Join(stagingDir, filepath.FromSlash(rel)), 0o755); err != nil {
			return "", fmt.Errorf("复制 runtime 文件 %s 失败: %w", e.Name(), err)
		}
		copied++
	}
	if goos == "windows" {
		mesaDir := filepath.Join(absRt, "mesa")
		if ments, err := os.ReadDir(mesaDir); err == nil {
			for _, me := range ments {
				if me.IsDir() || me.Type()&os.ModeSymlink != 0 {
					continue
				}
				rel := "runtime/mesa/" + me.Name()
				if !isAllowedRuntimeRel(rel, goos) {
					continue
				}
				if err := copyFile(filepath.Join(mesaDir, me.Name()), filepath.Join(stagingDir, filepath.FromSlash(rel)), 0o644); err != nil {
					return "", fmt.Errorf("复制 runtime/mesa 文件 %s 失败: %w", me.Name(), err)
				}
				copied++
			}
		}
	}
	return destRoot, nil
}

// AssembleStaging populates StagingDir using strict whitelisting and writes
// install-manifest.json. It never copies entire working trees.
func AssembleStaging(ctx context.Context, opts StagingOptions) (*install.PackageManifest, error) {
	edition := install.NormalizeEdition(opts.Edition)
	if edition != install.EditionTerminal && edition != install.EditionFull {
		return nil, fmt.Errorf("未知打包版本 edition=%q", opts.Edition)
	}
	goos := opts.GOOS
	if goos == "" {
		goos = runtimeGOOS()
	}
	goarch := opts.GOARCH
	if goarch == "" {
		goarch = runtimeGOARCH()
	}
	version := opts.Version
	if version == "" {
		version = defaultVersion
	}
	termDir, err := resolveTerminalDir(opts.TerminalDir)
	if err != nil {
		return nil, err
	}
	rootDir := opts.RootDir
	if rootDir == "" {
		rootDir = filepath.Dir(termDir)
	}
	stagingDir := opts.StagingDir
	if stagingDir == "" {
		return nil, errors.New("StagingDir 不能为空")
	}
	if err := os.MkdirAll(stagingDir, 0o755); err != nil {
		return nil, err
	}

	// 1. ag binary (prebuilt path or go build ./cmd/ag).
	agDest := filepath.Join(stagingDir, exeNameFor("ag", goos))
	if opts.AgBinary != "" {
		src, err := resolveBinaryInput(opts.AgBinary, "ag", goos)
		if err != nil {
			return nil, err
		}
		if err := copyFile(src, agDest, 0o755); err != nil {
			return nil, fmt.Errorf("复制预构建 ag 失败: %w", err)
		}
	} else {
		cmdDir := filepath.Join(termDir, "cmd", "ag")
		if !dirHasGoFiles(cmdDir) {
			return nil, fmt.Errorf("未找到 %s 终端入口源码（目录不存在或无 .go 文件），无法构建 ag；请待 cmd/ag 完成后再打包，或传入预构建 --ag-binary", cmdDir)
		}
		// Windows 用 GUI 子系统构建：从 Explorer/双击等无控制台入口直接打开 ag.exe 时
		// 不再先弹出一个被系统分配的控制台窗口（Windows Terminal/ConHost）再关闭。
		// 它在 cmd/bash 中仍继承父控制台与标准句柄，命令行子命令与 __exec 正常工作。
		var agLdflags []string
		if goos == "windows" {
			agLdflags = []string{"-ldflags", "-H=windowsgui"}
		}
		if err := runGoBuild(ctx, termDir, goos, goarch, agLdflags, agDest, "./cmd/ag"); err != nil {
			return nil, fmt.Errorf("构建 ./cmd/ag 失败: %w", err)
		}
	}

	// Windows GUI 子系统启动器 agw.exe（Win+R/开始菜单入口，避免 ag.exe 自身控制台闪现）。
	if goos == "windows" {
		agwDest := filepath.Join(stagingDir, "agw.exe")
		if opts.AgwBinary != "" {
			src, err := resolveBinaryInput(opts.AgwBinary, "agw", goos)
			if err != nil {
				return nil, err
			}
			if err := copyFile(src, agwDest, 0o755); err != nil {
				return nil, fmt.Errorf("复制预构建 agw 失败: %w", err)
			}
		} else {
			if err := runGoBuild(ctx, termDir, goos, goarch, []string{"-ldflags", "-H=windowsgui"}, agwDest, "./cmd/agw"); err != nil {
				return nil, fmt.Errorf("构建 ./cmd/agw 失败: %w", err)
			}
		}
	}

	// 2. full edition extras: agh and ag-core in same directory as ag.
	if edition == install.EditionFull {
		aghDest := filepath.Join(stagingDir, exeNameFor("agh", goos))
		coreDest := filepath.Join(stagingDir, exeNameFor("ag-core", goos))
		if opts.AghBinary != "" {
			src, err := resolveBinaryInput(opts.AghBinary, "agh", goos)
			if err != nil {
				return nil, err
			}
			if err := copyFile(src, aghDest, 0o755); err != nil {
				return nil, err
			}
		} else {
			if !dirHasGoFiles(filepath.Join(rootDir, "cmd", "ag-cui")) {
				return nil, fmt.Errorf("根模块缺少 cmd/ag-cui 源码: %s", filepath.Join(rootDir, "cmd", "ag-cui"))
			}
			ldflags := agCUILdflags(filepath.Join(rootDir, "cmd", "ag-cui"), version)
			if err := runGoBuild(ctx, rootDir, goos, goarch, ldflags, aghDest, "./cmd/ag-cui"); err != nil {
				return nil, fmt.Errorf("构建 ./cmd/ag-cui (agh) 失败: %w", err)
			}
		}
		if opts.AgCoreBinary != "" {
			src, err := resolveBinaryInput(opts.AgCoreBinary, "ag-core", goos)
			if err != nil {
				return nil, err
			}
			if err := copyFile(src, coreDest, 0o755); err != nil {
				return nil, err
			}
		} else {
			if !dirHasGoFiles(filepath.Join(rootDir, "cmd", "ag-core")) {
				return nil, fmt.Errorf("根模块缺少 cmd/ag-core 源码: %s", filepath.Join(rootDir, "cmd", "ag-core"))
			}
			if err := runGoBuild(ctx, rootDir, goos, goarch, nil, coreDest, "./cmd/ag-core"); err != nil {
				return nil, fmt.Errorf("构建 ./cmd/ag-core 失败: %w", err)
			}
		}
		// agh and ag-core must be side by side.
		if filepath.Dir(aghDest) != filepath.Dir(coreDest) || filepath.Dir(aghDest) != filepath.Dir(agDest) {
			return nil, errors.New("agh、ag-core 与 ag 必须位于同一命令目录")
		}
		// Native self-check `agh --help` (no model needed). Skip cross builds and stubs.
		if opts.AghBinary == "" && !opts.SkipSelfCheck && goos == runtimeGOOS() && goarch == runtimeGOARCH() {
			checkCtx, cancel := context.WithTimeout(ctx, 45*time.Second)
			cmd := exec.CommandContext(checkCtx, aghDest, "--help")
			cmd.Dir = stagingDir
			out, err := cmd.CombinedOutput()
			cancel()
			if err != nil {
				return nil, fmt.Errorf("构建后自检 %s --help 失败: %v\n%s", aghDest, err, string(out))
			}
		}
	}

	// 3. README.md (copy repo terminal/README.md if written, else generate into staging temp dir).
	readmeDest := filepath.Join(stagingDir, "README.md")
	repoReadme := filepath.Join(termDir, "README.md")
	if b, err := os.ReadFile(repoReadme); err == nil && len(bytes.TrimSpace(b)) > 0 {
		if err := writeFileBytes(readmeDest, b, 0o644); err != nil {
			return nil, err
		}
	} else {
		if err := writeFileBytes(readmeDest, []byte(fallbackREADME(version)), 0o644); err != nil {
			return nil, err
		}
	}

	// 4. THEMES.md
	themesDest := filepath.Join(stagingDir, "THEMES.md")
	repoThemes := filepath.Join(termDir, "THEMES.md")
	if b, err := os.ReadFile(repoThemes); err == nil && len(bytes.TrimSpace(b)) > 0 {
		if err := writeFileBytes(themesDest, b, 0o644); err != nil {
			return nil, err
		}
	} else {
		if err := writeFileBytes(themesDest, []byte(themesMarkdown()), 0o644); err != nil {
			return nil, err
		}
	}

	// 5. config.example.json (no keys) at root and share/aigentum/.
	cfgData, err := loadExampleConfig(rootDir)
	if err != nil {
		return nil, err
	}
	if err := writeFileBytes(filepath.Join(stagingDir, "config.example.json"), cfgData, 0o644); err != nil {
		return nil, err
	}
	if err := writeFileBytes(filepath.Join(stagingDir, "share", "aigentum", "config.example.json"), cfgData, 0o644); err != nil {
		return nil, err
	}

	// 6. Icon
	if err := writeFileBytes(filepath.Join(stagingDir, install.IconFileName), icon.SVG, 0o644); err != nil {
		return nil, err
	}
	if err := writeFileBytes(filepath.Join(stagingDir, install.IconICOFileName), icon.ICO, 0o644); err != nil {
		return nil, err
	}

	// 7. THIRD_PARTY_NOTICES.md with license texts from module cache & GOROOT.
	notices, err := generateThirdPartyNotices(ctx, termDir)
	if err != nil {
		return nil, err
	}
	if err := writeFileBytes(filepath.Join(stagingDir, "THIRD_PARTY_NOTICES.md"), []byte(notices), 0o644); err != nil {
		return nil, err
	}

	// 7.5 Bundled patched terminal runtime (wezterm-gui + wezterm + conpty/ANGLE/Mesa DLLs).
	if _, err := copyRuntimeIntoStaging(opts.RuntimeDir, rootDir, stagingDir, goos, goarch); err != nil {
		return nil, err
	}

	// 8. Strict whitelist validation + write install-manifest.json.
	return ValidateStagingDir(stagingDir, edition, version, goos, goarch)
}

// ValidateStagingDir validates every entry in stagingDir against the package
// whitelist and writes install-manifest.json listing all payload files.
func ValidateStagingDir(stagingDir, edition, version, goos, goarch string) (*install.PackageManifest, error) {
	edition = install.NormalizeEdition(edition)
	type foundFile struct {
		rel  string
		full string
	}
	var found []foundFile

	err := filepath.WalkDir(stagingDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.Type()&os.ModeSymlink != 0 {
			return fmt.Errorf("staging 白名单禁止符号链接: %s", path)
		}
		if d.IsDir() {
			return nil
		}
		if !d.Type().IsRegular() {
			return fmt.Errorf("staging 白名单只允许普通文件: %s", path)
		}
		rel, rerr := filepath.Rel(stagingDir, path)
		if rerr != nil {
			return rerr
		}
		relSlash := filepath.ToSlash(rel)
		if err := install.CheckForbiddenName(relSlash); err != nil {
			return err
		}
		if strings.HasPrefix(relSlash, "runtime/") && !isAllowedRuntimeRel(relSlash, goos) {
			return fmt.Errorf("文件 %s 不在允许的 runtime 文件类型白名单中", relSlash)
		}
		if relSlash == install.PackageManifestName {
			return nil // regenerated below
		}
		if !allowedStagingPath(relSlash, edition, goos) {
			return fmt.Errorf("文件 %s 不在 %s 安装包白名单中，拒绝打包", relSlash, edition)
		}
		found = append(found, foundFile{rel: relSlash, full: path})
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Slice(found, func(i, j int) bool { return found[i].rel < found[j].rel })

	required := []string{
		exeNameFor("ag", goos),
		"README.md",
		"THEMES.md",
		"config.example.json",
		"THIRD_PARTY_NOTICES.md",
		install.IconFileName,
	}
	if edition == install.EditionFull {
		required = append(required, exeNameFor("agh", goos), exeNameFor("ag-core", goos))
	} else {
		// Terminal edition must NOT contain agh or ag-core.
		for _, f := range found {
			b := strings.ToLower(f.rel)
			if b == "agh" || b == "agh.exe" || b == "ag-core" || b == "ag-core.exe" {
				return nil, fmt.Errorf("终端版安装包禁止包含完整 Agent 组件: %s", f.rel)
			}
		}
	}
	for _, req := range required {
		if _, err := os.Stat(filepath.Join(stagingDir, filepath.FromSlash(req))); err != nil {
			return nil, fmt.Errorf("staging 缺少必需文件 %s: %w", req, err)
		}
	}
	guiReq := "runtime/wezterm-gui"
	if goos == "windows" {
		guiReq = "runtime/wezterm-gui.exe"
	}
	if _, err := os.Stat(filepath.Join(stagingDir, filepath.FromSlash(guiReq))); err != nil {
		return nil, fmt.Errorf("staging 缺少内嵌终端主程序 %s: %w", guiReq, err)
	}

	// config.example.json must be valid JSON and must not carry a literal api_key.
	cfgBytes, err := os.ReadFile(filepath.Join(stagingDir, "config.example.json"))
	if err != nil || !json.Valid(cfgBytes) {
		return nil, fmt.Errorf("config.example.json 不是有效 JSON")
	}
	var cfgMap map[string]any
	if json.Unmarshal(cfgBytes, &cfgMap) == nil {
		if prov, ok := cfgMap["provider"].(map[string]any); ok {
			if k, exists := prov["api_key"]; exists && k != nil {
				if s, ok := k.(string); ok && strings.TrimSpace(s) != "" {
					return nil, errors.New("config.example.json 不得包含明文 api_key")
				}
			}
		}
	}

	pm := &install.PackageManifest{
		Product: install.ProductName,
		Edition: edition,
		Version: version,
		GOOS:    goos,
		Arch:    goarch,
		Files:   []install.PackageFileEntry{},
	}
	for _, f := range found {
		b, err := os.ReadFile(f.full)
		if err != nil {
			return nil, err
		}
		pm.Files = append(pm.Files, install.PackageFileEntry{
			Path:   f.rel,
			SHA256: install.SHA256Hex(b),
			Size:   int64(len(b)),
			Role:   roleForFile(f.rel),
		})
	}

	mb, err := json.MarshalIndent(pm, "", "  ")
	if err != nil {
		return nil, err
	}
	mb = append(mb, '\n')
	if err := writeFileBytes(filepath.Join(stagingDir, install.PackageManifestName), mb, 0o644); err != nil {
		return nil, err
	}
	return pm, nil
}

func allowedStagingPath(rel, edition, goos string) bool {
	if strings.HasPrefix(rel, "runtime/") {
		return isAllowedRuntimeRel(rel, goos)
	}
	switch rel {
	case "ag", "ag.exe", "README.md", "THEMES.md", "config.example.json", "THIRD_PARTY_NOTICES.md", install.IconFileName, install.IconICOFileName, "share/aigentum/config.example.json":
		return true
	}
	if goos == "windows" && rel == "agw.exe" {
		return true
	}
	if edition == install.EditionFull {
		switch rel {
		case "agh", "agh.exe", "ag-core", "ag-core.exe":
			return true
		}
	}
	return false
}

// BuildPayloadZip packs a validated staging directory into a deterministic zip.
func BuildPayloadZip(stagingDir string) ([]byte, error) {
	relPaths := []string{}
	err := filepath.WalkDir(stagingDir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		rel, rerr := filepath.Rel(stagingDir, p)
		if rerr != nil {
			return rerr
		}
		relPaths = append(relPaths, filepath.ToSlash(rel))
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Strings(relPaths)

	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	fixedTime := time.Date(1980, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, rel := range relPaths {
		full := filepath.Join(stagingDir, filepath.FromSlash(rel))
		b, err := os.ReadFile(full)
		if err != nil {
			return nil, err
		}
		mode := os.FileMode(0o644)
		base := strings.ToLower(rel)
		if base == "ag" || base == "ag.exe" || base == "agh" || base == "agh.exe" || base == "ag-core" || base == "ag-core.exe" ||
			(strings.HasPrefix(base, "runtime/") && !strings.HasSuffix(base, ".dll")) {
			mode = 0o755
		}
		hdr := &zip.FileHeader{
			Name:     rel,
			Method:   zip.Deflate,
			Modified: fixedTime,
		}
		hdr.SetMode(mode)
		w, err := zw.CreateHeader(hdr)
		if err != nil {
			return nil, err
		}
		if _, err := w.Write(b); err != nil {
			return nil, err
		}
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func dirHasGoFiles(dir string) bool {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".go") && !strings.HasSuffix(e.Name(), "_test.go") {
			return true
		}
	}
	return false
}

func resolveBinaryInput(input, base, goos string) (string, error) {
	fi, err := os.Stat(input)
	if err != nil {
		return "", fmt.Errorf("指定的二进制路径不存在 %s: %w", input, err)
	}
	if !fi.IsDir() {
		return input, nil
	}
	candidates := []string{
		filepath.Join(input, exeNameFor(base, goos)),
		filepath.Join(input, base),
		filepath.Join(input, base+".exe"),
	}
	for _, c := range candidates {
		if f, err := os.Stat(c); err == nil && f.Mode().IsRegular() {
			return c, nil
		}
	}
	return "", fmt.Errorf("目录 %s 中未找到二进制 %s", input, base)
}

func copyFile(src, dst string, mode os.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(dst), ".copy-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if _, err := io.Copy(tmp, in); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(mode); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, dst); err != nil {
		_ = os.Remove(dst)
		return os.Rename(tmpName, dst)
	}
	return nil
}

func writeFileBytes(path string, data []byte, mode os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, data, mode)
}

func runGoBuild(ctx context.Context, dir, goos, goarch string, ldflags []string, outPath string, pkg string) error {
	args := []string{"build", "-trimpath"}
	if len(ldflags) > 0 {
		args = append(args, ldflags...)
	}
	args = append(args, "-o", outPath, pkg)
	cmd := exec.CommandContext(ctx, "go", args...)
	cmd.Dir = dir
	cmd.Env = buildEnv(goos, goarch)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("go %s (dir=%s) 失败: %v\n%s", strings.Join(args, " "), dir, err, string(out))
	}
	return nil
}

func buildEnv(goos, goarch string) []string {
	env := os.Environ()
	set := func(k, v string) {
		prefix := k + "="
		next := env[:0]
		for _, e := range env {
			if strings.HasPrefix(strings.ToUpper(e), strings.ToUpper(prefix)) {
				continue
			}
			next = append(next, e)
		}
		env = append(next, prefix+v)
	}
	if goos != "" {
		set("GOOS", goos)
	}
	if goarch != "" {
		set("GOARCH", goarch)
	}
	set("CGO_ENABLED", "0")
	set("GOTOOLCHAIN", "local")
	return env
}

var buildVersionVarRE = regexp.MustCompile(`(?m)(^\s*buildVersion\s*(?:=|\s+string\b)|\bvar\s+buildVersion\b)`)

func agCUILdflags(cuiDir, version string) []string {
	entries, err := os.ReadDir(cuiDir)
	if err != nil {
		return nil
	}
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		b, err := os.ReadFile(filepath.Join(cuiDir, name))
		if err != nil {
			continue
		}
		if buildVersionVarRE.Match(b) {
			return []string{"-ldflags", "-X main.buildVersion=" + version}
		}
	}
	return nil
}

func parseGoMod(termDir string) (string, map[string]string, error) {
	b, err := os.ReadFile(filepath.Join(termDir, "go.mod"))
	if err != nil {
		return "", nil, err
	}
	goVer := "1.24"
	reqs := map[string]string{}
	inBlock := false
	lineRe := regexp.MustCompile(`^([a-zA-Z0-9][a-zA-Z0-9._~/-]*)\s+(v\S+)`)
	for _, rawLine := range strings.Split(string(b), "\n") {
		line := strings.TrimSpace(strings.SplitN(rawLine, "//", 2)[0])
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "go ") {
			goVer = strings.TrimSpace(strings.TrimPrefix(line, "go "))
		}
		if strings.HasPrefix(line, "require (") || line == "require(" {
			inBlock = true
			continue
		}
		if inBlock && line == ")" {
			inBlock = false
			continue
		}
		rest := line
		if strings.HasPrefix(line, "require ") {
			rest = strings.TrimSpace(strings.TrimPrefix(line, "require "))
		} else if !inBlock {
			continue
		}
		m := lineRe.FindStringSubmatch(rest)
		if len(m) == 3 {
			reqs[m[1]] = m[2]
		}
	}
	return goVer, reqs, nil
}

func goEnvValue(ctx context.Context, name string) (string, error) {
	cmd := exec.CommandContext(ctx, "go", "env", name)
	cmd.Env = buildEnv("", "")
	out, err := cmd.Output()
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

func loadExampleConfig(rootDir string) ([]byte, error) {
	candidate := filepath.Join(rootDir, "docs", "terminal", "examples", "config.json")
	if b, err := os.ReadFile(candidate); err == nil && len(bytes.TrimSpace(b)) > 0 && json.Valid(b) {
		// Ensure example has no literal api_key.
		var m map[string]any
		if json.Unmarshal(b, &m) == nil {
			if prov, ok := m["provider"].(map[string]any); ok {
				if s, ok := prov["api_key"].(string); ok && strings.TrimSpace(s) != "" {
					return nil, errors.New("仓库 docs/terminal/examples/config.json 含有 api_key，拒绝打包")
				}
			}
		}
		return b, nil
	}
	// Fallback minimal no-key example.
	fallback := map[string]any{
		"version": 1,
		"host": map[string]any{
			"wezterm": "",
			"shell":   "",
		},
		"appearance": map[string]any{
			"scheme":    "dark",
			"font":      "",
			"font_size": 12,
			"colors": map[string]any{
				"accent": "#8EC5FF",
			},
		},
		"provider": map[string]any{
			"url":         "",
			"model":       "",
			"api_key_env": "AIGENTUM_TERMINAL_KEY",
		},
		"skills": map[string]any{
			"roots": []string{"~/.agents/skills", "~/.claude/skills", "~/.codex/skills", "~/.aigentum/skills"},
			"auto":  true,
		},
		"limits": map[string]any{
			"max_commands":            3,
			"max_requests":            6,
			"command_timeout_seconds": 30,
			"request_timeout_seconds": 60,
			"context_bytes":           16384,
		},
	}
	b, err := json.MarshalIndent(fallback, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(b, '\n'), nil
}

func generateThirdPartyNotices(ctx context.Context, termDir string) (string, error) {
	goVer, reqs, err := parseGoMod(termDir)
	if err != nil {
		return "", err
	}
	gomodcache, err := goEnvValue(ctx, "GOMODCACHE")
	if err != nil || gomodcache == "" {
		return "", fmt.Errorf("无法确定 GOMODCACHE 以核对许可证: %v", err)
	}
	goroot, err := goEnvValue(ctx, "GOROOT")
	if err != nil || goroot == "" {
		return "", fmt.Errorf("无法确定 GOROOT 以核对 Go 运行时许可证: %v", err)
	}

	purposeMap := map[string]string{
		"mvdan.cc/sh/v3":                "解析多行 Shell 命令的逐条审批边界",
		"github.com/mattn/go-runewidth": "终端字符显示宽度计算（内嵌助手与提示界面）",
		"github.com/rivo/uniseg":        "Unicode 字素簇切分（光标与字符串宽度）",
		"golang.org/x/sys":              "系统调用接口（终端进程控制与 Windows 用户环境/注册表接口）",
		"golang.org/x/term":             "终端原始模式与尺寸查询（行编辑与密码输入）",
		"gopkg.in/yaml.v3":              "Skill 元数据 YAML front matter 解析",
	}
	knownLicenses := map[string]string{
		"mvdan.cc/sh/v3":                "BSD-3-Clause",
		"github.com/mattn/go-runewidth": "MIT",
		"github.com/rivo/uniseg":        "MIT",
		"golang.org/x/sys":              "BSD-3-Clause",
		"golang.org/x/term":             "BSD-3-Clause",
		"gopkg.in/yaml.v3":              "MIT AND Apache-2.0",
	}

	var mods []string
	for m := range reqs {
		if m == "aigentum/terminal" || strings.HasPrefix(m, "aigentum/") {
			continue
		}
		mods = append(mods, m)
	}
	sort.Strings(mods)

	var sb strings.Builder
	sb.WriteString("# AIgentum Terminal / AIgentum Full 第三方组件与许可证声明\n\n")
	sb.WriteString("## 重要许可与发布限制\n\n")
	sb.WriteString("- **本项目（AIgentum）源码采用 MIT 许可证**（Copyright (c) 2026 AIgentum contributors），许可证原文见本节末尾「AIgentum 许可证原文（MIT）」。\n")
	sb.WriteString("- 本包在 `runtime/` 目录内嵌**基于 WezTerm 源码快照（上游提交 `d3ea91de7c80dbf1d4833c1e636ca4c9efe42630`）自行编译并做最小补丁的终端二进制**（`wezterm-gui` 等）。WezTerm 上游采用 MIT 许可证（Copyright (c) 2018-Present Wez Furlong），其许可证原文见本节末尾「WezTerm 许可证原文」。Windows 运行时目录随附的 `conpty.dll` 与 `OpenConsole.exe`（MIT）、ANGLE `libEGL.dll`/`libGLESv2.dll`（BSD-3-Clause）与 Mesa `mesa/opengl32.dll`（MIT）为 WezTerm 构建脚本产出的官方依赖组件，各自遵循其上游开源许可证。\n")
	sb.WriteString("- 本包**不包含** Git Bash / Git for Windows 二进制、用户 Skill、用户配置或密钥。Git Bash 由用户环境独立安装（主要为 GPL-2.0 等各自组件许可）。\n")
	sb.WriteString("- 完整版附带的 `agh` 与 `ag-core` 由仓库根模块 `cmd/ag-cui` 与 `cmd/ag-core` 同版本构建；完整版/终端版的 Go 依赖许可见下。第三方 Go 许可证原文直接取自本机 Go 模块缓存与 GOROOT。\n\n")

	if projLic, err := os.ReadFile(filepath.Join(filepath.Dir(termDir), "LICENSE")); err == nil && len(projLic) > 0 {
		sb.WriteString("## AIgentum 许可证原文（MIT）\n\n适用于本安装包中的 `ag`、`agw`、`agh`、`ag-core` 等本项目二进制及其源码。\n\n```text\n")
		sb.Write(projLic)
		if !bytes.HasSuffix(projLic, []byte("\n")) {
			sb.WriteByte('\n')
		}
		sb.WriteString("```\n\n")
	}

	if wezLic, err := os.ReadFile(filepath.Join(filepath.Dir(termDir), "wezterm", "LICENSE.md")); err == nil && len(wezLic) > 0 {
		sb.WriteString("## WezTerm 许可证原文（MIT）\n\n")
		sb.WriteString("适用于 `runtime/` 下基于 WezTerm 源码编译的终端二进制（上游提交 `d3ea91de7c80dbf1d4833c1e636ca4c9efe42630`）。\n\n```text\n")
		sb.Write(wezLic)
		if !bytes.HasSuffix(wezLic, []byte("\n")) {
			sb.WriteByte('\n')
		}
		sb.WriteString("```\n\n")
	}

	// Go runtime
	goLicPath := filepath.Join(goroot, "LICENSE")
	goLic, _ := os.ReadFile(goLicPath)
	sb.WriteString("## Go 运行时（BSD-3-Clause）\n\n")
	goToolVer := ""
	if vb, err := exec.CommandContext(ctx, "go", "version").Output(); err == nil {
		goToolVer = strings.TrimSpace(string(vb))
	}
	fmt.Fprintf(&sb, "随 Go 编译工具链链接的标准库与运行时（%s）。模块构建路径 go=%s，许可：BSD-3-Clause。\n\n", goToolVer, goVer)
	if len(goLic) > 0 {
		sb.WriteString("原文（`" + filepath.ToSlash(goLicPath) + "`）：\n\n```text\n")
		sb.Write(goLic)
		if !bytes.HasSuffix(goLic, []byte("\n")) {
			sb.WriteByte('\n')
		}
		sb.WriteString("```\n\n")
	}

	sb.WriteString("## 第三方 Go 模块依赖清单\n\n")
	sb.WriteString("| 模块路径 | 版本 | 许可证 | 用途 |\n| --- | --- | --- | --- |\n")
	for _, m := range mods {
		v := reqs[m]
		lic := knownLicenses[m]
		if lic == "" {
			lic = "见下方原文"
		}
		purpose := purposeMap[m]
		if purpose == "" {
			purpose = "Go 依赖"
		}
		fmt.Fprintf(&sb, "| `%s` | %s | %s | %s |\n", m, v, lic, purpose)
	}
	sb.WriteByte('\n')

	sb.WriteString("## 第三方模块许可证原文\n\n")
	for _, m := range mods {
		v := reqs[m]
		lic := knownLicenses[m]
		if lic == "" {
			lic = "见下方原文"
		}
		modDir := filepath.Join(gomodcache, filepath.FromSlash(m+"@"+v))
		if _, err := os.Stat(modDir); err != nil {
			// Fallback to go list for module cache dir.
			cmd := exec.CommandContext(ctx, "go", "list", "-m", "-f", "{{.Dir}}", m+"@"+v)
			cmd.Dir = termDir
			cmd.Env = append(buildEnv("", ""), "GOPROXY=off")
			if out, lerr := cmd.Output(); lerr == nil {
				modDir = strings.TrimSpace(string(out))
			}
		}
		files := findLicenseFiles(modDir)
		fmt.Fprintf(&sb, "### `%s` %s — %s\n\n", m, v, lic)
		fmt.Fprintf(&sb, "模块路径：`%s@%s`（缓存目录：`%s`）\n\n", m, v, filepath.ToSlash(modDir))
		if len(files) == 0 {
			sb.WriteString("未能在本地模块缓存中找到 LICENSE 文件；构建脚本保留此提示，公开发布前须人工核补许可证原文。\n\n")
			continue
		}
		for _, lf := range files {
			content, rerr := os.ReadFile(lf)
			if rerr != nil {
				continue
			}
			fmt.Fprintf(&sb, "文件 `%s`：\n\n```text\n", strings.ToLower(filepath.Base(lf)))
			sb.Write(content)
			if !bytes.HasSuffix(content, []byte("\n")) {
				sb.WriteByte('\n')
			}
			sb.WriteString("```\n\n")
		}
	}
	return sb.String(), nil
}

func findLicenseFiles(dir string) []string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var primary []string
	var notices []string
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		up := strings.ToUpper(e.Name())
		if strings.HasPrefix(up, "LICENSE") || strings.HasPrefix(up, "LICENCE") || strings.HasPrefix(up, "COPYING") {
			primary = append(primary, filepath.Join(dir, e.Name()))
		} else if strings.HasPrefix(up, "NOTICE") {
			notices = append(notices, filepath.Join(dir, e.Name()))
		}
	}
	sort.Strings(primary)
	sort.Strings(notices)
	return append(primary, notices...)
}

func resolveTerminalDir(given string) (string, error) {
	if given != "" {
		abs, err := filepath.Abs(given)
		if err != nil {
			return "", err
		}
		return abs, nil
	}
	cwd, err := os.Getwd()
	if err != nil {
		return "", err
	}
	dir := cwd
	for i := 0; i < 5; i++ {
		gm := filepath.Join(dir, "go.mod")
		if b, rerr := os.ReadFile(gm); rerr == nil && strings.Contains(string(b), "module aigentum/terminal") {
			return dir, nil
		}
		// Also support running from repo root where terminal/go.mod lives.
		sub := filepath.Join(dir, "terminal", "go.mod")
		if b, rerr := os.ReadFile(sub); rerr == nil && strings.Contains(string(b), "module aigentum/terminal") {
			return filepath.Join(dir, "terminal"), nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	return "", errors.New("无法定位 terminal 模块目录（含 module aigentum/terminal 的 go.mod），请用 --terminal-dir 指定")
}
