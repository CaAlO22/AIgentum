package install

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
)

// Uninstall removes only items recorded in the installer manifest (files,
// shortcuts, PATH entry when installer-added and no remaining managed files,
// and uninstall registry entries). User configuration, Skills and foreign
// files in BinDir are never removed.
func Uninstall(ctx context.Context, opts Options) (*Result, error) {
	opts.normalize()
	rp := resolvePaths(opts)
	windowsLike := rp.GOOS == "windows"

	res := newResult("uninstall", opts, opts.Bundle.Edition, opts.Bundle.Version)
	res.Prefix = rp.Prefix
	res.BinDir = rp.BinDir

	m, err := loadPreviousManifest(opts.Prefix, rp)
	if err != nil {
		res.Error = err.Error()
		return res, fmt.Errorf("读取安装清单失败: %w", err)
	}
	if m == nil {
		res.OK = true
		res.Warnings = append(res.Warnings, "未找到本安装器的安装清单，未删除任何文件（可能尚未安装或已卸载）。")
		res.PreservedPaths = configAndSkillDirs(opts.HomeDir, rp.GOOS)
		return res, nil
	}

	// Allowed roots a managed file may live under (defends against tampered manifests).
	allowedRoots := []string{m.Prefix, m.BinDir}
	if m.AppDir != "" {
		allowedRoots = append(allowedRoots, m.AppDir)
	}
	if m.UninstallDir != "" {
		allowedRoots = append(allowedRoots, m.UninstallDir)
	}
	if opts.SimRoot != "" {
		allowedRoots = append(allowedRoots, opts.SimRoot)
	}

	isAllowed := func(p string) bool {
		if p == "" || !filepath.IsAbs(p) {
			return false
		}
		// Never allow deleting root directories themselves.
		clean := filepath.Clean(p)
		if clean == filepath.VolumeName(clean)+string(filepath.Separator) || clean == string(filepath.Separator) {
			return false
		}
		for _, root := range allowedRoots {
			if isWithinDir(clean, root, windowsLike) {
				return true
			}
		}
		return false
	}

	toRemove := []string{}
	toRemove = append(toRemove, m.Files...)
	if m.AppEntry != "" {
		toRemove = append(toRemove, m.AppEntry)
	}
	if m.UninstallEntry != "" {
		toRemove = append(toRemove, m.UninstallEntry)
	}
	if m.Prefix != "" {
		toRemove = append(toRemove, stateFilePath(m.Prefix))
	}
	if m.BinDir != "" {
		toRemove = append(toRemove, pointerFilePath(m.BinDir))
	}
	toRemove = dedupeStrings(toRemove, windowsLike)

	removedFiles := []string{}
	failed := []string{}
	for _, p := range toRemove {
		if !isAllowed(p) {
			res.Warnings = append(res.Warnings, fmt.Sprintf("跳过清单中不在受管目录内的可疑路径（未删除）: %s", p))
			continue
		}
		fi, err := os.Lstat(p)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			failed = append(failed, p)
			continue
		}
		if fi.IsDir() {
			// Never remove directories (or symlinks to dirs? Lstat on symlink is not IsDir).
			continue
		}
		if err := os.Remove(p); err != nil {
			if os.IsNotExist(err) {
				continue
			}
			failed = append(failed, p)
			res.Warnings = append(res.Warnings, fmt.Sprintf("删除文件失败（可能正被占用，请关闭后重试卸载）: %s: %v", p, err))
		} else {
			removedFiles = append(removedFiles, p)
		}
	}

	// PATH cleanup: only if installer added it and no remaining manifest files in it.
	removeFromPath := false
	if m.PathAdded && m.PathEntry != "" {
		remainingManaged := false
		for _, f := range m.Files {
			if isWithinDir(f, m.PathEntry, windowsLike) {
				if _, err := os.Lstat(f); err == nil {
					remainingManaged = true
					break
				}
			}
		}
		removeFromPath = !remainingManaged
	}

	if opts.SimRoot != "" {
		env, err := loadSimEnv(opts.SimRoot)
		if err != nil {
			res.Error = err.Error()
			return res, err
		}
		if removeFromPath {
			env.PathEntries = removePathEntry(env.PathEntries, m.PathEntry, windowsLike)
			env.Registry[simRegKey(EnvironmentRegistryKey, "Path", rp.GOOS)] = joinPathList(env.PathEntries, rp.GOOS)
		}
		removeSimUninstallEntries(env.Registry)
		if rp.GOOS == "windows" {
			_, warns, merr := removeContextMenu(newSimContextMenuStore(env.Registry))
			res.Warnings = append(res.Warnings, warns...)
			if merr != nil {
				res.Warnings = append(res.Warnings, fmt.Sprintf("清理模拟右键菜单失败: %v", merr))
			}
		}
		if err := saveSimEnv(opts.SimRoot, env); err != nil {
			failed = append(failed, filepath.Join(opts.SimRoot, SimEnvFileName))
			res.Warnings = append(res.Warnings, fmt.Sprintf("清理模拟环境 env.json 失败: %v", err))
		}
	} else if runtime.GOOS == "windows" && rp.GOOS == "windows" {
		if removeFromPath {
			cur, vt, err := realPathGet(rp.GOOS)
			if err == nil {
				next := removePathEntry(cur, m.PathEntry, true)
				if err := realPathSet(next, rp.GOOS, vt); err != nil {
					res.Warnings = append(res.Warnings, fmt.Sprintf("从 HKCU PATH 移除 %s 失败: %v", m.PathEntry, err))
				}
			} else {
				res.Warnings = append(res.Warnings, fmt.Sprintf("读取 HKCU PATH 失败: %v", err))
			}
		}
		if err := realUninstallDelete(); err != nil {
			res.Warnings = append(res.Warnings, fmt.Sprintf("删除卸载注册表项失败: %v", err))
		}
		if rp.GOOS == "windows" {
			if err := realAppPathsDelete(); err != nil {
				res.Warnings = append(res.Warnings, fmt.Sprintf("删除 App Paths 注册表项失败: %v", err))
			}
			_, warns, merr := removeContextMenu(newRealContextMenuStore())
			res.Warnings = append(res.Warnings, warns...)
			if merr != nil {
				res.Warnings = append(res.Warnings, fmt.Sprintf("删除资源管理器右键菜单失败: %v", merr))
			}
		}
	}

	// Remove managed runtime subdirectories and prefix ONLY if completely empty (never recursive).
	if m.Prefix != "" {
		for _, sub := range []string{filepath.Join(m.Prefix, "runtime", "mesa"), filepath.Join(m.Prefix, "runtime")} {
			if entries, err := os.ReadDir(sub); err == nil && len(entries) == 0 {
				_ = os.Remove(sub)
			}
		}
		if entries, err := os.ReadDir(m.Prefix); err == nil && len(entries) == 0 {
			_ = os.Remove(m.Prefix)
		}
	}

	res.OK = len(failed) == 0
	res.Edition = NormalizeEdition(m.Edition)
	res.Version = m.Version
	res.Files = sortStrings(removedFiles)
	res.Commands = []string{}
	res.AppEntry = m.AppEntry
	res.PathEntry = m.PathEntry
	removedCmds := append([]string{}, m.Commands...)
	if len(removedCmds) == 0 {
		removedCmds = []string{"ag"}
	}
	res.RemovedComponents = dedupeStrings(removedCmds, false)
	sort.Strings(res.RemovedComponents)
	res.PreservedPaths = configAndSkillDirs(opts.HomeDir, rp.GOOS)

	if len(failed) > 0 {
		msg := fmt.Sprintf("部分受管文件未能删除（%d 项），请关闭占用程序后重新运行卸载。", len(failed))
		res.Error = msg
		return res, fmt.Errorf("%s", msg)
	}
	return res, nil
}
