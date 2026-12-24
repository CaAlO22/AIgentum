package install

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"aigentum/terminal/assets/icon"
)

// Install installs the payload into the resolved target directories, registering
// application entry, PATH command directory (Windows registry / simulated env.json),
// and Windows uninstall entry. Preflight conflicts abort before any writes.
func Install(ctx context.Context, opts Options) (*Result, error) {
	rawEdition := opts.Bundle.Edition
	opts.normalize()
	rp := resolvePaths(opts)
	windowsLike := rp.GOOS == "windows"

	res := newResult("install", opts, opts.Bundle.Edition, opts.Bundle.Version)
	res.Prefix = rp.Prefix
	res.BinDir = rp.BinDir
	res.PathEntry = rp.BinDir

	// Verify outer payload integrity when a digest is known.
	expectedSHA := opts.PayloadSHA256
	if expectedSHA == "" {
		expectedSHA = opts.Bundle.SHA256
	}
	if expectedSHA != "" {
		actual := sha256Hex(opts.Payload)
		if !strings.EqualFold(actual, expectedSHA) {
			msg := fmt.Sprintf("payload.zip SHA-256 校验失败：期望 %s，实际 %s", expectedSHA, actual)
			res.Error = msg
			return res, fmt.Errorf("%s", msg)
		}
	}

	info, err := ValidatePayload(opts.Payload, ValidateOptions{
		MaxFileSize:  opts.MaxFileSize,
		MaxTotalSize: opts.MaxTotalSize,
		MaxEntries:   opts.MaxEntries,
	})
	if err != nil {
		res.Error = err.Error()
		return res, err
	}

	edition := rawEdition
	if edition == "" && info.Manifest != nil {
		edition = info.Manifest.Edition
	}
	edition = NormalizeEdition(edition)
	if edition != EditionTerminal && edition != EditionFull {
		msg := fmt.Sprintf("未知安装包版本类型 edition=%q（仅支持 terminal 或 full）", edition)
		res.Error = msg
		return res, fmt.Errorf("%s", msg)
	}
	res.Edition = edition

	// Load previous manifest (for managed-file ownership and upgrades).
	prev, err := loadPreviousManifest(opts.Prefix, rp)
	if err != nil {
		res.Warnings = append(res.Warnings, fmt.Sprintf("读取旧安装清单时遇到问题，将按全新安装预检处理: %v", err))
	}
	managedSet := managedSetFromManifest(prev, windowsLike)

	// Read current PATH entries for conflict checks (no writes yet).
	pathEntries, regType, err := currentPathEntries(opts, rp, windowsLike)
	if err != nil {
		res.Error = err.Error()
		return res, err
	}

	// Preflight: payload completeness for full edition.
	if edition == EditionFull {
		if _, ok := info.findBinary("agh", rp.GOOS); !ok {
			msg := "完整版安装包缺少 agh 二进制"
			res.Error = msg
			return res, fmt.Errorf("%s", msg)
		}
		if _, ok := info.findBinary("ag-core", rp.GOOS); !ok {
			msg := "完整版安装包缺少 ag-core 二进制"
			res.Error = msg
			return res, fmt.Errorf("%s", msg)
		}
	}

	// Preflight: conflict detection (unmanaged ag/ag.exe in BinDir or PATH, and
	// unmanaged agh/agh.exe for full installs).
	conflicts := findConflicts(rp, edition, pathEntries, managedSet, windowsLike)
	if len(conflicts) > 0 {
		var sb strings.Builder
		sb.WriteString("安装预检发现命令冲突，已拒绝安装（未覆盖任何文件，未修改 PATH、快捷方式或注册表）：")
		for _, c := range conflicts {
			sb.WriteString("\n  - ")
			sb.WriteString(c)
		}
		sb.WriteString("\n处理方法：1) 使用 --bin-dir <其他目录> 指定其他命令目录；或 2) 先卸载原程序后再安装；或 3) 若上述文件是遗留垃圾且确认不再需要，请先手动移走。本安装器绝不会通过调整 PATH 顺序抢占命令。")
		msg := sb.String()
		res.OK = false
		res.Conflicts = conflicts
		res.Error = msg
		return res, &ConflictError{Paths: conflicts, Detail: msg}
	}

	// Compute what components will be removed (e.g. full -> terminal switch).
	removedComponents := []string{}
	if prev != nil {
		oldEdition := NormalizeEdition(prev.Edition)
		if oldEdition == EditionFull && edition == EditionTerminal {
			removedComponents = append(removedComponents, "agh", "ag-core")
			res.Warnings = append(res.Warnings, fmt.Sprintf("从完整版切换到终端版将移除本安装器管理的组件: %s（保留用户配置与 Skill，不影响内嵌助手）。", strings.Join(removedComponents, ", ")))
		}
	}

	// Everything below writes to disk. Track newly created files for best-effort
	// rollback on failure so failed installs never leave half registrations.
	createdBefore := map[string]bool{}
	trackPath := func(p string) {
		if _, ok := createdBefore[p]; ok {
			return
		}
		_, err := os.Lstat(p)
		createdBefore[p] = os.IsNotExist(err)
	}
	rollback := func() {
		for p, wasNew := range createdBefore {
			if wasNew {
				if info, err := os.Lstat(p); err == nil && !info.IsDir() {
					_ = os.Remove(p)
				}
			}
		}
	}

	for _, d := range []string{rp.Prefix, rp.BinDir, rp.AppDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			rollback()
			res.Error = err.Error()
			return res, fmt.Errorf("创建目录 %s 失败: %w", d, err)
		}
	}

	managedFiles := []string{}
	writeManaged := func(path string, data []byte, mode os.FileMode) error {
		trackPath(path)
		if err := writeFileAtomic(path, data, mode); err != nil {
			return err
		}
		managedFiles = append(managedFiles, path)
		return nil
	}

	// 1. Binaries into BinDir (all same directory so agh finds ag-core next to it).
	agData, _ := info.findBinary("ag", rp.GOOS)
	agPath := filepath.Join(rp.BinDir, exeName("ag", rp.GOOS))
	if err := writeManaged(agPath, agData, 0o755); err != nil {
		rollback()
		res.Error = err.Error()
		return res, fmt.Errorf("写入 %s 失败: %w", agPath, err)
	}
	commands := []string{"ag"}
	launcherPath := agPath
	if rp.GOOS == "windows" {
		if agwData, ok := info.findBinary("agw", rp.GOOS); ok && len(agwData) > 0 {
			agwPath := filepath.Join(rp.BinDir, "agw.exe")
			if err := writeManaged(agwPath, agwData, 0o755); err != nil {
				rollback()
				res.Error = err.Error()
				return res, fmt.Errorf("写入 %s 失败: %w", agwPath, err)
			}
			launcherPath = agwPath
		}
	}

	if edition == EditionFull {
		aghData, _ := info.findBinary("agh", rp.GOOS)
		coreData, _ := info.findBinary("ag-core", rp.GOOS)
		aghPath := filepath.Join(rp.BinDir, exeName("agh", rp.GOOS))
		corePath := filepath.Join(rp.BinDir, exeName("ag-core", rp.GOOS))
		if err := writeManaged(aghPath, aghData, 0o755); err != nil {
			rollback()
			res.Error = err.Error()
			return res, fmt.Errorf("写入 %s 失败: %w", aghPath, err)
		}
		if err := writeManaged(corePath, coreData, 0o755); err != nil {
			rollback()
			res.Error = err.Error()
			return res, fmt.Errorf("写入 %s 失败: %w", corePath, err)
		}
		commands = append(commands, "agh")
	}

	// 2. Non-binary payload files under Prefix (docs, example config, icon, share/...).
	for rel, pf := range info.NonBinaryFiles() {
		dest := filepath.Join(rp.Prefix, filepath.FromSlash(rel))
		if !isWithinDir(dest, rp.Prefix, windowsLike) {
			rollback()
			msg := fmt.Sprintf("payload 路径越界，已拒绝: %s", rel)
			res.Error = msg
			return res, fmt.Errorf("%s", msg)
		}
		mode := os.FileMode(0o644)
		if strings.HasPrefix(rel, "runtime/") && !strings.HasSuffix(strings.ToLower(rel), ".dll") {
			mode = 0o755
		}
		if err := writeManaged(dest, pf.Data, mode); err != nil {
			rollback()
			res.Error = err.Error()
			return res, fmt.Errorf("写入 %s 失败: %w", dest, err)
		}
	}

	// Ensure icon is installed for desktop entries and documentation.
	iconPath := filepath.Join(rp.Prefix, IconFileName)
	if _, exists := info.Files[IconFileName]; !exists {
		if _, ok := info.NonBinaryFiles()[IconFileName]; !ok {
			// Also reuse any .svg / .png icon from payload root if present under another name.
			iconFound := false
			for name, pf := range info.Files {
				lower := strings.ToLower(name)
				if !strings.Contains(name, "/") && (strings.HasSuffix(lower, ".svg") || strings.HasSuffix(lower, ".png") || strings.HasSuffix(lower, ".ico")) {
					if err := writeManaged(iconPath, pf.Data, 0o644); err == nil {
						iconFound = true
					}
					break
				}
			}
			if !iconFound {
				_ = writeManaged(iconPath, []byte(defaultIconSVG), 0o644)
			}
		}
	}
	iconICOPath := filepath.Join(rp.Prefix, IconICOFileName)
	if windowsLike {
		if _, err := os.Stat(iconICOPath); err != nil {
			if err := writeManaged(iconICOPath, icon.ICO, 0o644); err != nil {
				rollback()
				res.Error = err.Error()
				return res, fmt.Errorf("写入 %s 失败: %w", iconICOPath, err)
			}
		}
	}

	// 3. Remove stale managed files from previous manifest (only files we recorded
	// and only inside BinDir/Prefix). Never touch foreign or user files.
	for _, oldFile := range prevFiles(prev) {
		if containsStringFold(managedFiles, oldFile, windowsLike) {
			continue
		}
		if oldFile == rp.AppEntry || oldFile == rp.UninstallEntry || oldFile == stateFilePath(prevPrefix(prev, rp.Prefix)) {
			continue
		}
		if !isWithinDir(oldFile, rp.BinDir, windowsLike) && !isWithinDir(oldFile, rp.Prefix, windowsLike) {
			continue
		}
		if fi, err := os.Lstat(oldFile); err == nil && fi.Mode().IsRegular() {
			_ = os.Remove(oldFile)
		}
	}

	// 4. Application entry and uninstall helper.
	appWorkDir := strings.TrimSpace(opts.HomeDir)
	if appWorkDir == "" {
		if h, err := os.UserHomeDir(); err == nil && h != "" {
			appWorkDir = h
		} else {
			appWorkDir = rp.BinDir
		}
	}
	if rp.GOOS == "windows" {
		trackPath(rp.AppEntry)
		if err := createHostShortcut(rp.AppEntry, ShortcutInfo{
			TargetPath:       launcherPath,
			Arguments:        "",
			WorkingDirectory: appWorkDir,
			IconLocation:     iconICOPath,
			WindowStyle:      1,
			AppUserModelID:   AppUserModelID,
		}); err != nil {
			rollback()
			res.Error = err.Error()
			return res, fmt.Errorf("创建开始菜单快捷方式失败: %w", err)
		}
		trackPath(rp.UninstallEntry)
		if err := createHostShortcut(rp.UninstallEntry, ShortcutInfo{
			TargetPath:       agPath,
			Arguments:        "uninstall --managed",
			WorkingDirectory: rp.BinDir,
			IconLocation:     iconICOPath,
			WindowStyle:      7,
		}); err != nil {
			rollback()
			res.Error = err.Error()
			return res, fmt.Errorf("创建卸载快捷方式失败: %w", err)
		}
	} else {
		trackPath(rp.AppEntry)
		if err := writeDesktopFile(rp.AppEntry, agPath, iconPath); err != nil {
			rollback()
			res.Error = err.Error()
			return res, err
		}
		script := "#!/bin/sh\nexec '" + strings.ReplaceAll(agPath, "'", "'\\''") + "' uninstall --managed \"$@\"\n"
		if err := writeManaged(rp.UninstallEntry, []byte(script), 0o755); err != nil {
			rollback()
			res.Error = err.Error()
			return res, fmt.Errorf("创建 Linux 卸载脚本失败: %w", err)
		}
		// Ensure executable bit on binaries even if payload lacked +x.
		_ = os.Chmod(agPath, 0o755)
		if edition == EditionFull {
			_ = os.Chmod(filepath.Join(rp.BinDir, exeName("agh", rp.GOOS)), 0o755)
			_ = os.Chmod(filepath.Join(rp.BinDir, exeName("ag-core", rp.GOOS)), 0o755)
		}
	}

	// 5. PATH and Uninstall registration (simulated or real).
	wasInPath := containsPath(pathEntries, rp.BinDir, windowsLike)
	pathAdded := !wasInPath
	if prev != nil && samePath(prev.BinDir, rp.BinDir, windowsLike) {
		pathAdded = prev.PathAdded || !wasInPath
	}

	newPathEntries := dedupePaths(pathEntries, windowsLike)
	// Remove duplicate occurrences of our BinDir, keeping position or appending once.
	newPathEntries = removePathEntry(newPathEntries, rp.BinDir, windowsLike)
	insertAt := len(newPathEntries)
	for i, e := range pathEntries {
		if samePath(e, rp.BinDir, windowsLike) {
			// Preserve original index (clamped to deduped slice bounds).
			if i < insertAt {
				insertAt = i
			}
			break
		}
	}
	if insertAt > len(newPathEntries) {
		insertAt = len(newPathEntries)
	}
	newPathEntries = append(newPathEntries, "")
	copy(newPathEntries[insertAt+1:], newPathEntries[insertAt:])
	newPathEntries[insertAt] = rp.BinDir

	uninstallValues := buildUninstallRegistryValues(rp, versionOrDefault(opts.Bundle.Version), agPath)

	if opts.SimRoot != "" {
		env, err := loadSimEnv(opts.SimRoot)
		if err != nil {
			rollback()
			res.Error = err.Error()
			return res, err
		}
		// Start from original env.PathEntries so user entries & order are preserved
		// except deduplicating our own BinDir to exactly one entry.
		env.PathEntries = applyOwnBinDirToEntries(env.PathEntries, rp.BinDir, windowsLike)
		env.Registry[simRegKey(EnvironmentRegistryKey, "Path", rp.GOOS)] = joinPathList(env.PathEntries, rp.GOOS)
		removeSimUninstallEntries(env.Registry)
		putSimUninstallValues(env.Registry, uninstallValues, rp.GOOS)
		if rp.GOOS == "windows" {
			putSimAppPaths(env.Registry, launcherPath, rp.BinDir, rp.GOOS)
			menuStore := newSimContextMenuStore(env.Registry)
			if opts.SkipContextMenu {
				_, warns, merr := removeContextMenu(menuStore)
				res.Warnings = append(res.Warnings, warns...)
				if merr != nil {
					rollback()
					res.Error = merr.Error()
					return res, fmt.Errorf("清理资源管理器右键菜单失败: %w", merr)
				}
			} else {
				_, warns, merr := installContextMenu(menuStore, launcherPath, iconICOPath)
				res.Warnings = append(res.Warnings, warns...)
				if merr != nil {
					rollback()
					res.Error = merr.Error()
					return res, fmt.Errorf("注册资源管理器右键菜单失败: %w", merr)
				}
			}
		}
		if err := saveSimEnv(opts.SimRoot, env); err != nil {
			rollback()
			res.Error = err.Error()
			return res, fmt.Errorf("写入模拟环境 env.json 失败: %w", err)
		}
	} else if runtime.GOOS == "windows" && rp.GOOS == "windows" {
		if err := realPathSet(newPathEntries, rp.GOOS, regType); err != nil {
			rollback()
			res.Error = err.Error()
			return res, fmt.Errorf("写入 HKCU Environment Path 失败: %w", err)
		}
		if err := realUninstallSet(uninstallValues); err != nil {
			rollback()
			res.Error = err.Error()
			return res, fmt.Errorf("写入卸载注册表项失败: %w", err)
		}
		if err := realAppPathsSet(launcherPath, rp.BinDir); err != nil {
			rollback()
			res.Error = err.Error()
			return res, fmt.Errorf("写入 App Paths（Win+R ag）注册表项失败: %w", err)
		}
		menuStore := newRealContextMenuStore()
		if opts.SkipContextMenu {
			_, warns, merr := removeContextMenu(menuStore)
			res.Warnings = append(res.Warnings, warns...)
			if merr != nil {
				rollback()
				res.Error = merr.Error()
				return res, fmt.Errorf("清理资源管理器右键菜单失败: %w", merr)
			}
		} else {
			_, warns, merr := installContextMenu(menuStore, launcherPath, iconICOPath)
			res.Warnings = append(res.Warnings, warns...)
			if merr != nil {
				rollback()
				res.Error = merr.Error()
				return res, fmt.Errorf("注册资源管理器右键菜单失败: %w", merr)
			}
		}
	} else if rp.GOOS != "windows" {
		// Real Linux: never modify shell startup scripts. Warn if BinDir not on PATH.
		osPath := splitPathList(os.Getenv("PATH"), rp.GOOS)
		if !containsPath(osPath, rp.BinDir, false) {
			res.Warnings = append(res.Warnings, fmt.Sprintf("命令目录 %s 当前不在环境变量 PATH 中。请通过系统或桌面环境设置将 %s 加入用户 PATH 后重开终端（本安装器不会修改 ~/.bashrc、~/.profile 或 ~/.zshrc 等启动脚本）。", rp.BinDir, rp.BinDir))
		}
	}

	// 6. Persist state manifest and BinDir pointer last.
	manifestPath := stateFilePath(rp.Prefix)
	pointerPath := pointerFilePath(rp.BinDir)
	allManaged := append([]string{}, managedFiles...)
	allManaged = append(allManaged, rp.AppEntry, rp.UninstallEntry, manifestPath, pointerPath)
	allManaged = dedupeStrings(allManaged, windowsLike)

	m := &Manifest{
		SchemaVersion:  1,
		Product:        ProductName,
		Edition:        edition,
		Version:        versionOrDefault(opts.Bundle.Version),
		GOOS:           rp.GOOS,
		Arch:           opts.Arch,
		Prefix:         rp.Prefix,
		BinDir:         rp.BinDir,
		AppDir:         rp.AppDir,
		UninstallDir:   rp.UninstallDir,
		AppEntry:       rp.AppEntry,
		UninstallEntry: rp.UninstallEntry,
		PathEntry:      rp.BinDir,
		PathAdded:      pathAdded,
		Files:          sortStrings(allManaged),
		Commands:       commands,
		InstalledAt:    opts.nowString(),
	}
	if rp.GOOS == "windows" {
		m.RegistryKey = UninstallRegistryKey
		m.RegistryValues = uninstallValues
	}
	mb, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		rollback()
		return res, err
	}
	if err := writeFileAtomic(manifestPath, mb, 0o644); err != nil {
		rollback()
		res.Error = err.Error()
		return res, fmt.Errorf("写入安装清单 %s 失败: %w", manifestPath, err)
	}
	ptrData, _ := json.MarshalIndent(installPointer{Prefix: rp.Prefix, StateFile: manifestPath}, "", "  ")
	if err := writeFileAtomic(pointerPath, ptrData, 0o644); err != nil {
		rollback()
		res.Error = err.Error()
		return res, fmt.Errorf("写入安装指针文件失败: %w", err)
	}

	res.OK = true
	res.Files = m.Files
	res.Commands = commands
	res.AppEntry = rp.AppEntry
	res.PathEntry = rp.BinDir
	res.RemovedComponents = removedComponents
	res.Warnings = append(res.Warnings, probeDependencies(opts)...)
	res.PreservedPaths = configAndSkillDirs(opts.HomeDir, rp.GOOS)
	return res, nil
}

// SwitchRemovalPreview 在不写盘的前提下预读安装清单，返回完整版切到终端版将移除的受管组件。
func SwitchRemovalPreview(opts Options) []string {
	opts.normalize()
	rp := resolvePaths(opts)
	prev, err := loadPreviousManifest(opts.Prefix, rp)
	if err != nil || prev == nil || NormalizeEdition(prev.Edition) != EditionFull || NormalizeEdition(opts.Bundle.Edition) != EditionTerminal {
		return nil
	}
	return []string{"agh", "ag-core"}
}

func versionOrDefault(v string) string {
	if strings.TrimSpace(v) == "" {
		return DefaultVersion
	}
	return v
}

func prevFiles(m *Manifest) []string {
	if m == nil {
		return nil
	}
	return m.Files
}

func prevPrefix(m *Manifest, fallback string) string {
	if m != nil && m.Prefix != "" {
		return m.Prefix
	}
	return fallback
}

func containsStringFold(list []string, s string, fold bool) bool {
	for _, item := range list {
		if samePath(item, s, fold) {
			return true
		}
	}
	return false
}

func applyOwnBinDirToEntries(entries []string, binDir string, windowsLike bool) []string {
	// Preserve all non-BinDir entries and their order; keep first BinDir position.
	out := make([]string, 0, len(entries)+1)
	inserted := false
	for _, e := range entries {
		if strings.TrimSpace(e) == "" {
			continue
		}
		if samePath(e, binDir, windowsLike) {
			if !inserted {
				out = append(out, binDir)
				inserted = true
			}
			continue
		}
		out = append(out, e)
	}
	if !inserted {
		out = append(out, binDir)
	}
	return out
}

func currentPathEntries(opts Options, rp resolvedPaths, windowsLike bool) ([]string, uint32, error) {
	if opts.SimRoot != "" {
		env, err := loadSimEnv(opts.SimRoot)
		if err != nil {
			return nil, 0, err
		}
		return dedupePaths(env.PathEntries, windowsLike), 2, nil
	}
	if runtime.GOOS == "windows" && rp.GOOS == "windows" {
		entries, vt, err := realPathGet(rp.GOOS)
		return dedupePaths(entries, windowsLike), vt, err
	}
	return splitPathList(os.Getenv("PATH"), rp.GOOS), 0, nil
}

func findConflicts(rp resolvedPaths, edition string, pathEntries []string, managedSet map[string]bool, windowsLike bool) []string {
	conflictPaths := []string{}
	seen := map[string]bool{}
	addConflict := func(p string) {
		k := pathKey(p, windowsLike)
		if !seen[k] {
			seen[k] = true
			conflictPaths = append(conflictPaths, p)
		}
	}

	checkCmdInDir := func(dir, base string) {
		names := []string{base}
		if windowsLike {
			// On Windows both bare "ag" and "ag.exe" can be executed (Git Bash / CMD).
			names = append(names, base+".exe")
		}
		for _, n := range names {
			p := filepath.Join(dir, n)
			if fileExistsRegular(p) && !managedSet[pathKey(p, windowsLike)] {
				addConflict(p)
			}
		}
	}

	// BinDir checks (ag always; agh and ag-core for full).
	checkCmdInDir(rp.BinDir, "ag")
	if edition == EditionFull {
		checkCmdInDir(rp.BinDir, "agh")
		// Also protect ag-core binary in our BinDir from being overwritten.
		for _, n := range []string{exeName("ag-core", rp.GOOS)} {
			p := filepath.Join(rp.BinDir, n)
			if fileExistsRegular(p) && !managedSet[pathKey(p, windowsLike)] {
				addConflict(p)
			}
		}
	}

	// PATH directory checks (foreign ag in PATH or earlier in PATH order).
	checkedDirs := map[string]bool{}
	for _, dir := range pathEntries {
		dk := pathKey(dir, windowsLike)
		if dir == "" || checkedDirs[dk] {
			continue
		}
		checkedDirs[dk] = true
		// BinDir already checked above; skip re-checking duplicates but results dedupe anyway.
		checkCmdInDir(dir, "ag")
		if edition == EditionFull {
			checkCmdInDir(dir, "agh")
		}
	}
	return sortStrings(conflictPaths)
}

func buildUninstallRegistryValues(rp resolvedPaths, version, agPath string) map[string]any {
	var uninstallStr string
	if rp.GOOS == "windows" {
		uninstallStr = `"` + agPath + `" uninstall --managed`
	} else {
		uninstallStr = `"` + rp.UninstallEntry + `" --yes`
	}
	vals := map[string]any{
		"DisplayName":     ProductName,
		"DisplayVersion":  version,
		"InstallLocation": rp.Prefix,
		"UninstallString": uninstallStr,
		"NoModify":        1,
		"NoRepair":        1,
	}
	if rp.GOOS == "windows" {
		vals["DisplayIcon"] = filepath.Join(rp.Prefix, IconICOFileName)
	}
	return vals
}

func simRegPrefix(goos string) string {
	return `HKCU\`
}

func simRegKey(keyPath, valueName, goos string) string {
	return simRegPrefix(goos) + keyPath + `\` + valueName
}

func removeSimUninstallEntries(reg map[string]any) {
	needle := strings.ToLower(UninstallRegistryKey)
	appNeedle := strings.ToLower(AppPathsRegistryKey)
	for k := range reg {
		lk := strings.ToLower(k)
		if strings.Contains(lk, needle) || strings.Contains(lk, appNeedle) {
			delete(reg, k)
		}
	}
}

func putSimAppPaths(reg map[string]any, agPath, binDir string, goos string) {
	reg[simRegKey(AppPathsRegistryKey, "(Default)", goos)] = agPath
	reg[simRegKey(AppPathsRegistryKey, "Path", goos)] = binDir
}

func putSimUninstallValues(reg map[string]any, values map[string]any, goos string) {
	for name, v := range values {
		reg[simRegKey(UninstallRegistryKey, name, goos)] = v
	}
}
