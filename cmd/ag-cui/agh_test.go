package main

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// TestAghFromProject exercises the two release binaries without a real model or
// a user's configuration. The skill is only discoverable from the caller's cwd.
func TestAghFromProject(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the release entry points")
	}
	home := t.TempDir()
	bin := filepath.Join(home, "bin")
	project := filepath.Join(home, "项目 with spaces")
	ext := ""
	if runtime.GOOS == "windows" {
		ext = ".exe"
	}
	for name, pkg := range map[string]string{"agh": ".", "ag-core": "../ag-core"} {
		build := exec.Command("go", "build", "-o", filepath.Join(bin, name+ext), pkg)
		if out, err := build.CombinedOutput(); err != nil {
			t.Fatalf("build %s: %v\n%s", name, err, out)
		}
	}
	for path, contents := range map[string]string{
		filepath.Join(home, ".config", "aigentum", "config.json"):             `{"models":{"primary":"agh-test"},"api":{"endpoint":"http://127.0.0.1:1","api_key":"test-only"}}`,
		filepath.Join(project, ".aigentum", "skills", "cwd-test", "SKILL.md"): "---\nname: cwd-test\ndescription: Local fixture\n---\n",
	} {
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(contents), 0600); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("USERPROFILE", home)
	t.Setenv("HOME", home)
	t.Setenv("TEMP", home)
	t.Setenv("TMP", home)
	t.Setenv("TMPDIR", home)
	t.Setenv("AIGENTUM_CUI_DEBUG", "0")
	t.Setenv("AIGENTUM_STATUS_FILE", "")
	t.Setenv("AIGENTUM_TRUST_PROJECT_CONFIG", "0")

	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "agh")
	cmd.Dir = project
	cmd.Stderr = os.Stderr
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	ready, found := false, false
	scanner := bufio.NewScanner(out)
	for scanner.Scan() {
		line := scanner.Text()
		switch {
		case !ready && strings.Contains(line, "model=agh-test"):
			ready = true
			fmt.Fprintln(in, "/skills")
		case ready && !found && strings.Contains(line, "cwd-test"):
			found = true
			fmt.Fprintln(in, "/bye")
		}
	}
	if err := cmd.Wait(); err != nil {
		t.Fatalf("agh exited with %v (ready=%t, found=%t)", err, ready, found)
	}
	if !found || scanner.Err() != nil {
		t.Fatalf("expected project skill via /skills, got ready=%t, found=%t, read error=%v", ready, found, scanner.Err())
	}
}
