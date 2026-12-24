package install

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func testPayloadFiles(suffix string) map[string][]byte {
	return map[string][]byte{
		"ag" + suffix:                        []byte("FAKE-AG-BINARY-" + suffix + "\n"),
		"agh" + suffix:                       []byte("FAKE-AGH-BINARY-" + suffix + "\n"),
		"ag-core" + suffix:                   []byte("FAKE-CORE-BINARY-" + suffix + "\n"),
		"README.md":                          []byte("# 测试 README\n安装 启动 卸载\n"),
		"THEMES.md":                          []byte("# 主题说明\n"),
		"config.example.json":                []byte("{\"version\":1,\"provider\":{\"url\":\"\",\"model\":\"\"}}\n"),
		"THIRD_PARTY_NOTICES.md":             []byte("# Third Party Notices\nMIT / BSD\n"),
		"aigentum.svg":                       []byte(defaultIconSVG),
		"share/aigentum/config.example.json": []byte("{\"version\":1}\n"),
		"docs/使用 说明.txt":                     []byte("中文文档内容\n"),
	}
}

func buildZipBytes(t *testing.T, files map[string][]byte, withManifest bool, edition string) []byte {
	t.Helper()
	var mf []PackageFileEntry
	if withManifest {
		for name, data := range files {
			mf = append(mf, PackageFileEntry{Path: name, SHA256: sha256Hex(data), Size: int64(len(data)), Role: "test"})
		}
		pm := PackageManifest{Product: ProductName, Edition: edition, Version: "0.1.0", GOOS: "windows", Arch: "amd64", Files: mf}
		b, err := json.MarshalIndent(pm, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		files = cloneFiles(files)
		files[PackageManifestName] = b
	}
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	// stable order
	names := make([]string, 0, len(files))
	for n := range files {
		names = append(names, n)
	}
	sortStrings(names)
	for _, name := range names {
		w, err := zw.CreateHeader(&zip.FileHeader{Name: name, Method: zip.Deflate, ExternalAttrs: uint32(0o644) << 16})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(files[name]); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func cloneFiles(in map[string][]byte) map[string][]byte {
	out := make(map[string][]byte, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

type simEnvSnapshot struct {
	PathEntries []string       `json:"path_entries"`
	Registry    map[string]any `json:"registry"`
}

func readSimEnv(t *testing.T, simRoot string) (simEnvSnapshot, map[string]any) {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(simRoot, SimEnvFileName))
	if err != nil {
		t.Fatalf("read env.json: %v", err)
	}
	var s simEnvSnapshot
	if err := json.Unmarshal(b, &s); err != nil {
		t.Fatalf("unmarshal env.json: %v", err)
	}
	var raw map[string]any
	_ = json.Unmarshal(b, &raw)
	return s, raw
}

func simulateNewShellFind(entries []string, name, goos string) string {
	for _, dir := range entries {
		candidates := []string{name}
		if goos == "windows" {
			candidates = append([]string{name + ".exe"}, candidates...)
		}
		for _, c := range candidates {
			p := filepath.Join(dir, c)
			if fileExistsRegular(p) {
				return p
			}
		}
	}
	return ""
}

func countPathEntries(entries []string, target string, windowsLike bool) int {
	n := 0
	for _, e := range entries {
		if samePath(e, target, windowsLike) {
			n++
		}
	}
	return n
}

func baseOptions(zipData []byte, simRoot string, edition, version, goos string) Options {
	return Options{
		Payload:       zipData,
		Bundle:        Bundle{Edition: edition, Version: version, GOOS: goos, Arch: "amd64"},
		SimRoot:       simRoot,
		GOOS:          goos,
		SkipDepsProbe: true,
	}
}

func TestInstallTerminalSimRootWithChineseAndSpaces(t *testing.T) {
	ctx := context.Background()
	root := filepath.Join(t.TempDir(), "中文 根目录 with spaces")
	simRoot := filepath.Join(root, "sim 环境 root")
	binDir := filepath.Join(root, "bin 命令 目录")
	appDir := filepath.Join(root, "开始 菜单 Programs")
	uninstallDir := filepath.Join(root, "卸载 目录")

	// Pre-seed foreign PATH entries plus duplicate entries of future BinDir.
	simRootMk := simRoot
	if err := os.MkdirAll(simRootMk, 0o755); err != nil {
		t.Fatal(err)
	}
	preEnv := map[string]any{
		"path_entries": []string{`D:\OtherTools`, binDir, `D:\Another`, binDir},
		"registry":     map[string]any{"keep_me": "untouched"},
	}
	pb, _ := json.Marshal(preEnv)
	if err := os.WriteFile(filepath.Join(simRoot, SimEnvFileName), pb, 0o644); err != nil {
		t.Fatal(err)
	}

	payload := buildZipBytes(t, testPayloadFiles(".exe"), true, EditionTerminal)
	opts := baseOptions(payload, simRoot, EditionTerminal, "0.1.0", "windows")
	opts.Prefix = filepath.Join(root, "prefix 安装 根")
	opts.BinDir = binDir
	opts.AppDir = appDir
	opts.UninstallDir = uninstallDir

	res, err := Install(ctx, opts)
	if err != nil || !res.OK {
		t.Fatalf("Install failed: err=%v res=%+v", err, res)
	}
	if res.Edition != EditionTerminal {
		t.Fatalf("edition=%s", res.Edition)
	}
	// ag installed, agh NOT installed by terminal edition.
	agPath := filepath.Join(binDir, "ag.exe")
	if !fileExistsRegular(agPath) {
		t.Fatalf("missing %s", agPath)
	}
	if fileExistsRegular(filepath.Join(binDir, "agh.exe")) || fileExistsRegular(filepath.Join(binDir, "ag-core.exe")) {
		t.Fatal("terminal edition must not install agh or ag-core")
	}
	if len(res.Commands) != 1 || res.Commands[0] != "ag" {
		t.Fatalf("commands=%v", res.Commands)
	}

	// Application entry shortcut is real and points to our ag.exe with NO required arguments.
	fi, err := os.Stat(res.AppEntry)
	if err != nil || fi.Size() == 0 {
		t.Fatalf("shortcut missing/empty: %v", err)
	}
	sc, err := ReadShortcut(res.AppEntry)
	if err != nil {
		t.Fatalf("parse lnk: %v", err)
	}
	assertSameFile(t, sc.TargetPath, agPath)
	if sc.Arguments != "" {
		t.Fatalf("shortcut Arguments should be empty for zero-arg ag launch, got %q", sc.Arguments)
	}
	if sc.WorkingDirectory == "" {
		t.Fatalf("shortcut WorkingDirectory must be non-empty (user home)")
	}
	if sc.WindowStyle != 1 {
		t.Fatalf("WindowStyle=%d want 1 (normal window, not minimized)", sc.WindowStyle)
	}
	if sc.AppUserModelID != AppUserModelID {
		t.Fatalf("shortcut AppUserModelID=%q want %q", sc.AppUserModelID, AppUserModelID)
	}

	// Uninstall shortcut also exists and is non-empty.
	if _, err := os.Stat(filepath.Join(uninstallDir, UninstallShortcutName)); err != nil {
		t.Fatalf("uninstall shortcut missing: %v", err)
	}

	// Non-binary files under Prefix (incl. Chinese subdir and share/ example config).
	for _, rel := range []string{"README.md", "config.example.json", "THIRD_PARTY_NOTICES.md", "aigentum.svg", filepath.FromSlash("share/aigentum/config.example.json"), filepath.FromSlash("docs/使用 说明.txt")} {
		if !fileExistsRegular(filepath.Join(res.Prefix, rel)) {
			t.Fatalf("missing extracted file %s", rel)
		}
	}

	// env.json PATH & registry assertions.
	env, rawEnv := readSimEnv(t, simRoot)
	if countPathEntries(env.PathEntries, binDir, true) != 1 {
		t.Fatalf("BinDir must appear once in path_entries: %v", env.PathEntries)
	}
	if env.Registry["keep_me"] != "untouched" {
		t.Fatal("unrelated simulated registry value must be preserved")
	}
	wantEntries := []string{`D:\OtherTools`, binDir, `D:\Another`}
	if strings.Join(env.PathEntries, "|") != strings.Join(wantEntries, "|") {
		t.Fatalf("path_entries order should be preserved without duplicates: got %v want %v", env.PathEntries, wantEntries)
	}
	if rawEnv["path_entries"] == nil || env.Registry[simRegKey(EnvironmentRegistryKey, "Path", "windows")] == nil {
		t.Fatal("expected path_entries and Environment Path registry mirror")
	}
	foundDisplayName := false
	foundVersion := false
	for k, v := range env.Registry {
		if strings.Contains(k, `Uninstall\AIgentum Terminal`) {
			if strings.HasSuffix(k, "DisplayName") && v == ProductName {
				foundDisplayName = true
			}
			if strings.HasSuffix(k, "DisplayVersion") && v == "0.1.0" {
				foundVersion = true
			}
		}
	}
	if !foundDisplayName || !foundVersion {
		t.Fatalf("simulated uninstall registry values incomplete: %v", env.Registry)
	}

	// Simulate a brand new shell resolving `ag` via PATH order.
	gotAg := simulateNewShellFind(env.PathEntries, "ag", "windows")
	if !samePath(gotAg, agPath, true) {
		t.Fatalf("new shell lookup for ag returned %q, want %q", gotAg, agPath)
	}
	// NonBinaryFiles must NOT overwrite BinDir with docs.
	if fileExistsRegular(filepath.Join(binDir, "README.md")) {
		t.Fatal("README.md should live under Prefix, not BinDir")
	}
}

func assertSameFile(t *testing.T, gotPath, wantPath string) {
	t.Helper()
	if strings.EqualFold(filepath.Clean(gotPath), filepath.Clean(wantPath)) {
		return
	}
	gi, err1 := os.Stat(gotPath)
	wi, err2 := os.Stat(wantPath)
	if err1 == nil && err2 == nil && os.SameFile(gi, wi) {
		return
	}
	t.Fatalf("path mismatch: got %q (%v), want %q (%v)", gotPath, err1, wantPath, err2)
}

func TestTerminalFullSwitchAndIdempotentReinstall(t *testing.T) {
	ctx := context.Background()
	base := t.TempDir()
	simRoot := filepath.Join(base, "sim-root")
	binDir := filepath.Join(base, "managed bin")
	appDir := filepath.Join(base, "apps")
	unDir := filepath.Join(base, "uninst")
	foreignDir := filepath.Join(base, "foreign-other")
	if err := os.MkdirAll(foreignDir, 0o755); err != nil {
		t.Fatal(err)
	}
	foreignAgh := filepath.Join(foreignDir, "agh.exe")
	if err := os.WriteFile(foreignAgh, []byte("FOREIGN AGH"), 0o755); err != nil {
		t.Fatal(err)
	}

	pWin := buildZipBytes(t, testPayloadFiles(".exe"), false, "")
	mkOpts := func(ed, ver string) Options {
		o := baseOptions(pWin, simRoot, ed, ver, "windows")
		o.BinDir = binDir
		o.AppDir = appDir
		o.UninstallDir = unDir
		return o
	}

	// 1. terminal install
	r1, err := Install(ctx, mkOpts(EditionTerminal, "0.1.0"))
	if err != nil || !r1.OK {
		t.Fatalf("terminal install: %v %+v", err, r1)
	}

	// 2. Reinstall same version and newer version -> idempotent PATH and shortcuts.
	for _, v := range []string{"0.1.0", "0.2.0"} {
		r, err := Install(ctx, mkOpts(EditionTerminal, v))
		if err != nil || !r.OK {
			t.Fatalf("reinstall %s: %v", v, err)
		}
	}
	env, _ := readSimEnv(t, simRoot)
	if countPathEntries(env.PathEntries, binDir, true) != 1 {
		t.Fatalf("PATH duplicates after reinstall: %v", env.PathEntries)
	}
	entries, _ := os.ReadDir(appDir)
	mainLnkCount := 0
	for _, e := range entries {
		if e.Name() == ShortcutName {
			mainLnkCount++
		}
	}
	if mainLnkCount != 1 {
		t.Fatalf("expected exactly one %s in %v", ShortcutName, entries)
	}

	// 3. Upgrade to full: agh + ag-core appear in same BinDir.
	rf, err := Install(ctx, mkOpts(EditionFull, "0.2.0"))
	if err != nil || !rf.OK {
		t.Fatalf("full upgrade: %v %+v", err, rf)
	}
	if len(rf.Commands) != 2 {
		t.Fatalf("full commands: %v", rf.Commands)
	}
	for _, n := range []string{"ag.exe", "agh.exe", "ag-core.exe"} {
		p := filepath.Join(binDir, n)
		if !fileExistsRegular(p) {
			t.Fatalf("missing %s", p)
		}
		// All three in the exact same directory:
		if filepath.Dir(p) != filepath.Dir(filepath.Join(binDir, "ag.exe")) {
			t.Fatalf("not same directory: %s", p)
		}
	}
	// env.json agh lookup works
	env, _ = readSimEnv(t, simRoot)
	if got := simulateNewShellFind(env.PathEntries, "agh", "windows"); !samePath(got, filepath.Join(binDir, "agh.exe"), true) {
		t.Fatalf("shell lookup agh got %q", got)
	}
	// Uninstall registry still single entry
	countUninstKeys := 0
	for k := range env.Registry {
		if strings.Contains(k, `Uninstall\AIgentum Terminal\DisplayName`) {
			countUninstKeys++
		}
	}
	if countUninstKeys != 1 {
		t.Fatalf("expected 1 DisplayName key, got %d", countUninstKeys)
	}

	// Add user-owned files inside BinDir and Prefix to verify preservation.
	userBinFile := filepath.Join(binDir, "user-custom.exe")
	userPrefixFile := filepath.Join(rf.Prefix, "user-notes.txt")
	if err := os.WriteFile(userBinFile, []byte("KEEP"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(userPrefixFile, []byte("KEEP-NOTES"), 0o644); err != nil {
		t.Fatal(err)
	}

	// 4. Switch back to terminal: removed_components has agh & ag-core, only managed files removed.
	rt, err := Install(ctx, mkOpts(EditionTerminal, "0.2.0"))
	if err != nil || !rt.OK {
		t.Fatalf("switch to terminal: %v %+v", err, rt)
	}
	if !containsStringFold(rt.RemovedComponents, "agh", false) || !containsStringFold(rt.RemovedComponents, "ag-core", false) {
		t.Fatalf("removed_components=%v want agh, ag-core", rt.RemovedComponents)
	}
	jb, _ := json.Marshal(rt)
	if !strings.Contains(string(jb), `"removed_components"`) || !strings.Contains(string(jb), `"agh"`) {
		t.Fatalf("json missing removed_components: %s", jb)
	}
	if fileExistsRegular(filepath.Join(binDir, "agh.exe")) || fileExistsRegular(filepath.Join(binDir, "ag-core.exe")) {
		t.Fatal("managed agh/ag-core should be removed after switching to terminal")
	}
	if !fileExistsRegular(filepath.Join(binDir, "ag.exe")) {
		t.Fatal("ag.exe must remain")
	}
	if b, _ := os.ReadFile(userBinFile); string(b) != "KEEP" {
		t.Fatal("user file in BinDir must be preserved")
	}
	if b, _ := os.ReadFile(userPrefixFile); string(b) != "KEEP-NOTES" {
		t.Fatal("user file in Prefix must be preserved")
	}
	if b, _ := os.ReadFile(foreignAgh); string(b) != "FOREIGN AGH" {
		t.Fatal("foreign agh outside installation must not be touched")
	}
}

func TestForeignCommandConflictsAbortWithoutSideEffects(t *testing.T) {
	ctx := context.Background()

	t.Run("foreign ag in BinDir", func(t *testing.T) {
		base := t.TempDir()
		simRoot := filepath.Join(base, "sim")
		binDir := filepath.Join(base, "bin")
		appDir := filepath.Join(base, "apps")
		prefix := filepath.Join(base, "prefix")
		if err := os.MkdirAll(binDir, 0o755); err != nil {
			t.Fatal(err)
		}
		foreign := filepath.Join(binDir, "ag.exe")
		if err := os.WriteFile(foreign, []byte("ORIGINAL FOREIGN CONTENT"), 0o755); err != nil {
			t.Fatal(err)
		}
		preEnv := `{"path_entries":["D:\\Keep1"],"registry":{"keep":"yes"}}`
		if err := os.MkdirAll(simRoot, 0o755); err != nil {
			t.Fatal(err)
		}
		envPath := filepath.Join(simRoot, SimEnvFileName)
		if err := os.WriteFile(envPath, []byte(preEnv), 0o644); err != nil {
			t.Fatal(err)
		}

		o := baseOptions(buildZipBytes(t, testPayloadFiles(".exe"), false, ""), simRoot, EditionTerminal, "0.1.0", "windows")
		o.BinDir = binDir
		o.AppDir = appDir
		o.Prefix = prefix
		res, err := Install(ctx, o)
		if err == nil || res.OK {
			t.Fatalf("expected conflict error, got res.OK=%v err=%v", res.OK, err)
		}
		var ce *ConflictError
		if !errors.As(err, &ce) {
			t.Fatalf("expected *ConflictError, got %T", err)
		}
		if len(res.Conflicts) == 0 || !strings.Contains(err.Error(), foreign) || !strings.Contains(err.Error(), "--bin-dir") {
			t.Fatalf("conflict info incomplete: conflicts=%v err=%v", res.Conflicts, err)
		}
		if b, _ := os.ReadFile(foreign); string(b) != "ORIGINAL FOREIGN CONTENT" {
			t.Fatal("foreign ag.exe content was modified!")
		}
		if b, _ := os.ReadFile(envPath); string(b) != preEnv {
			t.Fatalf("env.json modified during rejected install: %s", b)
		}
		if _, err := os.Stat(filepath.Join(appDir, ShortcutName)); !os.IsNotExist(err) {
			t.Fatal("shortcut must not be created on conflict")
		}
		if _, err := os.Stat(filepath.Join(prefix, "README.md")); !os.IsNotExist(err) {
			t.Fatal("partial files must not be extracted on conflict")
		}
	})

	t.Run("foreign ag earlier in simulated PATH", func(t *testing.T) {
		base := t.TempDir()
		simRoot := filepath.Join(base, "sim")
		foreignDir := filepath.Join(base, "earlier path dir")
		_ = os.MkdirAll(foreignDir, 0o755)
		_ = os.MkdirAll(simRoot, 0o755)
		foreign := filepath.Join(foreignDir, "ag.exe")
		_ = os.WriteFile(foreign, []byte("FOREIGN PATH AG"), 0o755)

		entries := []string{foreignDir, filepath.Join(base, "second")}
		preEnv := map[string]any{"path_entries": entries, "registry": map[string]any{}}
		pb, _ := json.Marshal(preEnv)
		envPath := filepath.Join(simRoot, SimEnvFileName)
		_ = os.WriteFile(envPath, pb, 0o644)

		binDir := filepath.Join(base, "fresh bin")
		o := baseOptions(buildZipBytes(t, testPayloadFiles(".exe"), false, ""), simRoot, EditionTerminal, "0.1.0", "windows")
		o.BinDir = binDir
		res, err := Install(ctx, o)
		if err == nil || res.OK || len(res.Conflicts) == 0 {
			t.Fatalf("expected PATH shadow conflict: res=%+v err=%v", res, err)
		}
		if !strings.Contains(err.Error(), foreign) {
			t.Fatalf("error must contain conflicting path: %v", err)
		}
		if b, _ := os.ReadFile(foreign); string(b) != "FOREIGN PATH AG" {
			t.Fatal("foreign PATH ag.exe overwritten")
		}
		if b, _ := os.ReadFile(envPath); !bytes.Equal(b, pb) {
			t.Fatal("env.json path_entries must not be reordered on conflict")
		}
		if fileExistsRegular(filepath.Join(binDir, "ag.exe")) {
			t.Fatal("ag.exe should not be written to BinDir on preflight conflict")
		}
	})

	t.Run("foreign agh blocks full but not terminal", func(t *testing.T) {
		base := t.TempDir()
		simRoot := filepath.Join(base, "sim")
		binDir := filepath.Join(base, "bin")
		_ = os.MkdirAll(binDir, 0o755)
		foreignAgh := filepath.Join(binDir, "agh.exe")
		_ = os.WriteFile(foreignAgh, []byte("FOREIGN AGH"), 0o755)

		zipWin := buildZipBytes(t, testPayloadFiles(".exe"), false, "")
		of := baseOptions(zipWin, simRoot, EditionFull, "0.1.0", "windows")
		of.BinDir = binDir
		res, err := Install(ctx, of)
		if err == nil || res.OK {
			t.Fatal("full install must reject foreign agh.exe")
		}

		ot := baseOptions(zipWin, simRoot, EditionTerminal, "0.1.0", "windows")
		ot.BinDir = binDir
		resT, err := Install(ctx, ot)
		if err != nil || !resT.OK {
			t.Fatalf("terminal install should succeed alongside foreign agh: %v %+v", err, resT)
		}
		if b, _ := os.ReadFile(foreignAgh); string(b) != "FOREIGN AGH" {
			t.Fatal("foreign agh.exe must remain untouched after terminal install")
		}
	})
}

func TestUninstallOnlyManagedAndPATHRules(t *testing.T) {
	ctx := context.Background()
	base := t.TempDir()
	simRoot := filepath.Join(base, "sim")
	binDir := filepath.Join(base, "bin keep")
	appDir := filepath.Join(base, "apps")
	_ = os.MkdirAll(simRoot, 0o755)
	preEntries := []string{filepath.Join(base, "system dir")}
	preEnv := map[string]any{"path_entries": preEntries, "registry": map[string]any{"HKCU\\Keep": "1"}}
	pb, _ := json.Marshal(preEnv)
	_ = os.WriteFile(filepath.Join(simRoot, SimEnvFileName), pb, 0o644)

	zipWin := buildZipBytes(t, testPayloadFiles(".exe"), false, "")
	o := baseOptions(zipWin, simRoot, EditionFull, "0.1.0", "windows")
	o.BinDir = binDir
	o.AppDir = appDir

	r, err := Install(ctx, o)
	if err != nil || !r.OK {
		t.Fatalf("install: %v", err)
	}
	// User drops extra file into BinDir after install + user config outside BinDir.
	userFile := filepath.Join(binDir, "user-extra.txt")
	_ = os.WriteFile(userFile, []byte("user data"), 0o644)
	skillDir := filepath.Join(base, "home", ".aigentum", "skills", "demo")
	_ = os.MkdirAll(skillDir, 0o755)
	skillFile := filepath.Join(skillDir, "SKILL.md")
	_ = os.WriteFile(skillFile, []byte("skill"), 0o644)
	o.HomeDir = filepath.Join(base, "home")

	ur, err := Uninstall(ctx, o)
	if err != nil || !ur.OK {
		t.Fatalf("uninstall failed: %v %+v", err, ur)
	}
	if !strings.Contains(ur.Action, "uninstall") {
		t.Fatalf("action=%s", ur.Action)
	}
	for _, n := range []string{"ag.exe", "agh.exe", "ag-core.exe", LinuxUninstallScript} {
		if fileExistsRegular(filepath.Join(binDir, n)) {
			t.Fatalf("managed file still present: %s", n)
		}
	}
	if fileExistsRegular(filepath.Join(appDir, ShortcutName)) {
		t.Fatal("application shortcut should be removed")
	}
	if fileExistsRegular(userFile) == false {
		t.Fatal("user file in BinDir must be preserved")
	}
	if _, err := os.Stat(binDir); err != nil {
		t.Fatal("BinDir itself must remain when user files exist")
	}
	if !fileExistsRegular(skillFile) {
		t.Fatal("user skills must be preserved")
	}

	env, _ := readSimEnv(t, simRoot)
	if countPathEntries(env.PathEntries, binDir, true) != 0 {
		t.Fatalf("installer-added BinDir should be removed from PATH: %v", env.PathEntries)
	}
	if !containsPath(env.PathEntries, preEntries[0], true) {
		t.Fatalf("unrelated PATH entry removed: %v", env.PathEntries)
	}
	if env.Registry["HKCU\\Keep"] != "1" {
		t.Fatal("unrelated registry entry removed")
	}
	for k := range env.Registry {
		if strings.Contains(strings.ToLower(k), strings.ToLower(UninstallRegistryKey)) {
			t.Fatalf("uninstall registry entry still present: %s", k)
		}
	}

	// Case 2: user already had BinDir in PATH before install (PathAdded=false) -> uninstall keeps it.
	simRoot2 := filepath.Join(base, "sim2")
	_ = os.MkdirAll(simRoot2, 0o755)
	pb2, _ := json.Marshal(map[string]any{"path_entries": []string{binDir}, "registry": map[string]any{}})
	_ = os.WriteFile(filepath.Join(simRoot2, SimEnvFileName), pb2, 0o644)
	o2 := o
	o2.SimRoot = simRoot2
	if _, err := Install(ctx, o2); err != nil {
		t.Fatal(err)
	}
	if _, err := Uninstall(ctx, o2); err != nil {
		t.Fatal(err)
	}
	env2, _ := readSimEnv(t, simRoot2)
	if !containsPath(env2.PathEntries, binDir, true) {
		t.Fatal("pre-existing user PATH entry must be kept on uninstall")
	}

	// Idempotent uninstall with no installation present.
	ur2, err := Uninstall(ctx, o2)
	if err != nil || !ur2.OK {
		t.Fatalf("uninstall when nothing installed should be clean: %v %+v", err, ur2)
	}
}

func TestSimulatedLinuxDesktopAndScript(t *testing.T) {
	ctx := context.Background()
	base := filepath.Join(t.TempDir(), "linux 模拟 目录")
	simRoot := filepath.Join(base, "sim root")
	binDir := filepath.Join(base, "home .local", "bin")
	appDir := filepath.Join(base, "home .local", "applications")
	prefix := filepath.Join(base, "prefix")

	// Linux-style ELF shell scripts in payload (without .exe).
	linuxFiles := map[string][]byte{
		"ag":                     []byte("#!/bin/sh\necho fake ag\n"),
		"agh":                    []byte("#!/bin/sh\necho fake agh\n"),
		"ag-core":                []byte("#!/bin/sh\necho fake core\n"),
		"README.md":              []byte("readme"),
		"config.example.json":    []byte("{}"),
		"THIRD_PARTY_NOTICES.md": []byte("notices"),
	}
	payload := buildZipBytes(t, linuxFiles, false, "")

	o := baseOptions(payload, simRoot, EditionFull, "0.1.0", "linux")
	o.Prefix = prefix
	o.BinDir = binDir
	o.AppDir = appDir
	o.HomeDir = filepath.Join(base, "home")

	r, err := Install(ctx, o)
	if err != nil || !r.OK {
		t.Fatalf("linux sim install: %v %+v", err, r)
	}
	deskBytes, err := os.ReadFile(r.AppEntry)
	if err != nil {
		t.Fatal(err)
	}
	desk := string(deskBytes)
	for _, want := range []string{
		"[Desktop Entry]",
		"Type=Application",
		"Name=AIgentum Terminal",
		"Exec=" + desktopQuote(filepath.Join(binDir, "ag")) + "\n",
		"Icon=" + desktopValueEscape(filepath.Join(prefix, IconFileName)),
		"Terminal=false",
		"Categories=Utility;TerminalEmulator;",
	} {
		if !strings.Contains(desk, want) {
			t.Fatalf(".desktop missing %q:\n%s", want, desk)
		}
	}
	agInfo, err := os.Stat(filepath.Join(binDir, "ag"))
	if err != nil || agInfo.Size() == 0 {
		t.Fatalf("ag binary missing: %v", err)
	}
	if runtime.GOOS != "windows" && agInfo.Mode()&0o111 == 0 {
		t.Fatalf("ag should have executable mode: %v", agInfo.Mode())
	}
	scriptPath := filepath.Join(binDir, LinuxUninstallScript)
	scriptBytes, err := os.ReadFile(scriptPath)
	if err != nil {
		t.Fatal("linux uninstall helper missing")
	}
	if !strings.Contains(string(scriptBytes), "uninstall --managed") {
		t.Fatalf("uninstall script wrong content: %s", scriptBytes)
	}

	ur, err := Uninstall(ctx, o)
	if err != nil || !ur.OK {
		t.Fatalf("linux sim uninstall: %v %+v", err, ur)
	}
	if fileExistsRegular(r.AppEntry) || fileExistsRegular(scriptPath) {
		t.Fatal("linux uninstall must remove .desktop and uninstall script")
	}
}

func TestDepsProbeWarningsDoNotBlockFullInstall(t *testing.T) {
	ctx := context.Background()
	base := t.TempDir()
	o := baseOptions(buildZipBytes(t, testPayloadFiles(".exe"), false, ""), filepath.Join(base, "sim"), EditionFull, "0.1.0", "windows")
	o.SkipDepsProbe = false
	o.LookPath = func(name string) (string, error) { return "", errors.New("not found") }
	res, err := Install(ctx, o)
	if err != nil || !res.OK {
		t.Fatalf("missing WezTerm/shell must not block installation: %v", err)
	}
	joined := strings.Join(res.Warnings, "\n")
	if strings.Contains(joined, "未检测到 WezTerm") || !strings.Contains(joined, "ag doctor") || !strings.Contains(joined, "Git Bash") {
		t.Fatalf("expected Git Bash guidance warning and NO external WezTerm warning (terminal is bundled): %v", res.Warnings)
	}
	if !fileExistsRegular(filepath.Join(res.BinDir, "agh.exe")) {
		t.Fatal("agh must still be installed without external WezTerm")
	}
}

func TestPayloadValidationRejectsUnsafeAndForbidden(t *testing.T) {
	validFiles := map[string][]byte{
		"ag.exe":    []byte("fake ag content long enough"),
		"README.md": []byte("ok"),
	}
	valid := buildZipBytes(t, cloneFiles(validFiles), false, "")

	cases := []struct {
		name   string
		mutate func() ([]byte, ValidateOptions)
	}{
		{
			name: "parent traversal",
			mutate: func() ([]byte, ValidateOptions) {
				f := cloneFiles(validFiles)
				f["../evil.txt"] = []byte("x")
				return buildZipBytes(t, f, false, ""), ValidateOptions{}
			},
		},
		{
			name: "nested parent traversal",
			mutate: func() ([]byte, ValidateOptions) {
				f := cloneFiles(validFiles)
				f["docs/../../evil.txt"] = []byte("x")
				return buildZipBytes(t, f, false, ""), ValidateOptions{}
			},
		},
		{
			name: "windows backslash traversal",
			mutate: func() ([]byte, ValidateOptions) {
				f := cloneFiles(validFiles)
				f[`..\evil.exe`] = []byte("x")
				return buildZipBytes(t, f, false, ""), ValidateOptions{}
			},
		},
		{
			name: "absolute unix path",
			mutate: func() ([]byte, ValidateOptions) {
				f := cloneFiles(validFiles)
				f["/tmp/evil"] = []byte("x")
				return buildZipBytes(t, f, false, ""), ValidateOptions{}
			},
		},
		{
			name: "absolute drive path",
			mutate: func() ([]byte, ValidateOptions) {
				f := cloneFiles(validFiles)
				f[`C:\evil.exe`] = []byte("x")
				return buildZipBytes(t, f, false, ""), ValidateOptions{}
			},
		},
		{
			name: ".aigentum.json",
			mutate: func() ([]byte, ValidateOptions) {
				f := cloneFiles(validFiles)
				f["sub/.aigentum.json"] = []byte("{}")
				return buildZipBytes(t, f, false, ""), ValidateOptions{}
			},
		},
		{
			name: "AUDIT.md",
			mutate: func() ([]byte, ValidateOptions) {
				f := cloneFiles(validFiles)
				f["AUDIT.md"] = []byte("secret")
				return buildZipBytes(t, f, false, ""), ValidateOptions{}
			},
		},
		{
			name: ".git path",
			mutate: func() ([]byte, ValidateOptions) {
				f := cloneFiles(validFiles)
				f[".git/config"] = []byte("[core]")
				return buildZipBytes(t, f, false, ""), ValidateOptions{}
			},
		},
		{
			name: "spec and todo",
			mutate: func() ([]byte, ValidateOptions) {
				f := cloneFiles(validFiles)
				f["todo"] = []byte("x")
				return buildZipBytes(t, f, false, ""), ValidateOptions{}
			},
		},
		{
			name: "external wezterm binary",
			mutate: func() ([]byte, ValidateOptions) {
				f := cloneFiles(validFiles)
				f["wezterm-gui.exe"] = []byte("MZ")
				return buildZipBytes(t, f, false, ""), ValidateOptions{}
			},
		},
		{
			name: "log file",
			mutate: func() ([]byte, ValidateOptions) {
				f := cloneFiles(validFiles)
				f["debug.log"] = []byte("log")
				return buildZipBytes(t, f, false, ""), ValidateOptions{}
			},
		},
		{
			name: "single file size limit",
			mutate: func() ([]byte, ValidateOptions) {
				return buildZipBytes(t, cloneFiles(validFiles), false, ""), ValidateOptions{MaxFileSize: 8}
			},
		},
		{
			name: "total size limit",
			mutate: func() ([]byte, ValidateOptions) {
				return buildZipBytes(t, cloneFiles(validFiles), false, ""), ValidateOptions{MaxTotalSize: 25}
			},
		},
		{
			name: "missing ag binary",
			mutate: func() ([]byte, ValidateOptions) {
				return buildZipBytes(t, map[string][]byte{"README.md": []byte("no binary")}, false, ""), ValidateOptions{}
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			data, vo := tc.mutate()
			_, err := ValidatePayload(data, vo)
			if err == nil {
				t.Fatalf("expected validation error for %s, got nil", tc.name)
			}
		})
	}

	t.Run("bundled wezterm under runtime allowed", func(t *testing.T) {
		f := cloneFiles(validFiles)
		f["runtime/wezterm-gui.exe"] = []byte("MZ-bundled")
		f["runtime/conpty.dll"] = []byte("MZ-dll")
		if _, err := ValidatePayload(buildZipBytes(t, f, false, ""), ValidateOptions{}); err != nil {
			t.Fatalf("expected runtime/ bundled wezterm files to pass: %v", err)
		}
		f["docs/wezterm.exe"] = []byte("MZ-elsewhere")
		if _, err := ValidatePayload(buildZipBytes(t, f, false, ""), ValidateOptions{}); err == nil {
			t.Fatal("wezterm binary outside runtime/ must be rejected")
		}
	})

	// Symlink entry test (built manually to set symlink mode).
	t.Run("symlink escape", func(t *testing.T) {
		var buf bytes.Buffer
		zw := zip.NewWriter(&buf)
		h1 := &zip.FileHeader{Name: "ag.exe", Method: zip.Store}
		h1.SetMode(0o644)
		w1, _ := zw.CreateHeader(h1)
		_, _ = w1.Write([]byte("fake"))
		h2 := &zip.FileHeader{Name: "escape-link", Method: zip.Store}
		h2.SetMode(os.ModeSymlink | 0o777)
		w2, _ := zw.CreateHeader(h2)
		_, _ = w2.Write([]byte("../../outside"))
		_ = zw.Close()
		if _, err := ValidatePayload(buf.Bytes(), ValidateOptions{}); err == nil {
			t.Fatal("symlink zip entry must be rejected")
		}
	})

	// Whitelist manifest tamper detection.
	t.Run("manifest sha256 mismatch", func(t *testing.T) {
		f := cloneFiles(validFiles)
		pm := PackageManifest{Edition: EditionTerminal, Files: []PackageFileEntry{{Path: "ag.exe", SHA256: sha256Hex([]byte("different")), Size: 4}}}
		mb, _ := json.Marshal(pm)
		f[PackageManifestName] = mb
		_, err := ValidatePayload(buildZipBytes(t, f, false, ""), ValidateOptions{})
		if err == nil {
			t.Fatal("manifest sha mismatch must fail")
		}
	})

	t.Run("manifest valid passes", func(t *testing.T) {
		if _, err := ValidatePayload(valid, ValidateOptions{}); err != nil {
			t.Fatalf("valid zip failed: %v", err)
		}
		// Raw (non-executable-looking) payload on simulated linux maps ag.exe -> ag.
		b := filepath.Join(t.TempDir(), "sim")
		o := baseOptions(buildZipBytes(t, map[string][]byte{"ag.exe": []byte("ELF content"), "README.md": []byte("r")}, false, ""), b, EditionTerminal, "0.1.0", "linux")
		res, err := Install(context.Background(), o)
		if err != nil || !res.OK {
			t.Fatalf("fallback ag.exe to linux ag failed: %v", err)
		}
		if !fileExistsRegular(filepath.Join(res.BinDir, "ag")) {
			t.Fatal("expected ag binary in linux BinDir")
		}
	})
}
