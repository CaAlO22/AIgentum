//go:build windows

package install

import (
	"strings"

	"golang.org/x/sys/windows/registry"
)

// realContextMenuStore 读写当前用户 HKCU 下的资源管理器右键菜单键。
// baseKey 默认为 Software\Classes；测试可注入隔离的临时基键。
type realContextMenuStore struct {
	baseKey string
}

func newRealContextMenuStore() contextMenuStore {
	return &realContextMenuStore{baseKey: `Software\Classes`}
}

func (s *realContextMenuStore) fullKey(keyPath string) string {
	return strings.TrimSuffix(s.baseKey, `\`) + `\` + keyPath
}

func (s *realContextMenuStore) KeyExists(keyPath string) (bool, error) {
	k, err := registry.OpenKey(registry.CURRENT_USER, s.fullKey(keyPath), registry.QUERY_VALUE)
	if err != nil {
		if isRegNotExist(err) {
			return false, nil
		}
		return false, err
	}
	_ = k.Close()
	return true, nil
}

func (s *realContextMenuStore) GetString(keyPath, valueName string) (string, bool, error) {
	k, err := registry.OpenKey(registry.CURRENT_USER, s.fullKey(keyPath), registry.QUERY_VALUE)
	if err != nil {
		if isRegNotExist(err) {
			return "", false, nil
		}
		return "", false, err
	}
	defer k.Close()
	val, _, err := k.GetStringValue(valueName)
	if err != nil {
		if isRegNotExist(err) {
			return "", false, nil
		}
		return "", false, err
	}
	return val, true, nil
}

func (s *realContextMenuStore) SetString(keyPath, valueName, value string) error {
	k, _, err := registry.CreateKey(registry.CURRENT_USER, s.fullKey(keyPath), registry.SET_VALUE|registry.QUERY_VALUE)
	if err != nil {
		return err
	}
	defer k.Close()
	return k.SetStringValue(valueName, value)
}

func (s *realContextMenuStore) DeleteTree(keyPath string) error {
	full := s.fullKey(keyPath)
	// DeleteKey 只能删除空键：先删唯一的子键 command，再删主键。
	if err := registry.DeleteKey(registry.CURRENT_USER, full+`\command`); err != nil && !isRegNotExist(err) {
		return err
	}
	if err := registry.DeleteKey(registry.CURRENT_USER, full); err != nil && !isRegNotExist(err) {
		return err
	}
	return nil
}
