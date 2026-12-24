//go:build windows

package install

import (
	"fmt"
	"os"
	"strings"
	"testing"

	"golang.org/x/sys/windows/registry"
)

// cleanupTestRegBase 递归删除测试专用基键（仅用于本测试自己创建的临时键）。
func cleanupTestRegBase(base string) {
	var walk func(path string)
	walk = func(path string) {
		k, err := registry.OpenKey(registry.CURRENT_USER, path, registry.ENUMERATE_SUB_KEYS|registry.QUERY_VALUE)
		if err != nil {
			return
		}
		names, _ := k.ReadSubKeyNames(-1)
		_ = k.Close()
		for _, n := range names {
			walk(path + `\` + n)
		}
		_ = registry.DeleteKey(registry.CURRENT_USER, path)
	}
	walk(base)
}

func readRegString(t *testing.T, path, name string) (string, bool) {
	t.Helper()
	k, err := registry.OpenKey(registry.CURRENT_USER, path, registry.QUERY_VALUE)
	if err != nil {
		t.Fatalf("open %s: %v", path, err)
	}
	defer k.Close()
	v, _, err := k.GetStringValue(name)
	if err != nil {
		if isRegNotExist(err) {
			return "", false
		}
		t.Fatalf("read %s\\%s: %v", path, name, err)
	}
	return v, true
}

func TestRealContextMenuStoreRoundTrip(t *testing.T) {
	base := fmt.Sprintf(`Software\AIgentumTerminalTest-%d`, os.Getpid())
	cleanupTestRegBase(base)
	t.Cleanup(func() { cleanupTestRegBase(base) })

	store := &realContextMenuStore{baseKey: base}
	agExe := `C:\Program Files\AIgentum\bin\agw.exe`
	icon := `C:\Program Files\AIgentum\aigentum.ico`
	wantCmd := `"` + agExe + `" --cwd "%V"`

	installed, warns, err := installContextMenu(store, agExe, icon)
	if err != nil {
		t.Fatalf("installContextMenu: %v", err)
	}
	if len(installed) != len(contextMenuLocations) || len(warns) != 0 {
		t.Fatalf("installed=%v warnings=%v", installed, warns)
	}

	for _, loc := range contextMenuLocations {
		key := base + `\` + contextMenuKeyPath(loc)
		if v, ok := readRegString(t, key, "MUIVerb"); !ok || v != ContextMenuLabel {
			t.Fatalf("%s MUIVerb=%q ok=%v", key, v, ok)
		}
		if v, ok := readRegString(t, key, "Icon"); !ok || v != icon {
			t.Fatalf("%s Icon=%q ok=%v", key, v, ok)
		}
		if v, ok := readRegString(t, key, contextMenuManagedValue); !ok || v != "1" {
			t.Fatalf("%s managed=%q ok=%v", key, v, ok)
		}
		if v, ok := readRegString(t, key+`\command`, ""); !ok || v != wantCmd {
			t.Fatalf("%s command=%q ok=%v want %q", key, v, ok, wantCmd)
		}
	}

	// 升级更新应覆盖命令并保持幂等。
	newExe := `D:\New Location\agw.exe`
	if _, _, err := installContextMenu(store, newExe, icon); err != nil {
		t.Fatalf("update context menu: %v", err)
	}
	if v, _ := readRegString(t, base+`\`+contextMenuKeyPath(`Directory\Background\shell`)+`\command`, ""); v != `"`+newExe+`" --cwd "%V"` {
		t.Fatalf("command after update=%q", v)
	}

	// 把 Drive\shell 改成外部同名键，安装与卸载都必须保留它。
	driveKey := contextMenuKeyPath(`Drive\shell`)
	if err := store.DeleteTree(driveKey); err != nil {
		t.Fatalf("DeleteTree: %v", err)
	}
	if err := store.SetString(driveKey, "MUIVerb", "外部菜单"); err != nil {
		t.Fatalf("seed foreign key: %v", err)
	}
	installed, warns, err = installContextMenu(store, newExe, icon)
	if err != nil {
		t.Fatalf("install with foreign key: %v", err)
	}
	if len(installed) != len(contextMenuLocations)-1 || len(warns) != 1 || !strings.Contains(warns[0], `Drive\shell`) {
		t.Fatalf("installed=%v warnings=%v", installed, warns)
	}
	if v, _ := readRegString(t, base+`\`+driveKey, "MUIVerb"); v != "外部菜单" {
		t.Fatalf("foreign key overwritten: %q", v)
	}
	if _, ok := readRegString(t, base+`\`+driveKey, contextMenuManagedValue); ok {
		t.Fatal("foreign key gained managed marker")
	}

	removed, warns, err := removeContextMenu(store)
	if err != nil {
		t.Fatalf("removeContextMenu: %v", err)
	}
	if len(removed) != len(contextMenuLocations)-1 || len(warns) != 1 {
		t.Fatalf("removed=%v warnings=%v", removed, warns)
	}
	if v, _ := readRegString(t, base+`\`+driveKey, "MUIVerb"); v != "外部菜单" {
		t.Fatalf("foreign key lost on remove: %q", v)
	}
	if _, err := store.KeyExists(contextMenuKeyPath(`Directory\shell`)); err != nil {
		t.Fatalf("KeyExists: %v", err)
	}
	exists, err := store.KeyExists(contextMenuKeyPath(`Directory\shell`))
	if err != nil {
		t.Fatalf("KeyExists: %v", err)
	}
	if exists {
		t.Fatal("managed Directory\\shell key should be removed")
	}
}
