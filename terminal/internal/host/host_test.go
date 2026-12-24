package host

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"aigentum/terminal/assets"
	"aigentum/terminal/internal/config"
)

func touchExec(t *testing.T, p string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("MZ-fake\n"), 0755); err != nil {
		t.Fatal(err)
	}
	return p
}

func noLookup(name string) (string, error) { return "", os.ErrNotExist }

func TestDetectShellWindowsGitBashPriorityAndWSLExclusion(t *testing.T) {
	root := t.TempDir()
	pf := filepath.Join(root, "Program Files")
	gitBash := touchExec(t, filepath.Join(pf, "Git", "bin", "bash.exe"))
	touchExec(t, filepath.Join(pf, "WezTerm", "wezterm-gui.exe"))
	touchExec(t, filepath.Join(pf, "WezTerm", "wezterm.exe"))
	wslBash := filepath.Join(root, `Windows\System32\bash.exe`)
	env := map[string]string{
		"ProgramFiles": pf,
		"SystemRoot":   filepath.Join(root, "Windows"),
	}
	if isWSLBash(wslBash, "windows") != true {
		t.Fatal("System32\\bash.exe 必须被识别为 WSL 启动器")
	}
	gitBashReal, _ := resolveRealFile(gitBash)
	si := detectShell("windows", "", "", false, env, noLookup)
	if !si.Found || si.Kind != "bash" || !strings.EqualFold(si.Path, gitBashReal) {
		t.Fatalf("应优先定位 Git Bash：%+v", si)
	}

	// PATH 中仅有一个 System32\bash.exe 时不应使用它。
	t.Setenv("SystemRoot", filepath.Join(root, "Windows"))
	si2 := detectShell("windows", wslBash, "", false, env, func(name string) (string, error) {
		if strings.EqualFold(name, "bash.exe") {
			return wslBash, nil
		}
		return "", os.ErrNotExist
	})
	if si2.Found && strings.EqualFold(si2.Path, wslBash) {
		t.Fatal("不能使用 System32\\bash.exe")
	}
}

func TestDetectShellExplicitInvalidFallsBackForLaunch(t *testing.T) {
	root := t.TempDir()
	binDir := filepath.Join(root, "usr", "bin")
	bash := touchExec(t, filepath.Join(binDir, "bash"))
	env := map[string]string{"SHELL": bash}
	si := detectShell("linux", filepath.Join(root, "missing", "bash"), "", false, env, func(name string) (string, error) {
		if name == "bash" {
			return bash, nil
		}
		return "", os.ErrNotExist
	})
	if !si.Found || si.Kind != "bash" || si.Error == "" {
		t.Fatalf("配置无效 Shell 应回退并给出原因：%+v", si)
	}
	ov := detectShell("linux", "", filepath.Join(root, "nope"), true, env, noLookup)
	if ov.Found {
		t.Fatalf("显式 --shell 不存在时不应静默替换：%+v", ov)
	}
}

func TestWezCandidateDirAndExplicitError(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "WezTerm")
	touchExec(t, filepath.Join(dir, "wezterm-gui"))
	touchExec(t, filepath.Join(dir, "wezterm"))
	gui, cli, ok := wezCandidate(dir, "linux")
	if !ok || filepath.Base(gui) != "wezterm-gui" || filepath.Base(cli) != "wezterm" {
		t.Fatalf("目录解析失败：%s %s %v", gui, cli, ok)
	}
	info := detectWezTerm("linux", filepath.Join(root, "nope"), false, map[string]string{}, noLookup)
	if info.Found || info.Error == "" {
		t.Fatalf("无效显式 WezTerm 应报错：%+v", info)
	}
}

func TestMaterializeAssets(t *testing.T) {
	home := t.TempDir()
	t.Setenv("AIGENTUM_TERMINAL_HOME", home)
	dir, err := MaterializeAssets()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(dir, home) {
		t.Fatalf("资源目录未隔离到 AIGENTUM_TERMINAL_HOME：%s", dir)
	}
	for _, rel := range expectedAssetFiles() {
		b, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(rel)))
		if err != nil || len(b) == 0 {
			t.Fatalf("资源缺失 %s: %v", rel, err)
		}
		want, _ := assets.FS.ReadFile(rel)
		if string(b) != string(want) {
			t.Fatalf("资源内容不一致：%s", rel)
		}
	}
	dir2, err := MaterializeAssets()
	if err != nil || dir2 != dir {
		t.Fatalf("重复物化应幂等：%s %s %v", dir, dir2, err)
	}
}

func TestDoctorJSONShapePrivacyAndExitRules(t *testing.T) {
	root := t.TempDir()
	pf := filepath.Join(root, "Program Files")
	if runtime.GOOS == "windows" {
		touchExec(t, filepath.Join(pf, "Git", "bin", "bash.exe"))
		touchExec(t, filepath.Join(pf, "WezTerm", "wezterm-gui.exe"))
		touchExec(t, filepath.Join(pf, "WezTerm", "wezterm.exe"))
		t.Setenv("ProgramFiles", pf)
	} else {
		// Linux 测试环境若宿主 WezTerm 不在标准位置，显式指向临时二进制。
		w := touchExec(t, filepath.Join(root, "bin", "wezterm"))
		t.Setenv("AIGENTUM_WEZTERM", w)
	}
	t.Setenv("AIGENTUM_TERMINAL_HOME", filepath.Join(root, "apphome"))
	t.Setenv("AIGENTUM_TERMINAL_KEY", "sk-test-super-secret-value-123456")

	skillRoot := filepath.Join(root, "skills", "demo")
	if err := os.MkdirAll(skillRoot, 0755); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(skillRoot, "SKILL.md"), []byte("---\nname: demo-skill\ndescription: demo desc\n---\nBODY_SECRET_SENTENCE\n"), 0600)

	cfgPath := filepath.Join(root, "cfg.json")
	cfgJSON := `{"version":1,"skills":{"roots":[` + strconvQuote(filepath.Join(root, "skills")) + `]},"provider":{"url":"http://127.0.0.1:12345/v1/chat/completions","model":"m","api_key_env":"AIGENTUM_TERMINAL_KEY"}}`
	os.WriteFile(cfgPath, []byte(cfgJSON), 0600)

	r := BuildDoctor(cfgPath, "")
	var buf bytes.Buffer
	if err := WriteDoctorJSON(&buf, r); err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(buf.Bytes(), &m); err != nil {
		t.Fatalf("--json stdout 不是单个 JSON 对象：%v\n%s", err, buf.String())
	}
	for _, k := range []string{"ok", "host", "shell", "config", "skills", "provider", "checks"} {
		if _, ok := m[k]; !ok {
			t.Fatalf("doctor JSON 缺少键 %s", k)
		}
	}
	if strings.Contains(buf.String(), "sk-test-super-secret-value-123456") {
		t.Fatal("doctor 泄漏了凭据值")
	}
	if strings.Contains(buf.String(), "BODY_SECRET_SENTENCE") {
		t.Fatal("doctor 泄漏了 Skill 正文")
	}
	if r.Skills.Count != 1 {
		t.Fatalf("Skill 计数应为 1，实际 %d", r.Skills.Count)
	}

	// 缺凭据变量时启用模型 -> doctor 非零；无模型配置 -> doctor 零（有宿主和 Shell 时）。
	t.Setenv("AIGENTUM_TERMINAL_KEY", "")
	r2 := BuildDoctor(cfgPath, "")
	if r2.Provider.Enabled == false {
		t.Fatal("本地回环 HTTP provider 应视为启用")
	}
	if r2.OK {
		t.Fatalf("启用模型但缺 API key 时 doctor 不应 OK：%+v", r2.Checks)
	}

	noProv := filepath.Join(root, "noprov.json")
	os.WriteFile(noProv, []byte(`{"version":1,"provider":{"url":"https://example.invalid/v1/chat/completions","model":"x"}}`), 0600)
	r3 := BuildDoctor(noProv, "")
	if r3.Provider.Enabled {
		t.Fatal("example.invalid 必须视为未启用模型")
	}
	if !r3.Host.Found || !r3.Shell.Found {
		t.Skipf("本机测试环境缺宿主或 Shell，跳过默认 OK 断言：host=%v shell=%v", r3.Host.Found, r3.Shell.Found)
	}
	if !r3.OK {
		t.Fatalf("仅未启用模型时 doctor 应为 OK：%+v", r3.Checks)
	}

	bad := filepath.Join(root, "bad.json")
	os.WriteFile(bad, []byte(`{"version":1,"provider":{"url":"http://non-loopback.example.com/v1/chat/completions","model":"x"}}`), 0600)
	r4 := BuildDoctor(bad, "")
	if r4.OK || len(r4.Config.Errors) == 0 {
		t.Fatalf("显式配置无效（非回环 HTTP）doctor 必须非零：%+v", r4)
	}
	_ = config.Default()
}

func strconvQuote(s string) string {
	b, _ := json.Marshal(filepath.ToSlash(s))
	return string(b)
}
