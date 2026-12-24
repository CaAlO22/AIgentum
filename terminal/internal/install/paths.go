package install

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

func (o *Options) normalize() {
	if o.GOOS == "" {
		o.GOOS = runtime.GOOS
	}
	o.Bundle.Edition = NormalizeEdition(o.Bundle.Edition)
}

func (o Options) nowString() string {
	if o.Now != nil {
		return o.Now().UTC().Format(time.RFC3339)
	}
	return time.Now().UTC().Format(time.RFC3339)
}

// resolvedPaths holds computed installation directories.
type resolvedPaths struct {
	Prefix         string
	BinDir         string
	AppDir         string
	UninstallDir   string
	SimRoot        string
	GOOS           string
	ExeSuffix      string
	AppEntry       string
	UninstallEntry string
}

func resolvePaths(o Options) resolvedPaths {
	goos := o.GOOS
	if goos == "" {
		goos = runtime.GOOS
	}
	suffix := ""
	if goos == "windows" {
		suffix = ".exe"
	}

	home := o.HomeDir
	if home == "" {
		home, _ = os.UserHomeDir()
	}
	localApp := o.LocalAppData
	if localApp == "" {
		localApp = os.Getenv("LOCALAPPDATA")
	}
	if localApp == "" && home != "" {
		localApp = filepath.Join(home, "AppData", "Local")
	}
	appData := o.AppData
	if appData == "" {
		appData = os.Getenv("APPDATA")
	}
	if appData == "" && home != "" {
		appData = filepath.Join(home, "AppData", "Roaming")
	}

	r := resolvedPaths{SimRoot: o.SimRoot, GOOS: goos, ExeSuffix: suffix}

	// Prefix
	switch {
	case o.Prefix != "":
		r.Prefix = o.Prefix
	case o.SimRoot != "" && goos == "windows":
		r.Prefix = filepath.Join(o.SimRoot, "Programs", "AIgentum")
	case o.SimRoot != "":
		r.Prefix = filepath.Join(o.SimRoot, "share-prefix", "aigentum")
	case goos == "windows":
		r.Prefix = filepath.Join(localApp, "Programs", "AIgentum")
	default:
		r.Prefix = filepath.Join(home, ".local", "share", "aigentum")
	}

	// BinDir
	switch {
	case o.BinDir != "":
		r.BinDir = o.BinDir
	case o.SimRoot != "":
		r.BinDir = filepath.Join(o.SimRoot, "bin")
	case goos == "windows":
		r.BinDir = filepath.Join(r.Prefix, "bin")
	case o.Prefix != "":
		r.BinDir = filepath.Join(r.Prefix, "bin")
	default:
		r.BinDir = filepath.Join(home, ".local", "bin")
	}

	// AppDir
	switch {
	case o.AppDir != "":
		r.AppDir = o.AppDir
	case o.SimRoot != "" && goos == "windows":
		r.AppDir = filepath.Join(o.SimRoot, "StartMenu")
	case o.SimRoot != "":
		r.AppDir = filepath.Join(o.SimRoot, "applications")
	case goos == "windows":
		r.AppDir = filepath.Join(appData, "Microsoft", "Windows", "Start Menu", "Programs")
	default:
		r.AppDir = filepath.Join(home, ".local", "share", "applications")
	}

	// UninstallDir (Windows uninstall shortcut directory)
	switch {
	case o.UninstallDir != "":
		r.UninstallDir = o.UninstallDir
	case goos == "windows" && o.SimRoot != "":
		r.UninstallDir = filepath.Join(o.SimRoot, "StartMenu")
	case goos == "windows":
		r.UninstallDir = r.AppDir
	default:
		r.UninstallDir = r.AppDir
	}

	if goos == "windows" {
		r.AppEntry = filepath.Join(r.AppDir, ShortcutName)
		r.UninstallEntry = filepath.Join(r.UninstallDir, UninstallShortcutName)
	} else {
		r.AppEntry = filepath.Join(r.AppDir, DesktopFileName)
		r.UninstallEntry = filepath.Join(r.BinDir, LinuxUninstallScript)
	}
	return r
}

func samePath(a, b string, windowsLike bool) bool {
	ca := filepath.Clean(a)
	cb := filepath.Clean(b)
	if windowsLike {
		return strings.EqualFold(ca, cb)
	}
	return ca == cb
}

func containsPath(entries []string, dir string, windowsLike bool) bool {
	for _, e := range entries {
		if samePath(e, dir, windowsLike) {
			return true
		}
	}
	return false
}

func dedupePaths(entries []string, windowsLike bool) []string {
	out := make([]string, 0, len(entries))
	for _, e := range entries {
		e = strings.TrimSpace(e)
		if e == "" {
			continue
		}
		if !containsPath(out, e, windowsLike) {
			out = append(out, e)
		}
	}
	return out
}

func removePathEntry(entries []string, dir string, windowsLike bool) []string {
	out := make([]string, 0, len(entries))
	for _, e := range entries {
		if e != "" && !samePath(e, dir, windowsLike) {
			out = append(out, e)
		}
	}
	return out
}

func splitPathList(s string, goos string) []string {
	sep := ":"
	if goos == "windows" {
		sep = ";"
	}
	if s == "" {
		return []string{}
	}
	parts := strings.Split(s, sep)
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		p = strings.Trim(p, `"`)
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

func joinPathList(entries []string, goos string) string {
	sep := ":"
	if goos == "windows" {
		sep = ";"
	}
	return strings.Join(entries, sep)
}

func exeName(base string, goos string) string {
	if goos == "windows" {
		return base + ".exe"
	}
	return base
}

// configAndSkillDirs returns user data directories that uninstall never removes.
func configAndSkillDirs(home string, goos string) []string {
	if home == "" {
		home, _ = os.UserHomeDir()
	}
	var cfg string
	if goos == "windows" {
		appData := os.Getenv("APPDATA")
		if appData == "" {
			appData = filepath.Join(home, "AppData", "Roaming")
		}
		cfg = filepath.Join(appData, "AIgentum", "terminal")
	} else {
		if xdg := os.Getenv("XDG_CONFIG_HOME"); xdg != "" {
			cfg = filepath.Join(xdg, "aigentum", "terminal")
		} else {
			cfg = filepath.Join(home, ".config", "aigentum", "terminal")
		}
	}
	return []string{
		cfg,
		filepath.Join(home, ".aigentum", "skills"),
		filepath.Join(home, ".agents", "skills"),
	}
}

// simEnv is the simulated environment persisted in <sim-root>/env.json.
type simEnv struct {
	PathEntries []string       `json:"path_entries"`
	Registry    map[string]any `json:"registry"`
}

func loadSimEnv(simRoot string) (*simEnv, error) {
	env := &simEnv{PathEntries: []string{}, Registry: map[string]any{}}
	if simRoot == "" {
		return env, nil
	}
	p := filepath.Join(simRoot, SimEnvFileName)
	data, err := os.ReadFile(p)
	if errors.Is(err, os.ErrNotExist) {
		return env, nil
	}
	if err != nil {
		return nil, fmt.Errorf("读取模拟环境失败 %s: %w", p, err)
	}
	if len(strings.TrimSpace(string(data))) > 0 {
		if err := json.Unmarshal(data, env); err != nil {
			return nil, fmt.Errorf("解析模拟环境失败 %s: %w", p, err)
		}
	}
	if env.PathEntries == nil {
		env.PathEntries = []string{}
	}
	if env.Registry == nil {
		env.Registry = map[string]any{}
	}
	return env, nil
}

func saveSimEnv(simRoot string, env *simEnv) error {
	if simRoot == "" {
		return nil
	}
	if err := os.MkdirAll(simRoot, 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(env, "", "  ")
	if err != nil {
		return err
	}
	p := filepath.Join(simRoot, SimEnvFileName)
	return writeFileAtomic(p, data, 0o644)
}

func writeFileAtomic(path string, data []byte, mode os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".tmp-install-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer func() {
		_ = os.Remove(tmpName)
	}()
	if _, err := tmp.Write(data); err != nil {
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
	if err := os.Rename(tmpName, path); err != nil {
		if err2 := os.Remove(path); err2 != nil && !errors.Is(err2, os.ErrNotExist) {
			return err
		}
		return os.Rename(tmpName, path)
	}
	return nil
}
