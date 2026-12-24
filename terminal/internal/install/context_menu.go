package install

import (
	"fmt"
	"strings"
)

const (
	// ContextMenuKeyName 是注册到 HKCU\Software\Classes\...\shell 下的子键名，
	// 也是本安装器管理右键菜单项的稳定标识。
	ContextMenuKeyName = "AIgentumTerminal"
	// ContextMenuLabel 是资源管理器右键菜单显示文字。
	ContextMenuLabel = "在 AIgentum 终端中打开"

	// contextMenuManagedValue 标记该键由本安装器创建/管理；没有该标记的同名键
	// 视为用户或他人所有，安装和卸载都不会覆盖或删除。
	contextMenuManagedValue = "AIgentumManaged"
)

// contextMenuLocations 是注册菜单项的资源管理器位置（相对 HKCU\Software\Classes）。
// 覆盖文件夹空白处、选中的文件夹、驱动器与桌面背景。
var contextMenuLocations = []string{
	`Directory\Background\shell`,
	`Directory\shell`,
	`Drive\shell`,
	`DesktopBackground\shell`,
}

// ContextMenuKeys 返回本安装器写入的完整注册表键路径（不含 HKCU\ 前缀）。
func ContextMenuKeys() []string {
	out := make([]string, 0, len(contextMenuLocations))
	for _, loc := range contextMenuLocations {
		out = append(out, contextMenuKeyPath(loc))
	}
	return out
}

func contextMenuKeyPath(location string) string {
	return `Software\Classes\` + location + `\` + ContextMenuKeyName
}

// contextMenuCommand 生成右键菜单启动命令。Explorer 会把 %V 展开为右键时
// 当前文件夹（空白处）或所选文件夹（文件夹/驱动器）的路径。
func contextMenuCommand(agPath string) string {
	return `"` + agPath + `" --cwd "%V"`
}

// contextMenuStore 抽象右键菜单注册表读写，使安装逻辑同时可跑在真实 HKCU
// 与隔离的模拟环境（env.json）里。
type contextMenuStore interface {
	KeyExists(keyPath string) (bool, error)
	// GetString 读取字符串值；valueName 为空表示键的默认值。
	GetString(keyPath, valueName string) (string, bool, error)
	SetString(keyPath, valueName, value string) error
	// DeleteTree 只删除本安装器创建的键（主键与其 command 子键）。
	DeleteTree(keyPath string) error
}

// installContextMenu 为当前用户注册右键菜单。已存在的同名键只有带本安装器的
// 管理标记时才会被覆盖更新；否则跳过并给出警告，绝不覆盖用户/他人的键。
func installContextMenu(store contextMenuStore, agPath, iconPath string) (installed []string, warnings []string, err error) {
	exe := strings.TrimSpace(agPath)
	if exe == "" {
		return nil, nil, fmt.Errorf("右键菜单注册失败：ag 可执行文件路径为空")
	}
	cmd := contextMenuCommand(exe)
	for _, loc := range contextMenuLocations {
		keyPath := contextMenuKeyPath(loc)
		exists, kerr := store.KeyExists(keyPath)
		if kerr != nil {
			return installed, warnings, fmt.Errorf("检查右键菜单注册表项 %s 失败: %w", keyPath, kerr)
		}
		if exists {
			managed, _, gerr := store.GetString(keyPath, contextMenuManagedValue)
			if gerr != nil {
				return installed, warnings, fmt.Errorf("读取右键菜单标记 %s 失败: %w", keyPath, gerr)
			}
			if managed != "1" {
				warnings = append(warnings, fmt.Sprintf("右键菜单项 %s 已存在且不是本安装器创建的，已跳过（未覆盖）", keyPath))
				continue
			}
		}
		values := map[string]string{
			"MUIVerb":               ContextMenuLabel,
			"Icon":                  iconPath,
			contextMenuManagedValue: "1",
		}
		writeErr := error(nil)
		for name, value := range values {
			if werr := store.SetString(keyPath, name, value); werr != nil {
				writeErr = werr
				break
			}
		}
		if writeErr == nil {
			if werr := store.SetString(keyPath+`\command`, "", cmd); werr != nil {
				writeErr = werr
			}
		}
		if writeErr != nil {
			// 删掉写了一半的项，避免留下无法工作的菜单（该键由本安装器管理或刚创建）。
			_ = store.DeleteTree(keyPath)
			return installed, warnings, fmt.Errorf("写入右键菜单注册表项 %s 失败: %w", keyPath, writeErr)
		}
		installed = append(installed, keyPath)
	}
	return installed, warnings, nil
}

// removeContextMenu 只删除带本安装器管理标记的右键菜单项；遇到同名但非本安装器
// 创建的键会保留并给出警告。
func removeContextMenu(store contextMenuStore) (removed []string, warnings []string, err error) {
	for _, loc := range contextMenuLocations {
		keyPath := contextMenuKeyPath(loc)
		exists, kerr := store.KeyExists(keyPath)
		if kerr != nil {
			return removed, warnings, fmt.Errorf("检查右键菜单注册表项 %s 失败: %w", keyPath, kerr)
		}
		if !exists {
			continue
		}
		managed, _, gerr := store.GetString(keyPath, contextMenuManagedValue)
		if gerr != nil {
			return removed, warnings, fmt.Errorf("读取右键菜单标记 %s 失败: %w", keyPath, gerr)
		}
		if managed != "1" {
			warnings = append(warnings, fmt.Sprintf("右键菜单项 %s 不是本安装器创建的，已保留", keyPath))
			continue
		}
		if derr := store.DeleteTree(keyPath); derr != nil {
			return removed, warnings, fmt.Errorf("删除右键菜单注册表项 %s 失败: %w", keyPath, derr)
		}
		removed = append(removed, keyPath)
	}
	return removed, warnings, nil
}

// simContextMenuStore 把右键菜单注册表写入模拟环境 env.json 的扁平 registry map，
// 值与真实路径一一对应（HKCU\<keyPath>\<valueName>），便于离线测试。
type simContextMenuStore struct {
	reg map[string]any
}

func newSimContextMenuStore(reg map[string]any) contextMenuStore {
	return &simContextMenuStore{reg: reg}
}

func (s *simContextMenuStore) fullPrefix(keyPath string) string {
	return strings.ToLower(simRegPrefix("windows")+keyPath) + `\`
}

func (s *simContextMenuStore) KeyExists(keyPath string) (bool, error) {
	prefix := s.fullPrefix(keyPath)
	for k := range s.reg {
		if strings.HasPrefix(strings.ToLower(k), prefix) {
			return true, nil
		}
	}
	return false, nil
}

func simContextMenuValueName(valueName string) string {
	if valueName == "" {
		return "(Default)"
	}
	return valueName
}

func (s *simContextMenuStore) GetString(keyPath, valueName string) (string, bool, error) {
	v, ok := s.reg[simRegKey(keyPath, simContextMenuValueName(valueName), "windows")]
	if !ok {
		return "", false, nil
	}
	str, ok := v.(string)
	if !ok {
		return "", false, fmt.Errorf("模拟注册表值类型不是字符串: %s", keyPath)
	}
	return str, true, nil
}

func (s *simContextMenuStore) SetString(keyPath, valueName, value string) error {
	s.reg[simRegKey(keyPath, simContextMenuValueName(valueName), "windows")] = value
	return nil
}

func (s *simContextMenuStore) DeleteTree(keyPath string) error {
	prefix := s.fullPrefix(keyPath)
	for k := range s.reg {
		if strings.HasPrefix(strings.ToLower(k), prefix) {
			delete(s.reg, k)
		}
	}
	return nil
}
