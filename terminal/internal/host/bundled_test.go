package host

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestBundledWezDirPreferredViaPointer(t *testing.T) {
	root := t.TempDir()
	exeDir := filepath.Join(root, "bin")
	prefix := filepath.Join(root, "Programs", "AIgentum")
	runtimeDir := filepath.Join(prefix, "runtime")
	for _, d := range []string{exeDir, runtimeDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, f := range []string{"wezterm-gui.exe", "wezterm.exe"} {
		if err := os.WriteFile(filepath.Join(runtimeDir, f), []byte("MZ-stub"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	ptr := `{"prefix":` + strconv.Quote(filepath.ToSlash(prefix)) + `}`
	if err := os.WriteFile(filepath.Join(exeDir, "aigentum-managed.json"), []byte(ptr), 0o644); err != nil {
		t.Fatal(err)
	}

	info := detectWezTerm("windows", "", false, map[string]string{"AIGENTUM_EXE_DIR": exeDir}, func(name string) (string, error) {
		return "", os.ErrNotExist
	})
	wantGUI, ok := resolveRealFile(filepath.Join(runtimeDir, "wezterm-gui.exe"))
	if !info.Found || !ok || !strings.EqualFold(info.GUI, wantGUI) {
		t.Fatalf("expected bundled runtime GUI preferred via pointer, got %+v (want %s)", info, wantGUI)
	}
}

func TestIsSystem32Dir(t *testing.T) {
	t.Setenv("SystemRoot", `C:\Windows`)
	if !isSystem32Dir(`c:\windows\system32\`) {
		t.Fatal("expected System32 path recognized")
	}
	if isSystem32Dir(`C:\Users\test`) {
		t.Fatal("home dir must not be treated as System32")
	}
}
