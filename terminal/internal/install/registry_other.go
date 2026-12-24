//go:build !windows

package install

import "fmt"

func realPathGet(goos string) ([]string, uint32, error) {
	return []string{}, 2, nil
}

func realPathSet(entries []string, goos string, vt uint32) error {
	return fmt.Errorf("当前平台不支持写入 Windows 注册表 PATH")
}

func realUninstallSet(values map[string]any) error {
	return nil
}

func realUninstallDelete() error {
	return nil
}

func realAppPathsSet(agPath, binDir string) error {
	return nil
}

func realAppPathsDelete() error {
	return nil
}
