package install

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestContextMenuInstallUpdateAndRemove(t *testing.T) {
	externalKey := contextMenuKeyPath(`Directory\shell`)
	reg := map[string]any{
		`HKCU\Keep`: "1",
		simRegKey(externalKey, "MUIVerb", "windows"):              "别人的菜单",
		simRegKey(externalKey+`\command`, "(Default)", "windows"): `"C:\Other\other.exe"`,
	}
	store := newSimContextMenuStore(reg)

	agExe := `C:\Apps\AIgentum\bin\agw.exe`
	icon := `C:\Apps\AIgentum\aigentum.ico`
	installed, warns, err := installContextMenu(store, agExe, icon)
	if err != nil {
		t.Fatalf("installContextMenu: %v", err)
	}
	if len(installed) != len(contextMenuLocations)-1 {
		t.Fatalf("installed=%v, want all locations except the foreign one", installed)
	}
	if len(warns) != 1 || !strings.Contains(warns[0], `Directory\shell`) {
		t.Fatalf("warnings=%v, want one warning about Directory\\shell", warns)
	}

	wantCmd := `"` + agExe + `" --cwd "%V"`
	for _, loc := range contextMenuLocations {
		key := contextMenuKeyPath(loc)
		if loc == `Directory\shell` {
			// 外部同名键不得被覆盖或获得管理标记。
			if v := reg[simRegKey(key, "MUIVerb", "windows")]; v != "别人的菜单" {
				t.Fatalf("foreign MUIVerb overwritten: %v", v)
			}
			if _, ok := reg[simRegKey(key, contextMenuManagedValue, "windows")]; ok {
				t.Fatalf("foreign key must not gain managed marker: %s", key)
			}
			if v := reg[simRegKey(key+`\command`, "(Default)", "windows")]; v != `"C:\Other\other.exe"` {
				t.Fatalf("foreign command overwritten: %v", v)
			}
			continue
		}
		if v := reg[simRegKey(key, "MUIVerb", "windows")]; v != ContextMenuLabel {
			t.Fatalf("%s MUIVerb=%v", key, v)
		}
		if v := reg[simRegKey(key, "Icon", "windows")]; v != icon {
			t.Fatalf("%s Icon=%v", key, v)
		}
		if v := reg[simRegKey(key, contextMenuManagedValue, "windows")]; v != "1" {
			t.Fatalf("%s managed=%v", key, v)
		}
		if v := reg[simRegKey(key+`\command`, "(Default)", "windows")]; v != wantCmd {
			t.Fatalf("%s command=%v want %v", key, v, wantCmd)
		}
	}

	// 升级/重装：本安装器管理的键应更新为新命令，且不新增重复键。
	newExe := `D:\New Location\agw.exe`
	before := len(reg)
	installed, warns, err = installContextMenu(store, newExe, icon)
	if err != nil {
		t.Fatalf("reinstall: %v", err)
	}
	if len(installed) != len(contextMenuLocations)-1 || len(warns) != 1 {
		t.Fatalf("reinstall installed=%v warnings=%v", installed, warns)
	}
	if len(reg) != before {
		t.Fatalf("reinstall changed registry value count: before=%d after=%d", before, len(reg))
	}
	wantNew := `"` + newExe + `" --cwd "%V"`
	if v := reg[simRegKey(contextMenuKeyPath(`Directory\Background\shell`)+`\command`, "(Default)", "windows")]; v != wantNew {
		t.Fatalf("command after reinstall=%v want %v", v, wantNew)
	}

	removed, warns, err := removeContextMenu(store)
	if err != nil {
		t.Fatalf("removeContextMenu: %v", err)
	}
	if len(removed) != len(contextMenuLocations)-1 {
		t.Fatalf("removed=%v", removed)
	}
	if len(warns) != 1 || !strings.Contains(warns[0], `Directory\shell`) {
		t.Fatalf("remove warnings=%v, want foreign key retained", warns)
	}
	for _, loc := range contextMenuLocations {
		key := contextMenuKeyPath(loc)
		if loc == `Directory\shell` {
			if v := reg[simRegKey(key, "MUIVerb", "windows")]; v != "别人的菜单" {
				t.Fatalf("foreign key removed/altered on uninstall: %v", v)
			}
			if v := reg[simRegKey(key+`\command`, "(Default)", "windows")]; v != `"C:\Other\other.exe"` {
				t.Fatalf("foreign command removed/altered on uninstall: %v", v)
			}
			continue
		}
		for k := range reg {
			if strings.HasPrefix(strings.ToLower(k), strings.ToLower(simRegPrefix("windows")+key)+`\`) {
				t.Fatalf("managed context menu value left behind: %s", k)
			}
		}
	}
	if reg[`HKCU\Keep`] != "1" {
		t.Fatal("unrelated registry key removed")
	}
}

func TestSimInstallRegistersAndUninstallRemovesContextMenu(t *testing.T) {
	ctx := context.Background()
	base := t.TempDir()
	simRoot := filepath.Join(base, "sim")
	if err := os.MkdirAll(simRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	payload := buildZipBytes(t, testPayloadFiles(".exe"), false, "")
	opts := baseOptions(payload, simRoot, EditionTerminal, "0.1.0", "windows")

	res, err := Install(ctx, opts)
	if err != nil || !res.OK {
		t.Fatalf("install: %v res=%+v", err, res)
	}
	env, _ := readSimEnv(t, simRoot)
	agExe := filepath.Join(res.BinDir, "ag.exe")
	icon := filepath.Join(res.Prefix, IconICOFileName)
	wantCmd := `"` + agExe + `" --cwd "%V"`
	for _, loc := range contextMenuLocations {
		key := contextMenuKeyPath(loc)
		for name, want := range map[string]string{
			"MUIVerb":               ContextMenuLabel,
			"Icon":                  icon,
			contextMenuManagedValue: "1",
		} {
			got, ok := env.Registry[simRegKey(key, name, "windows")]
			if !ok || got != want {
				t.Fatalf("%s %s=%v ok=%v, want %q", key, name, got, ok, want)
			}
		}
		got, ok := env.Registry[simRegKey(key+`\command`, "(Default)", "windows")]
		if !ok || got != wantCmd {
			t.Fatalf("%s command=%v ok=%v, want %q", key, got, ok, wantCmd)
		}
	}
	if len(res.Warnings) != 0 {
		t.Fatalf("unexpected install warnings: %v", res.Warnings)
	}

	// 重复安装幂等：注册表条目数不变。
	before := len(env.Registry)
	if _, err := Install(ctx, opts); err != nil {
		t.Fatalf("reinstall: %v", err)
	}
	env, _ = readSimEnv(t, simRoot)
	if len(env.Registry) != before {
		t.Fatalf("reinstall changed registry entries: before=%d after=%d", before, len(env.Registry))
	}

	// SkipContextMenu 安装会清理此前由本安装器注册的右键菜单。
	skipOpts := opts
	skipOpts.SkipContextMenu = true
	if res, err := Install(ctx, skipOpts); err != nil || !res.OK {
		t.Fatalf("install --no-context-menu: %v res=%+v", err, res)
	}
	env, _ = readSimEnv(t, simRoot)
	for k := range env.Registry {
		if strings.Contains(k, ContextMenuKeyName) {
			t.Fatalf("context menu value should be removed by SkipContextMenu: %s", k)
		}
	}

	// 重新注册后卸载，应清理全部菜单值。
	if _, err := Install(ctx, opts); err != nil {
		t.Fatalf("reinstall before uninstall: %v", err)
	}
	if res, err := Uninstall(ctx, opts); err != nil || !res.OK {
		t.Fatalf("uninstall: %v res=%+v", err, res)
	}
	env, _ = readSimEnv(t, simRoot)
	for k := range env.Registry {
		if strings.Contains(k, `Software\Classes\Directory\Background\shell\`+ContextMenuKeyName) {
			t.Fatalf("context menu value left after uninstall: %s", k)
		}
		if strings.Contains(k, `Software\Classes\Directory\shell\`+ContextMenuKeyName) {
			t.Fatalf("context menu value left after uninstall: %s", k)
		}
		if strings.Contains(k, `Software\Classes\Drive\shell\`+ContextMenuKeyName) {
			t.Fatalf("context menu value left after uninstall: %s", k)
		}
		if strings.Contains(k, `Software\Classes\DesktopBackground\shell\`+ContextMenuKeyName) {
			t.Fatalf("context menu value left after uninstall: %s", k)
		}
	}
}
