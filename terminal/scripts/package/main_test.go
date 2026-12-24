package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"aigentum/terminal/internal/install"
)

func writeStub(t *testing.T, dir, name string, content string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(content), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

func writeStubRuntimeDir(t *testing.T, goos string) (string, int) {
	t.Helper()
	dir := t.TempDir()
	gui, cli := "wezterm-gui", "wezterm"
	if goos == "windows" {
		gui += ".exe"
		cli += ".exe"
		writeStub(t, dir, "conpty.dll", "stub conpty dll\n")
		writeStub(t, dir, "OpenConsole.exe", "stub OpenConsole\n")
	}
	writeStub(t, dir, gui, "stub patched wezterm-gui binary\n")
	writeStub(t, dir, cli, "stub patched wezterm cli binary\n")
	if goos == "windows" {
		return dir, 4
	}
	return dir, 2
}

func TestAssembleStagingWhitelistAndNotices(t *testing.T) {
	root := t.TempDir()
	agStub := writeStub(t, root, "stub-ag", "stub ag binary content for packaging test\n")
	agwStub := writeStub(t, root, "stub-agw", "stub agw launcher content\n")
	winExtra := 0
	if runtime.GOOS == "windows" {
		winExtra = 1
	}
	rtDir, rtCount := writeStubRuntimeDir(t, runtime.GOOS)

	t.Run("terminal whitelist and docs", func(t *testing.T) {
		staging := filepath.Join(root, "staging-term")
		pm, err := AssembleStaging(context.Background(), StagingOptions{
			Edition:       "terminal",
			Version:       "0.1.0",
			GOOS:          runtime.GOOS,
			GOARCH:        runtime.GOARCH,
			StagingDir:    staging,
			AgBinary:      agStub,
			AgwBinary:     agwStub,
			RuntimeDir:    rtDir,
			SkipSelfCheck: true,
		})
		if err != nil {
			t.Fatalf("AssembleStaging terminal: %v", err)
		}
		if pm.Edition != install.EditionTerminal || len(pm.Files) != 8+rtCount+winExtra {
			t.Fatalf("unexpected manifest: %+v", pm)
		}
		for _, f := range pm.Files {
			if f.Path == "agh" || f.Path == "agh.exe" || strings.HasPrefix(f.Path, "ag-core") {
				t.Fatalf("terminal package must not contain %s", f.Path)
			}
			if f.SHA256 == "" || f.Size <= 0 {
				t.Fatalf("manifest entry missing hash/size: %+v", f)
			}
		}
		if _, err := os.Stat(filepath.Join(staging, install.PackageManifestName)); err != nil {
			t.Fatalf("install-manifest.json missing: %v", err)
		}
		notices, err := os.ReadFile(filepath.Join(staging, "THIRD_PARTY_NOTICES.md"))
		if err != nil {
			t.Fatal(err)
		}
		for _, want := range []string{"源码采用 MIT 许可证", "Copyright (c) 2026 AIgentum contributors", "BSD-3-Clause", "MIT", "golang.org/x/sys", "WezTerm"} {
			if !strings.Contains(string(notices), want) {
				t.Fatalf("THIRD_PARTY_NOTICES.md missing %q", want)
			}
		}
		cfgB, _ := os.ReadFile(filepath.Join(staging, "config.example.json"))
		if !json.Valid(cfgB) || strings.Contains(string(cfgB), `"api_key": "sk-`) {
			t.Fatalf("invalid or secret-bearing config.example.json: %s", cfgB)
		}
		zipBytes, err := BuildPayloadZip(staging)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := install.ValidatePayload(zipBytes, install.ValidateOptions{}); err != nil {
			t.Fatalf("ValidatePayload on staged zip failed: %v", err)
		}
	})

	t.Run("full includes agh and ag-core beside ag", func(t *testing.T) {
		aghStub := writeStub(t, root, "stub-agh", "stub agh\n")
		coreStub := writeStub(t, root, "stub-core", "stub ag-core\n")
		staging := filepath.Join(root, "staging-full")
		pm, err := AssembleStaging(context.Background(), StagingOptions{
			Edition:      "full",
			Version:      "0.1.0",
			GOOS:         runtime.GOOS,
			GOARCH:       runtime.GOARCH,
			StagingDir:   staging,
			AgBinary:     agStub,
			AgwBinary:    agwStub,
			AghBinary:    aghStub,
			AgCoreBinary: coreStub,
			RuntimeDir:   rtDir,
		})
		if err != nil {
			t.Fatalf("AssembleStaging full: %v", err)
		}
		if len(pm.Files) != 10+rtCount+winExtra {
			t.Fatalf("full manifest should list %d files, got %d", 10+rtCount+winExtra, len(pm.Files))
		}
		for _, n := range []string{"ag", "agh", "ag-core"} {
			if _, err := os.Stat(filepath.Join(staging, exeNameFor(n, runtime.GOOS))); err != nil {
				t.Fatalf("missing %s in staging: %v", n, err)
			}
		}
		// Copying agh into a terminal whitelist staging dir is rejected.
		if err := os.WriteFile(filepath.Join(staging, "stray.txt"), []byte("x"), 0o644); err == nil {
			if _, err := ValidateStagingDir(staging, "full", "0.1.0", runtime.GOOS, runtime.GOARCH); err == nil {
				t.Fatal("expected non-whitelist stray.txt to fail validation")
			}
		}
	})

	t.Run("forbidden and non-whitelist files rejected", func(t *testing.T) {
		badFiles := []string{
			".aigentum.json", "AUDIT.md", "spec.md", "todo", "wezterm.exe", "bash.exe",
			"run.log", ".git/config", "skills/demo/SKILL.md", "id_rsa", "LICENSE",
			"agh.exe", "runtime/bash.exe", "runtime/wezterm-gui.pdb", "runtime/notes.txt", "runtime/unknown.exe",
		}
		for _, rel := range badFiles {
			t.Run(rel, func(t *testing.T) {
				staging := filepath.Join(root, "bad", strings.ReplaceAll(rel, "/", "_"))
				if _, err := AssembleStaging(context.Background(), StagingOptions{
					Edition: "terminal", Version: "0.1.0",
					GOOS: runtime.GOOS, GOARCH: runtime.GOARCH,
					StagingDir: staging, AgBinary: agStub, AgwBinary: agwStub, RuntimeDir: rtDir,
				}); err != nil {
					t.Fatalf("baseline staging failed: %v", err)
				}
				p := filepath.Join(staging, filepath.FromSlash(rel))
				if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(p, []byte("secret or forbidden"), 0o644); err != nil {
					t.Fatal(err)
				}
				if _, err := ValidateStagingDir(staging, "terminal", "0.1.0", runtime.GOOS, runtime.GOARCH); err == nil {
					t.Fatalf("expected %s to be rejected by staging whitelist", rel)
				}
			})
		}
	})
}

func TestBuildMissingAgSourceFailsCleanly(t *testing.T) {
	termDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(termDir, "go.mod"), []byte("module aigentum/terminal\n\ngo 1.26.6\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	distDir := filepath.Join(t.TempDir(), "dist")
	_, err := Build(context.Background(), Options{
		TerminalDir: termDir,
		DistDir:     distDir,
		BuildDir:    filepath.Join(t.TempDir(), "build"),
	})
	if err == nil || !strings.Contains(err.Error(), "cmd/ag") {
		t.Fatalf("expected missing cmd/ag error, got %v", err)
	}
	entries, _ := os.ReadDir(distDir)
	if len(entries) != 0 {
		t.Fatalf("dist should be empty on failed build, found %d entries", len(entries))
	}
}

func TestBuildWithStubBinariesEndToEnd(t *testing.T) {
	root := t.TempDir()
	// Stub ag is never executed by the installer; stub agh/ag-core likewise.
	agStub := writeStub(t, root, "input-ag", "MZ-stub-ag-binary\n")
	aghStub := writeStub(t, root, "input-agh", "MZ-stub-agh-binary\n")
	coreStub := writeStub(t, root, "input-core", "MZ-stub-agcore-binary\n")

	distDir := filepath.Join(root, "dist")
	buildDir := filepath.Join(root, "build")
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()

	rtNative, _ := writeStubRuntimeDir(t, runtime.GOOS)
	rtLinux, _ := writeStubRuntimeDir(t, "linux")
	arts, err := Build(ctx, Options{
		DistDir:      distDir,
		BuildDir:     buildDir,
		Version:      "0.1.0",
		AgBinary:     agStub,
		AghBinary:    aghStub,
		AgCoreBinary: coreStub,
		RuntimeDirs:  map[string]string{runtime.GOOS: rtNative, "linux": rtLinux},
		Targets: []Target{
			{Edition: "terminal", GOOS: runtime.GOOS, GOARCH: runtime.GOARCH},
			{Edition: "full", GOOS: runtime.GOOS, GOARCH: runtime.GOARCH},
			{Edition: "terminal", GOOS: "linux", GOARCH: "amd64"},
		},
	})
	if err != nil {
		t.Fatalf("Build failed: %v", err)
	}
	if len(arts) != 3 {
		t.Fatalf("expected 3 artifacts, got %d", len(arts))
	}

	// Cross-built linux installer must be an ELF binary.
	var cross Artifact
	for _, a := range arts {
		sumB, err := os.ReadFile(a.SHA256Path)
		if err != nil {
			t.Fatalf("missing sha256 sidecar for %s: %v", a.Name, err)
		}
		wantLine := a.SHA256 + "  " + a.Name
		if strings.TrimSpace(string(sumB)) != wantLine {
			t.Fatalf("sha256 sidecar mismatch: got %q want %q", string(sumB), wantLine)
		}
		if a.GOOS == "linux" {
			cross = a
		}
	}
	elfHeader := make([]byte, 4)
	f, err := os.Open(cross.Path)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.Read(elfHeader)
	_ = f.Close()
	if !bytes.Equal(elfHeader, []byte{0x7f, 'E', 'L', 'F'}) {
		t.Fatalf("cross-built linux installer is not ELF (header=%q)", elfHeader)
	}

	if runtime.GOOS != "windows" {
		t.Skip("native installer execution test runs on Windows host")
	}

	// Run native terminal + full installers against an isolated --sim-root.
	var termArt, fullArt Artifact
	for _, a := range arts {
		if a.GOOS != runtime.GOOS {
			continue
		}
		if a.Edition == "terminal" {
			termArt = a
		} else if a.Edition == "full" {
			fullArt = a
		}
	}

	runInstaller := func(t *testing.T, art Artifact, args ...string) install.Result {
		t.Helper()
		ctx2, cancel2 := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel2()
		cmd := exec.CommandContext(ctx2, art.Path, args...)
		var stdout, stderr bytes.Buffer
		cmd.Stdout = &stdout
		cmd.Stderr = &stderr
		err := cmd.Run()
		if err != nil {
			t.Fatalf("installer %v failed: %v\nstdout=%s\nstderr=%s", args, err, stdout.String(), stderr.String())
		}
		var res install.Result
		if jerr := json.Unmarshal(stdout.Bytes(), &res); jerr != nil {
			t.Fatalf("installer stdout is not valid JSON: %v\n%s", jerr, stdout.String())
		}
		return res
	}

	simRoot := filepath.Join(root, "sim root")
	termRes := runInstaller(t, termArt, "--sim-root", simRoot, "--yes", "--json")
	if !termRes.OK || termRes.Edition != "terminal" {
		t.Fatalf("terminal sim install failed: %+v", termRes)
	}
	if _, err := os.Stat(filepath.Join(termRes.BinDir, "ag.exe")); err != nil {
		t.Fatalf("installed ag.exe missing: %v", err)
	}
	if _, err := os.Stat(filepath.Join(termRes.BinDir, "agh.exe")); !os.IsNotExist(err) {
		t.Fatalf("terminal install must not place agh.exe")
	}
	rtGUI := filepath.Join(termRes.Prefix, "runtime", "wezterm-gui.exe")
	if _, err := os.Stat(rtGUI); err != nil {
		t.Fatalf("bundled runtime wezterm-gui.exe must be installed under Prefix/runtime: %v", err)
	}

	// Put a foreign file in BinDir to verify uninstall preserves it.
	foreign := filepath.Join(termRes.BinDir, "user-tool.txt")
	_ = os.WriteFile(foreign, []byte("keep me"), 0o644)

	fullRes := runInstaller(t, fullArt, "--sim-root", simRoot, "--yes", "--json")
	if !fullRes.OK || fullRes.Edition != "full" {
		t.Fatalf("full sim upgrade failed: %+v", fullRes)
	}
	for _, n := range []string{"ag.exe", "agh.exe", "ag-core.exe"} {
		if _, err := os.Stat(filepath.Join(fullRes.BinDir, n)); err != nil {
			t.Fatalf("full install missing %s: %v", n, err)
		}
	}

	// Idempotent reinstall keeps PATH single entry.
	_ = runInstaller(t, fullArt, "--sim-root", simRoot, "--yes", "--json")
	envB, err := os.ReadFile(filepath.Join(simRoot, "env.json"))
	if err != nil {
		t.Fatal(err)
	}
	var envData struct {
		PathEntries []string `json:"path_entries"`
	}
	if err := json.Unmarshal(envB, &envData); err != nil {
		t.Fatal(err)
	}
	count := 0
	for _, e := range envData.PathEntries {
		if strings.EqualFold(filepath.Clean(e), filepath.Clean(fullRes.BinDir)) {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("expected BinDir once in simulated PATH, got %d (%v)", count, envData.PathEntries)
	}

	// Switch back to terminal removes agh/ag-core via manifest and reports them.
	backToTerm := runInstaller(t, termArt, "--sim-root", simRoot, "--yes", "--json")
	joined := strings.Join(backToTerm.RemovedComponents, ",")
	if !strings.Contains(joined, "agh") || !strings.Contains(joined, "ag-core") {
		t.Fatalf("full->terminal switch should report removed_components, got %v", backToTerm.RemovedComponents)
	}
	if _, err := os.Stat(filepath.Join(termRes.BinDir, "agh.exe")); !os.IsNotExist(err) {
		t.Fatalf("agh.exe should be removed on full->terminal switch")
	}

	// Uninstall removes managed files and preserves user files.
	un := runInstaller(t, termArt, "--uninstall", "--sim-root", simRoot, "--yes", "--json")
	if !un.OK {
		t.Fatalf("uninstall failed: %+v", un)
	}
	if _, err := os.Stat(filepath.Join(termRes.BinDir, "ag.exe")); !os.IsNotExist(err) {
		t.Fatalf("managed ag.exe should be removed on uninstall")
	}
	if _, err := os.Stat(rtGUI); !os.IsNotExist(err) {
		t.Fatalf("bundled runtime wezterm-gui.exe should be removed on uninstall")
	}
	if b, err := os.ReadFile(foreign); err != nil || string(b) != "keep me" {
		t.Fatalf("foreign user file must survive uninstall: %v", err)
	}
}

func TestBuildFullWithRealAghFromRoot(t *testing.T) {
	root := t.TempDir()
	agStub := writeStub(t, root, "ag-stub", "stub ag for real agh test\n")
	rtDir, _ := writeStubRuntimeDir(t, runtime.GOOS)
	arts, err := Build(context.Background(), Options{
		AgBinary:   agStub,
		RuntimeDir: rtDir,
		Targets:    []Target{{Edition: "full", GOOS: runtime.GOOS, GOARCH: runtime.GOARCH}},
		DistDir:    filepath.Join(root, "dist"),
		BuildDir:   filepath.Join(root, "build"),
	})
	if err != nil {
		t.Fatalf("Build full with real root agh/ag-core failed: %v", err)
	}
	if len(arts) != 1 {
		t.Fatalf("expected 1 artifact, got %d", len(arts))
	}
	// Inspect the staged agh/ag-core existence and install-manifest roles.
	staging := filepath.Join(root, "build", "staging", "full_"+runtime.GOOS+"_"+runtime.GOARCH)
	for _, n := range []string{"ag", "agh", "ag-core"} {
		if _, err := os.Stat(filepath.Join(staging, exeNameFor(n, runtime.GOOS))); err != nil {
			t.Fatalf("expected %s in staging: %v", n, err)
		}
	}
	if arts[0].Size <= 0 || arts[0].SHA256 == "" {
		t.Fatalf("unexpected artifact metadata: %+v", arts[0])
	}
}
