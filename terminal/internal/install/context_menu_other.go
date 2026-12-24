//go:build !windows

package install

import "fmt"

// newRealContextMenuStore 在非 Windows 平台不会被调用（右键菜单仅 Windows 注册），
// 这里提供报错实现以保证跨平台编译。
func newRealContextMenuStore() contextMenuStore {
	return unsupportedContextMenuStore{}
}

type unsupportedContextMenuStore struct{}

func (unsupportedContextMenuStore) KeyExists(string) (bool, error) {
	return false, fmt.Errorf("当前平台不支持 Windows 资源管理器右键菜单注册")
}

func (unsupportedContextMenuStore) GetString(string, string) (string, bool, error) {
	return "", false, fmt.Errorf("当前平台不支持 Windows 资源管理器右键菜单注册")
}

func (unsupportedContextMenuStore) SetString(string, string, string) error {
	return fmt.Errorf("当前平台不支持 Windows 资源管理器右键菜单注册")
}

func (unsupportedContextMenuStore) DeleteTree(string) error {
	return fmt.Errorf("当前平台不支持 Windows 资源管理器右键菜单注册")
}
