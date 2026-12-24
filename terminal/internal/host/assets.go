package host

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"aigentum/terminal/assets"
	"aigentum/terminal/internal/config"
)

var assetSubdirs = []string{"lua", "shell", "zdot"}

func expectedAssetFiles() []string {
	var rels []string
	for _, sub := range assetSubdirs {
		entries, err := fs.ReadDir(assets.FS, sub)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if !e.IsDir() {
				rels = append(rels, sub+"/"+e.Name())
			}
		}
	}
	return rels
}

// MaterializeAssets 把嵌入的 Lua 与 Shell 资源原子写入用户私有版本目录。
// 目录按内容哈希隔离，启动器退出后保留，供运行中的新窗格继续使用。
func MaterializeAssets() (string, error) {
	hash := assets.ContentHash()
	root := filepath.Join(config.DataHome(), "assets", hash)
	doneMark := filepath.Join(root, ".complete")
	rels := expectedAssetFiles()
	if relsOK(root, rels) {
		if data, err := os.ReadFile(doneMark); err == nil && strings.TrimSpace(string(data)) == hash {
			return root, nil
		}
	}
	if err := os.MkdirAll(root, 0700); err != nil {
		return "", err
	}
	for _, rel := range rels {
		data, err := fs.ReadFile(assets.FS, rel)
		if err != nil {
			return "", err
		}
		dst := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(dst), 0700); err != nil {
			return "", err
		}
		if err := writeFileAtomic(dst, data, 0600); err != nil {
			return "", err
		}
	}
	if err := writeFileAtomic(doneMark, []byte(hash+"\n"), 0600); err != nil {
		return "", err
	}
	go pruneOldAssetDirs(filepath.Dir(root), filepath.Base(root))
	return root, nil
}

func relsOK(root string, rels []string) bool {
	for _, rel := range rels {
		fi, err := os.Stat(filepath.Join(root, filepath.FromSlash(rel)))
		if err != nil || !fi.Mode().IsRegular() {
			return false
		}
	}
	return true
}

func writeFileAtomic(path string, data []byte, mode os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(mode); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		// Windows 或受限文件系统上重命名失败时退回删除后重命名。
		if removeErr := os.Remove(path); removeErr != nil && !errors.Is(removeErr, os.ErrNotExist) {
			return err
		}
		if retryErr := os.Rename(tmpName, path); retryErr != nil {
			return retryErr
		}
	}
	return nil
}

func pruneOldAssetDirs(parent, keep string) {
	entries, err := os.ReadDir(parent)
	if err != nil {
		return
	}
	cutoff := time.Now().Add(-7 * 24 * time.Hour)
	for _, e := range entries {
		if !e.IsDir() || e.Name() == keep || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		p := filepath.Join(parent, e.Name())
		if fi, err := os.Stat(p); err == nil && fi.ModTime().Before(cutoff) {
			os.RemoveAll(p)
		}
	}
}
