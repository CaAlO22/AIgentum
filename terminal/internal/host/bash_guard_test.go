package host

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestGitBashUTF8Editing(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Git for Windows")
	}
	sh := DetectShell("", "")
	if !sh.Found || sh.Kind != "bash" {
		t.Skip("Git Bash unavailable")
	}
	adapter, err := filepath.Abs("../../assets/shell/ag.bash")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, all, ctype, want string }{
		{"desktop", "", "", "|C.UTF-8"},
		{"C", "C", "", "C.UTF-8|"},
		{"utf8", "", "zh_CN.UTF-8", "|zh_CN.UTF-8"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			script := `bind 'set byte-oriented on'
source "$1"
# The prompt hook temporarily switches LC_ALL to C for byte-wise base64.
__ag_b64 123
line='：中文，'
[[ ${#line} == 4 && ${line:0:1} == '：' && ${line:1} == '中文，' ]] || exit 1
[[ $(bind -v) == *'set byte-oriented off'* ]] || exit 2
printf '%s|%s' "$LC_ALL" "$LC_CTYPE"`
			cmd := exec.Command(sh.Path, "--noprofile", "--norc", "-i", "-c", script, "bash", bashPath(adapter))
			cmd.Dir = home
			cmd.Env = buildChildEnv(nil, map[string]string{
				"HOME": home, "HISTFILE": "/dev/null", "INPUTRC": "/dev/null",
				"LANG": "", "LC_ALL": tc.all, "LC_CTYPE": tc.ctype,
				"__AG_BASH_LOADED": "", "AIGENTUM_BRIDGE_DIR": "",
			})
			var stderr bytes.Buffer
			cmd.Stderr = &stderr
			out, err := cmd.Output()
			if err != nil || string(out) != tc.want {
				t.Fatalf("locale %q, want %q: %v\n%s", out, tc.want, err, stderr.String())
			}
		})
	}
}

func TestBashFullwidthSafetyNetBlocksExecution(t *testing.T) {
	sh := DetectShell("", "")
	if !sh.Found || sh.Kind != "bash" {
		t.Skipf("bash not available: %+v", sh)
	}
	termDir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	termDir = filepath.Dir(filepath.Dir(termDir))
	assetsDir := filepath.Join(termDir, "assets")
	root := t.TempDir()
	home := filepath.Join(root, "home")
	if err := os.MkdirAll(home, 0700); err != nil {
		t.Fatal(err)
	}
	badFile := filepath.Join(root, "BAD_EXECUTED")
	badMsys := toBashPath(badFile)

	script := strings.Join([]string{
		"export PS1='PGUARD>'",
		"export AIGENTUM_ASSETS_DIR=" + shQuote(bashPath(assetsDir)),
		"export AIGENTUM_BRIDGE_DIR=" + shQuote(bashPath(root)),
		"export AIGENTUM_AG_BIN=/nonexistent-ag-bin",
		"source " + shQuote(bashPath(filepath.Join(assetsDir, "shell", "ag.bash"))),
		`bind '"\e[99~": accept-line'`,
		"：touch " + badMsys + "\x1b[99~",
		"echo AFTER_NET_" + "OK",
		"exit",
		"",
	}, "\n")

	cmd := exec.Command(sh.Path, "--noprofile", "--norc", "-i")
	cmd.Dir = root
	cmd.Env = append(os.Environ(), "HOME="+home, "HISTFILE=/dev/null", "PS1=PGUARD>")
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	cmd.Stdin = strings.NewReader(script)

	done := make(chan error, 1)
	go func() { done <- cmd.Run() }()
	select {
	case err := <-done:
		_ = err
	case <-time.After(20 * time.Second):
		_ = cmd.Process.Kill()
		t.Fatalf("interactive bash timed out:\n%s", out.String())
	}

	if _, err := os.Stat(badFile); err == nil {
		t.Fatalf("fullwidth command line must never be executed by shell:\n%s", out.String())
	}
	if !strings.Contains(out.String(), "AFTER_NET_OK") {
		t.Fatalf("shell did not continue after safety net:\n%s", out.String())
	}
}

func bashPath(p string) string {
	p = filepath.ToSlash(p)
	if len(p) >= 2 && p[1] == ':' {
		return "/" + strings.ToLower(p[:1]) + p[2:]
	}
	return p
}

func toBashPath(p string) string { return shQuote(bashPath(p)) }

func shQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func TestBashPromptStateSurvivesFunctraceAndUserPROMPT_COMMAND(t *testing.T) {
	sh := DetectShell("", "")
	if !sh.Found || sh.Kind != "bash" {
		t.Skipf("bash not available: %+v", sh)
	}
	termDir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	termDir = filepath.Dir(filepath.Dir(termDir))
	assetsDir := filepath.Join(termDir, "assets")
	root := t.TempDir()
	home := filepath.Join(root, "home")
	if err := os.MkdirAll(home, 0700); err != nil {
		t.Fatal(err)
	}
	resFile := filepath.Join(root, "state_result.txt")

	script := strings.Join([]string{
		"export PS1='PGSTATE>'",
		"export AIGENTUM_ASSETS_DIR=" + shQuote(bashPath(assetsDir)),
		"export AIGENTUM_BRIDGE_DIR=" + shQuote(bashPath(root)),
		"export AIGENTUM_AG_BIN=/nonexistent-ag-bin",
		"PROMPT_COMMAND='echo USER_PC_MARK_OK'",
		"source " + shQuote(bashPath(filepath.Join(assetsDir, "shell", "ag.bash"))),
		"my_user_fn() { local inner_var=1; printf '%s\\n' \"$inner_var\" >/dev/null; }",
		"__ag_test_dump_res() { printf '%s|%s|%s\\n' \"$__AG_AT_PS1\" \"$__AG_CONTINUATION\" \"$__AG_SEQ\" > " + shQuote(bashPath(resFile)) + "; }",
		"__ag_prompt_wrap",
		"my_user_fn",
		"__ag_prompt_wrap",
		"__ag_test_dump_res",
		"exit",
		"",
	}, "\n")

	cmd := exec.Command(sh.Path, "--noprofile", "--norc", "-i")
	cmd.Dir = root
	cmd.Env = append(os.Environ(), "HOME="+home, "HISTFILE=/dev/null", "PS1=PGSTATE>")
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	cmd.Stdin = strings.NewReader(script)

	done := make(chan error, 1)
	go func() { done <- cmd.Run() }()
	select {
	case <-done:
	case <-time.After(20 * time.Second):
		_ = cmd.Process.Kill()
		t.Fatalf("interactive bash timed out:\n%s", out.String())
	}

	outStr := out.String()
	if !strings.Contains(outStr, "USER_PC_MARK_OK") {
		t.Fatalf("user PROMPT_COMMAND was not preserved:\n%s", outStr)
	}
	rb, err := os.ReadFile(resFile)
	if err != nil {
		t.Fatalf("read state result failed: %v\n%s", err, outStr)
	}
	gotState := strings.TrimSpace(string(rb))
	// AT restored to 1 at prompt; SEQ advanced by exactly one (not internal function commands).
	// CONT is readline's current input state and is 1 while the dump command line itself is being accepted.
	parts := strings.Split(gotState, "|")
	if len(parts) != 3 || parts[0] != "1" || parts[2] != "1" {
		t.Fatalf("prompt/exec state sequence wrong (want AT=1 SEQ=1): got %q\n%s", gotState, outStr)
	}
	lastFiles, _ := filepath.Glob(filepath.Join(root, "last_*.json"))
	if len(lastFiles) == 0 {
		t.Fatalf("no last_*.json written:\n%s", outStr)
	}
	lb, _ := os.ReadFile(lastFiles[0])
	if !strings.Contains(string(lb), `"command":"my_user_fn"`) || !strings.Contains(string(lb), `"seq":1`) {
		t.Fatalf("last_ record polluted by function internals: %s", string(lb))
	}
}
