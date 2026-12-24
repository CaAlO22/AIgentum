//go:build windows

package install

import (
	"errors"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

func isRegNotExist(err error) bool {
	return errors.Is(err, registry.ErrNotExist) || errors.Is(err, syscall.ERROR_FILE_NOT_FOUND) || errors.Is(err, syscall.ERROR_PATH_NOT_FOUND)
}

// realPathGet reads HKCU\Environment Path. Returns entries and original value type.
func realPathGet(goos string) ([]string, uint32, error) {
	k, err := registry.OpenKey(registry.CURRENT_USER, EnvironmentRegistryKey, registry.QUERY_VALUE)
	if err != nil {
		if isRegNotExist(err) {
			return []string{}, registry.EXPAND_SZ, nil
		}
		return nil, 0, err
	}
	defer k.Close()
	val, vt, err := k.GetStringValue("Path")
	if err != nil {
		if isRegNotExist(err) {
			return []string{}, registry.EXPAND_SZ, nil
		}
		return nil, 0, err
	}
	expanded := val
	if vt == registry.EXPAND_SZ {
		if ex, exErr := registry.ExpandString(val); exErr == nil {
			expanded = ex
		}
	}
	return splitPathList(expanded, goos), vt, nil
}

func realPathSet(entries []string, goos string, vt uint32) error {
	k, _, err := registry.CreateKey(registry.CURRENT_USER, EnvironmentRegistryKey, registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer k.Close()
	joined := joinPathList(entries, goos)
	if vt == registry.SZ {
		err = k.SetStringValue("Path", joined)
	} else {
		err = k.SetExpandStringValue("Path", joined)
	}
	if err != nil {
		return err
	}
	broadcastEnvironmentChange()
	return nil
}

func realUninstallSet(values map[string]any) error {
	k, _, err := registry.CreateKey(registry.CURRENT_USER, UninstallRegistryKey, registry.SET_VALUE|registry.QUERY_VALUE)
	if err != nil {
		return err
	}
	defer k.Close()
	for name, v := range values {
		switch tv := v.(type) {
		case string:
			if err := k.SetStringValue(name, tv); err != nil {
				return err
			}
		case int:
			if err := k.SetDWordValue(name, uint32(tv)); err != nil {
				return err
			}
		case uint32:
			if err := k.SetDWordValue(name, tv); err != nil {
				return err
			}
		}
	}
	broadcastEnvironmentChange()
	return nil
}

func realUninstallDelete() error {
	err := registry.DeleteKey(registry.CURRENT_USER, UninstallRegistryKey)
	if err != nil && !isRegNotExist(err) {
		return err
	}
	broadcastEnvironmentChange()
	return nil
}

func realAppPathsSet(agPath, binDir string) error {
	k, _, err := registry.CreateKey(registry.CURRENT_USER, AppPathsRegistryKey, registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer k.Close()
	if err := k.SetStringValue("", agPath); err != nil {
		return err
	}
	if err := k.SetStringValue("Path", binDir); err != nil {
		return err
	}
	broadcastEnvironmentChange()
	return nil
}

func realAppPathsDelete() error {
	err := registry.DeleteKey(registry.CURRENT_USER, AppPathsRegistryKey)
	if err != nil && !isRegNotExist(err) {
		return err
	}
	return nil
}

func broadcastEnvironmentChange() {
	user32 := windows.NewLazySystemDLL("user32.dll")
	proc := user32.NewProc("SendMessageTimeoutW")
	pEnv, err := windows.UTF16PtrFromString("Environment")
	if err != nil {
		return
	}
	const (
		hwndBroadcast   = 0xffff
		wmSettingChange = 0x001A
		smtoAbortIfHung = 0x0002
	)
	var result uintptr
	_, _, _ = proc.Call(
		uintptr(hwndBroadcast),
		uintptr(wmSettingChange),
		0,
		uintptr(unsafe.Pointer(pEnv)),
		uintptr(smtoAbortIfHung),
		uintptr(5000),
		uintptr(unsafe.Pointer(&result)),
	)
}
