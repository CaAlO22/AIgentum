package install

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

type installPointer struct {
	Prefix    string `json:"prefix"`
	StateFile string `json:"state_file"`
}

func stateFilePath(prefix string) string {
	return filepath.Join(prefix, StateFileName)
}

func pointerFilePath(binDir string) string {
	return filepath.Join(binDir, PointerFileName)
}

func loadManifestFile(path string) (*Manifest, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	var m Manifest
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, err
	}
	return &m, nil
}

func loadManifestViaPointer(binDir string) (*Manifest, error) {
	data, err := os.ReadFile(pointerFilePath(binDir))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	var ptr installPointer
	if err := json.Unmarshal(data, &ptr); err != nil {
		return nil, nil // ignore unrelated/corrupt pointer rather than trusting it
	}
	if ptr.StateFile != "" {
		return loadManifestFile(ptr.StateFile)
	}
	if ptr.Prefix != "" {
		return loadManifestFile(stateFilePath(ptr.Prefix))
	}
	return nil, nil
}

// loadPreviousManifest finds the state recorded by this installer, preferring
// explicit prefix state, then BinDir pointer, then default prefix state.
func loadPreviousManifest(explicitPrefix string, r resolvedPaths) (*Manifest, error) {
	var candidates []string
	if explicitPrefix != "" {
		candidates = append(candidates, stateFilePath(r.Prefix))
	}
	if m, err := loadManifestViaPointer(r.BinDir); err == nil && m != nil {
		return m, nil
	}
	candidates = append(candidates, stateFilePath(r.Prefix))
	for _, c := range candidates {
		m, err := loadManifestFile(c)
		if err != nil {
			return nil, err
		}
		if m != nil {
			return m, nil
		}
	}
	return nil, nil
}

func pathKey(p string, windowsLike bool) string {
	c := filepath.Clean(p)
	if windowsLike {
		return strings.ToLower(c)
	}
	return c
}

func managedSetFromManifest(m *Manifest, windowsLike bool) map[string]bool {
	set := map[string]bool{}
	if m == nil {
		return set
	}
	for _, f := range m.Files {
		if f != "" {
			set[pathKey(f, windowsLike)] = true
		}
	}
	if m.AppEntry != "" {
		set[pathKey(m.AppEntry, windowsLike)] = true
	}
	if m.UninstallEntry != "" {
		set[pathKey(m.UninstallEntry, windowsLike)] = true
	}
	return set
}

func isWithinDir(file, dir string, windowsLike bool) bool {
	if file == "" || dir == "" {
		return false
	}
	rel, err := filepath.Rel(filepath.Clean(dir), filepath.Clean(file))
	if err != nil || rel == "." || rel == ".." {
		return false
	}
	if windowsLike {
		return !strings.HasPrefix(strings.ToLower(rel), "..\\") && !strings.HasPrefix(strings.ToLower(rel), "../")
	}
	return !strings.HasPrefix(rel, ".."+string(os.PathSeparator)) && !strings.HasPrefix(rel, "../")
}

func sortStrings(in []string) []string {
	out := append([]string(nil), in...)
	sort.Strings(out)
	return out
}

func dedupeStrings(in []string, windowsLike bool) []string {
	seen := map[string]bool{}
	out := []string{}
	for _, s := range in {
		if s == "" {
			continue
		}
		k := pathKey(s, windowsLike)
		if !seen[k] {
			seen[k] = true
			out = append(out, s)
		}
	}
	return out
}

func fileExistsRegular(p string) bool {
	info, err := os.Stat(p)
	return err == nil && info.Mode().IsRegular()
}
