package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"aigentum/terminal/internal/install"
)

func testPayloadForCLI(t *testing.T) ([]byte, []byte) {
	t.Helper()
	// Reuse the embedded placeholder zip (contains ag.exe) with a matching custom bundle.
	var bundle install.Bundle
	if err := json.Unmarshal(embeddedBundle, &bundle); err != nil {
		t.Fatalf("parse embedded bundle: %v", err)
	}
	if bundle.SHA256 != install.SHA256Hex(embeddedPayload) {
		t.Fatalf("embedded bundle sha256 mismatch: bundle=%s actual=%s", bundle.SHA256, install.SHA256Hex(embeddedPayload))
	}
	if _, err := install.ValidatePayload(embeddedPayload, install.ValidateOptions{}); err != nil {
		t.Fatalf("embedded payload invalid: %v", err)
	}
	bundle.Edition = "terminal"
	bundle.Version = "0.9.1-test"
	bj, err := json.Marshal(bundle)
	if err != nil {
		t.Fatal(err)
	}
	return embeddedPayload, bj
}

func TestVersionFlag(t *testing.T) {
	payload, bj := testPayloadForCLI(t)
	var out, errBuf bytes.Buffer
	code := run([]string{"--version"}, strings.NewReader(""), &out, &errBuf, payload, bj)
	if code != 0 {
		t.Fatalf("code=%d stderr=%s", code, errBuf.String())
	}
	if got := strings.TrimSpace(out.String()); got != "0.9.1-test" {
		t.Fatalf("version output=%q", got)
	}
}

func TestInstallJSONAndUninstallConfirmation(t *testing.T) {
	payload, bj := testPayloadForCLI(t)
	base := t.TempDir()
	simRoot := filepath.Join(base, "sim env")
	binDir := filepath.Join(base, "中文 bin 目录")

	// Install with --json: stdout must be pure JSON, logs on stderr.
	var out, errBuf bytes.Buffer
	code := run([]string{"--json", "--sim-root", simRoot, "--bin-dir", binDir}, strings.NewReader(""), &out, &errBuf, payload, bj)
	if code != 0 {
		t.Fatalf("install exit=%d stderr=%s stdout=%s", code, errBuf.String(), out.String())
	}
	var res install.Result
	if err := json.Unmarshal(out.Bytes(), &res); err != nil {
		t.Fatalf("stdout is not pure JSON: %v\n%s", err, out.String())
	}
	if !res.OK || res.AppEntry == "" || len(res.Files) == 0 || res.Commands[0] != "ag" {
		t.Fatalf("unexpected install result: %+v", res)
	}
	if errBuf.Len() == 0 {
		t.Fatal("expected human-readable logs on stderr")
	}
	if !json.Valid(out.Bytes()) {
		t.Fatalf("json.Valid failed for: %s", out.String())
	}

	// Uninstall without --yes and with non-y stdin -> non-zero, files kept.
	for _, input := range []string{"n\n", "", "no\n"} {
		out.Reset()
		errBuf.Reset()
		code = run([]string{"--uninstall", "--json", "--sim-root", simRoot, "--bin-dir", binDir}, strings.NewReader(input), &out, &errBuf, payload, bj)
		if code == 0 {
			t.Fatalf("uninstall without --yes and input %q must return non-zero", input)
		}
		var ures install.Result
		if err := json.Unmarshal(out.Bytes(), &ures); err != nil || ures.OK {
			t.Fatalf("expected JSON cancellation result, got err=%v body=%s", err, out.String())
		}
		agExe := filepath.Join(binDir, "ag.exe")
		if _, err := os.Stat(agExe); err != nil {
			t.Fatalf("ag.exe should still exist after cancelled uninstall: %v", err)
		}
	}

	// Uninstall without --yes but stdin y -> succeeds.
	out.Reset()
	errBuf.Reset()
	code = run([]string{"--uninstall", "--json", "--sim-root", simRoot, "--bin-dir", binDir}, strings.NewReader("y\n"), &out, &errBuf, payload, bj)
	if code != 0 {
		t.Fatalf("uninstall with y failed: code=%d stderr=%s", code, errBuf.String())
	}
	var ures install.Result
	if err := json.Unmarshal(out.Bytes(), &ures); err != nil || !ures.OK {
		t.Fatalf("uninstall JSON bad: %s (%v)", out.String(), err)
	}
	if _, err := os.Stat(filepath.Join(binDir, "ag.exe")); !os.IsNotExist(err) {
		t.Fatal("managed ag.exe should be removed after confirmed uninstall")
	}

	// Uninstall --yes with EOF stdin -> succeeds without prompting.
	_ = run([]string{"--json", "--sim-root", simRoot, "--bin-dir", binDir}, strings.NewReader(""), &out, &errBuf, payload, bj)
	out.Reset()
	errBuf.Reset()
	code = run([]string{"--uninstall", "--yes", "--json", "--sim-root", simRoot, "--bin-dir", binDir}, strings.NewReader(""), &out, &errBuf, payload, bj)
	if code != 0 {
		t.Fatalf("uninstall --yes failed: %d stderr=%s", code, errBuf.String())
	}
}

func TestForeignConflictJSONOutput(t *testing.T) {
	payload, bj := testPayloadForCLI(t)
	base := t.TempDir()
	simRoot := filepath.Join(base, "sim")
	binDir := filepath.Join(base, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	foreign := filepath.Join(binDir, "ag.exe")
	if err := os.WriteFile(foreign, []byte("DO NOT TOUCH"), 0o755); err != nil {
		t.Fatal(err)
	}

	var out, errBuf bytes.Buffer
	code := run([]string{"--json", "--sim-root", simRoot, "--bin-dir", binDir}, strings.NewReader(""), &out, &errBuf, payload, bj)
	if code == 0 {
		t.Fatal("expected non-zero exit code on conflict")
	}
	var res install.Result
	if err := json.Unmarshal(out.Bytes(), &res); err != nil {
		t.Fatalf("json parse: %v (%s)", err, out.String())
	}
	if res.OK || len(res.Conflicts) == 0 || !strings.Contains(res.Error, foreign) {
		t.Fatalf("bad conflict JSON: %+v", res)
	}
	if b, _ := os.ReadFile(foreign); string(b) != "DO NOT TOUCH" {
		t.Fatal("foreign file modified")
	}
}

func TestUninstallSubcommandAlias(t *testing.T) {
	payload, bj := testPayloadForCLI(t)
	simRoot := filepath.Join(t.TempDir(), "sim")
	var out, errBuf bytes.Buffer
	if code := run([]string{"--sim-root", simRoot}, strings.NewReader(""), &out, &errBuf, payload, bj); code != 0 {
		t.Fatalf("install failed: %s", errBuf.String())
	}
	out.Reset()
	errBuf.Reset()
	if code := run([]string{"uninstall", "--yes", "--sim-root", simRoot, "--json"}, strings.NewReader(""), &out, &errBuf, payload, bj); code != 0 {
		t.Fatalf("uninstall subcommand failed: %s", errBuf.String())
	}
}
