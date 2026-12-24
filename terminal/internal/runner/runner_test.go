package runner

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"
)

func locateBash(t *testing.T) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		fixed := []string{
			`C:\Program Files\Git\bin\bash.exe`,
			`C:\Program Files (x86)\Git\bin\bash.exe`,
		}
		for _, p := range fixed {
			if st, err := os.Stat(p); err == nil && !st.IsDir() {
				return p
			}
		}
		for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
			if dir == "" {
				continue
			}
			p := filepath.Join(dir, "bash.exe")
			l := strings.ToLower(p)
			if strings.Contains(l, `system32`) || strings.Contains(l, `windowsapps`) {
				continue
			}
			if st, err := os.Stat(p); err == nil && !st.IsDir() {
				return p
			}
		}
		t.Skip("未找到 Git Bash，跳过 Shell 执行测试")
		return ""
	}
	p, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("未找到 bash，跳过 Shell 执行测试")
	}
	return p
}

func TestRunBasicAndExitCode(t *testing.T) {
	bash := locateBash(t)

	res := Run(context.Background(), Request{
		Shell:   bash,
		Command: "printf 'hello 中文\\n'; echo 'stderr行' >&2",
	})
	if !res.Ran || res.ExitCode != 0 || res.TimedOut || res.Cancelled || res.Error != "" {
		t.Fatalf("unexpected basic result: %+v", res)
	}
	if !strings.Contains(res.Output, "hello 中文") || !strings.Contains(res.Output, "stderr行") {
		t.Fatalf("missing stdout/stderr output: %q", res.Output)
	}

	res = Run(context.Background(), Request{Shell: bash, Command: "exit 7"})
	if !res.Ran || res.ExitCode != 7 {
		t.Fatalf("expected exit 7 with Ran=true, got %+v", res)
	}

	// 自动探测 Shell（Shell 为空）
	res = Run(context.Background(), Request{Command: "echo auto"})
	if !res.Ran || res.ExitCode != 0 || !strings.Contains(res.Output, "auto") {
		t.Fatalf("auto shell failed: %+v", res)
	}

	// 非交互 stdin 不阻塞
	res = Run(context.Background(), Request{
		Shell:   bash,
		Command: "if read line; then echo got; else echo eof; fi",
		Timeout: 5 * time.Second,
	})
	if res.ExitCode != 0 || !strings.Contains(res.Output, "eof") {
		t.Fatalf("non-interactive stdin test failed: %+v", res)
	}
}

func TestRunQuotesAndChineseCwd(t *testing.T) {
	bash := locateBash(t)
	dir := filepath.Join(t.TempDir(), "中文 目录")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}

	res := Run(context.Background(), Request{
		Shell:   bash,
		Cwd:     dir,
		Command: "pwd",
	})
	if !res.Ran || res.ExitCode != 0 || !strings.Contains(res.Output, "中文 目录") {
		t.Fatalf("pwd in cwd failed: %+v", res)
	}

	// cd 命令配合引号与中文空格路径，以及带引号参数原样传递
	cmd := `cd "` + filepath.ToSlash(dir) + `" && pwd && printf '%s\n' "a b" '单引号 中文'`
	res = Run(context.Background(), Request{
		Shell:   bash,
		Command: cmd,
	})
	if !res.Ran || res.ExitCode != 0 {
		t.Fatalf("quoted cd failed: %+v", res)
	}
	if !strings.Contains(res.Output, "中文 目录") || !strings.Contains(res.Output, "a b") || !strings.Contains(res.Output, "单引号 中文") {
		t.Fatalf("quoted args mismatch: %q", res.Output)
	}
}

func TestRunRejectsInvalidCommand(t *testing.T) {
	bash := locateBash(t)
	badCmds := []string{
		"",
		"   ",
		"echo a\recho b",
		"echo \x1b[31m",
		"a;b\x00",
		"echo\tfoo",
		"echo\u202eabc",
	}
	for _, c := range badCmds {
		res := Run(context.Background(), Request{Shell: bash, Command: c})
		if res.Ran || res.ExitCode != -1 || res.Error == "" {
			t.Fatalf("expected rejection for %q, got %+v", c, res)
		}
	}

	// 普通分号、管道是合法 shell 语法，不得拒绝
	res := Run(context.Background(), Request{Shell: bash, Command: "echo one; echo two | tr a-z A-Z"})
	if !res.Ran || res.ExitCode != 0 || !strings.Contains(res.Output, "one") || !strings.Contains(res.Output, "TWO") {
		t.Fatalf("semicolon/pipe should be allowed: %+v", res)
	}

	// 不存在的目录或 Shell -> Ran:false
	res = Run(context.Background(), Request{Shell: bash, Cwd: filepath.Join(t.TempDir(), "missing"), Command: "echo hi"})
	if res.Ran || res.ExitCode != -1 || res.Error == "" {
		t.Fatalf("missing cwd should fail before start: %+v", res)
	}
	res = Run(context.Background(), Request{Shell: filepath.Join(t.TempDir(), "no-such-shell.exe"), Command: "echo hi"})
	if res.Ran || res.ExitCode != -1 || res.Error == "" {
		t.Fatalf("bad shell should fail to start: %+v", res)
	}
}

func TestStripEnv(t *testing.T) {
	in := []string{
		"PATH=/usr/bin:/bin",
		"HOME=/home/u",
		"USERPROFILE=C:\\Users\\u",
		"VIRTUAL_ENV=/tmp/venv",
		"MY_VAR=keepme",
		"AG_USER_EXPORT=yes",
		"AIGENTUM_TERMINAL_HOME=/cfg/home",
		"AIGENTUM_TERMINAL_KEY=topsecret",
		"AIGENTUM_TERMINAL_BRIDGE=1",
		"AIGENTUM_TERMINAL_INSTANCE=abc",
		"AIGENTUM_TERMINAL_SESSION=s1",
		"AG_RC=/tmp/rc",
		"BASH_ENV=/tmp/bashenv",
		"ENV=/tmp/env",
		"OPENAI_API_KEY=sk-1234567890abcdef",
		"MY_PROVIDER_KEY=customsecret",
		"PATH=/duplicate/should/stay",
	}
	out := StripEnv(in, "my_provider_key") // 大小写不敏感匹配 extraNames

	joined := strings.Join(out, "\n")
	mustContain := []string{
		"PATH=/usr/bin:/bin",
		"HOME=/home/u",
		"USERPROFILE=C:\\Users\\u",
		"VIRTUAL_ENV=/tmp/venv",
		"MY_VAR=keepme",
		"AG_USER_EXPORT=yes",
		"AIGENTUM_TERMINAL_HOME=/cfg/home",
	}
	for _, s := range mustContain {
		if !strings.Contains(joined, s) {
			t.Fatalf("expected %q preserved, got:\n%s", s, joined)
		}
	}
	mustNotContainKey := map[string]bool{
		"AIGENTUM_TERMINAL_KEY":      true,
		"AIGENTUM_TERMINAL_BRIDGE":   true,
		"AIGENTUM_TERMINAL_INSTANCE": true,
		"AIGENTUM_TERMINAL_SESSION":  true,
		"AG_RC":                      true,
		"BASH_ENV":                   true,
		"ENV":                        true,
		"OPENAI_API_KEY":             true,
		"MY_PROVIDER_KEY":            true,
	}
	mustNotContainVal := []string{"topsecret", "customsecret"}
	for _, kv := range out {
		k := kv[:strings.IndexByte(kv, '=')]
		if mustNotContainKey[strings.ToUpper(k)] {
			t.Fatalf("expected key %q stripped, got:\n%s", k, joined)
		}
		for _, v := range mustNotContainVal {
			if strings.Contains(kv, v) {
				t.Fatalf("expected value %q stripped, got %q", v, kv)
			}
		}
	}
	for _, kv := range out {
		if !strings.Contains(kv, "=") {
			t.Fatalf("entry not KEY=VAL: %q", kv)
		}
	}
}

func TestRunEnvStripping(t *testing.T) {
	bash := locateBash(t)
	env := []string{
		"PATH=" + os.Getenv("PATH"),
		"AG_USER_EXPORT=visible_val",
		"MY_SECRET_TOKEN=should_be_hidden_123",
		"AIGENTUM_TERMINAL_KEY=inner_secret_123",
	}
	res := Run(context.Background(), Request{
		Shell:         bash,
		Env:           env,
		ExtraStripEnv: []string{"MY_SECRET_TOKEN"},
		Command:       `printf '%s|%s|%s' "$AG_USER_EXPORT" "$MY_SECRET_TOKEN" "$AIGENTUM_TERMINAL_KEY"`,
	})
	if !res.Ran || res.ExitCode != 0 {
		t.Fatalf("env command failed: %+v", res)
	}
	if !strings.Contains(res.Output, "visible_val||") || strings.Contains(res.Output, "hidden") || strings.Contains(res.Output, "inner_secret") {
		t.Fatalf("env leakage or loss: %q", res.Output)
	}
}

func TestRunStreamingAndRedaction(t *testing.T) {
	bash := locateBash(t)
	var mu sync.Mutex
	var sb strings.Builder
	res := Run(context.Background(), Request{
		Shell: bash,
		Command: "printf '\\033[32m第一行\\033[0m\\n'; " +
			"printf 'token=abcdef1234567890abcdef\\n'; sleep 0.2; printf '尾部\\n'",
		OnOutput: func(s string) {
			mu.Lock()
			sb.WriteString(s)
			mu.Unlock()
		},
	})
	mu.Lock()
	streamed := sb.String()
	mu.Unlock()
	if !res.Ran || res.ExitCode != 0 {
		t.Fatalf("stream command failed: %+v", res)
	}
	if !strings.Contains(streamed, "第一行") || !strings.Contains(streamed, "红") && !strings.Contains(streamed, "尾部") {
		t.Fatalf("stream missing lines: %q", streamed)
	}
	if strings.Contains(streamed, "\x1b") || strings.Contains(streamed, "abcdef1234567890abcdef") {
		t.Fatalf("stream leaked ansi or secret: %q", streamed)
	}
	if strings.Contains(res.Output, "abcdef1234567890abcdef") || strings.Contains(res.Output, "\x1b") || !strings.Contains(res.Output, "尾部") {
		t.Fatalf("final output sanitization failed: %q", res.Output)
	}
}

func TestRunHugeOutput(t *testing.T) {
	bash := locateBash(t)
	start := time.Now()
	res := Run(context.Background(), Request{
		Shell:         bash,
		Command:       `head -c 5000000 /dev/zero | tr '\0' 'a'`,
		MaxModelBytes: 4096,
		Timeout:       30 * time.Second,
	})
	if !res.Ran || res.ExitCode != 0 {
		t.Fatalf("huge output command failed: %+v", res)
	}
	if time.Since(start) > 20*time.Second {
		t.Fatalf("huge output took too long (possible pipe stall): %v", time.Since(start))
	}
	if !res.Truncated {
		t.Fatalf("expected Truncated=true, got %+v", res)
	}
	if len(res.Output) > 4096 || !utf8.ValidString(res.Output) {
		t.Fatalf("output exceeds limit or invalid utf8: len=%d", len(res.Output))
	}
	if strings.ContainsRune(res.Output, 0) || strings.ContainsRune(res.Output, 0x1b) {
		t.Fatal("output contains NUL or ESC")
	}
	for _, r := range res.Output {
		if r < 0x20 && r != '\n' && r != '\t' {
			t.Fatalf("output contains control char U+%04X", r)
		}
	}
	if !strings.HasPrefix(res.Output, "aaaa") || !strings.HasSuffix(res.Output, "aaaa") {
		t.Fatalf("expected head and tail of a's, got start=%q end=%q", res.Output[:min(20, len(res.Output))], res.Output[max(0, len(res.Output)-20):])
	}
}

func TestRunTimeoutKillsProcessTree(t *testing.T) {
	bash := locateBash(t)
	dir := t.TempDir()
	marker := filepath.Join(dir, "marker_done")

	start := time.Now()
	res := Run(context.Background(), Request{
		Shell:   bash,
		Cwd:     dir,
		Command: `(sleep 1.5; touch marker_done) & sleep 10`,
		Timeout: 400 * time.Millisecond,
	})
	elapsed := time.Since(start)
	if !res.Ran || !res.TimedOut || res.Cancelled {
		t.Fatalf("expected timeout kill, got %+v", res)
	}
	if elapsed > 8*time.Second {
		t.Fatalf("timeout kill took too long: %v", elapsed)
	}

	// 等待超过孙进程原本 touch marker 的时间，确认孙进程已被整树杀死
	time.Sleep(2200 * time.Millisecond)
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("grandchild survived timeout kill and touched marker (err=%v)", err)
	}
}

func TestRunContextCancelAndDeadline(t *testing.T) {
	bash := locateBash(t)

	ctx, cancel := context.WithCancel(context.Background())
	timer := time.AfterFunc(250*time.Millisecond, cancel)
	res := Run(ctx, Request{Shell: bash, Command: "sleep 10", Timeout: 10 * time.Second})
	timer.Stop()
	cancel()
	if !res.Ran || !res.Cancelled || res.TimedOut {
		t.Fatalf("expected Cancelled=true, got %+v", res)
	}

	ctx2, cancel2 := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel2()
	res2 := Run(ctx2, Request{Shell: bash, Command: "sleep 10", Timeout: 10 * time.Second})
	if !res2.Ran || !res2.TimedOut || res2.Cancelled {
		t.Fatalf("expected ctx deadline -> TimedOut=true, Cancelled=false, got %+v", res2)
	}
}
