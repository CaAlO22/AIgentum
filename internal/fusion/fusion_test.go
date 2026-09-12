package fusion

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"aigentum/internal/config"
	"aigentum/internal/protocol"
)

func gitAvailable() bool {
	_, err := exec.LookPath("git")
	return err == nil
}

func initRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	run := func(args ...string) {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=test", "GIT_AUTHOR_EMAIL=test@test",
			"GIT_COMMITTER_NAME=test", "GIT_COMMITTER_EMAIL=test@test")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	run("init", "-q")
	run("config", "user.email", "test@test")
	run("config", "user.name", "test")
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("# test\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run("add", "-A")
	run("commit", "-q", "-m", "init")
	return dir
}

func TestIsExistingGitRepo(t *testing.T) {
	if !gitAvailable() {
		t.Skip("git not installed")
	}
	// 空目录：不是 git 仓库
	if IsExistingGitRepo(t.TempDir()) {
		t.Fatal("empty dir should not be a git repo")
	}
	// init 但无 commit：仍不算"已存在项目"
	dir := t.TempDir()
	cmd := exec.Command("git", "init", "-q")
	cmd.Dir = dir
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	if IsExistingGitRepo(dir) {
		t.Fatal("repo without commits must not count as existing project")
	}
	// 完整仓库
	if !IsExistingGitRepo(initRepo(t)) {
		t.Fatal("initialized repo with commit should be detected")
	}
}

// chdirTemp 切换到 dir 并在测试结束后切回（Windows 上进程 cwd 所在目录无法被 TempDir 清理）。
func chdirTemp(t *testing.T, dir string) {
	t.Helper()
	orig, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(orig) })
}

// 硬拦截（spec 5.2）：非 git 仓库调用 fusion 必须被拒绝，且错误文本符合规范。
func TestRunFusionHardConstraint(t *testing.T) {
	if !gitAvailable() {
		t.Skip("git not installed")
	}
	dir := t.TempDir()
	chdirTemp(t, dir)
	r := NewRunner(&config.Config{Fusion: config.Fusion{TimeoutSeconds: 10, WorktreeBase: ".ai"}}, nil, nil)
	_, err := r.RunFusion(t.Context(), "mission", []string{"m1"})
	if err == nil {
		t.Fatal("expected hard-constraint rejection")
	}
	if !strings.Contains(err.Error(), "strictly forbidden for creating projects from scratch") {
		t.Fatalf("error text mismatch spec: %v", err)
	}
	if !strings.Contains(err.Error(), "Please use standard generation or 'subagent' instead.") {
		t.Fatalf("error must instruct alternatives: %v", err)
	}
}

// spec 8.3：主工作树脏时不允许创建 worktree。
func TestRunFusionRejectsDirtyTree(t *testing.T) {
	if !gitAvailable() {
		t.Skip("git not installed")
	}
	dir := initRepo(t)
	chdirTemp(t, dir)
	if err := os.WriteFile(filepath.Join(dir, "dirty.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	r := NewRunner(&config.Config{Fusion: config.Fusion{TimeoutSeconds: 10, WorktreeBase: ".ai"}}, nil, nil)
	_, err := r.RunFusion(t.Context(), "mission", []string{"m1"})
	if err == nil || !strings.Contains(err.Error(), "uncommitted changes") {
		t.Fatalf("expected dirty-tree rejection, got: %v", err)
	}
}

func TestSanitizeName(t *testing.T) {
	cases := map[string]string{
		"deepseek-v4-flash": "deepseek-v4-flash",
		"mimo/v2.5":         "mimo-v2.5",
		"a b:c":             "a-b-c",
	}
	for in, want := range cases {
		if got := sanitizeName(in); got != want {
			t.Fatalf("sanitizeName(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestSessionMaterials(t *testing.T) {
	s := &Session{ID: "abcd1234", BaseBranch: "main"}
	s.Reports = []AgentReport{
		{Model: "m1", Branch: "agentum/abcd1234-m1", Success: true,
			Head: "abc1234", Commits: 2, Report: "## Findings\nbug in line 3",
			Diff: "diff --git a/x b/x\n+fixed", FinalSay: "done", Transcript: "[tool] shell"},
		{Model: "m2", Branch: "agentum/abcd1234-m2", Success: false, Err: "timeout"},
	}
	mat := s.Materials()
	for _, want := range []string{
		"FUSION SESSION abcd1234", "base branch: main",
		"[1] Agent: m1", "SUCCESS", "AGENTUM_REPORT.md", "## Findings", "GIT DIFF main...agentum/abcd1234-m1",
		"[2] Agent: m2", "FAILED: timeout",
	} {
		if !strings.Contains(mat, want) {
			t.Fatalf("materials missing %q:\n%s", want, mat)
		}
	}
}

func TestExecuteVerdictReject(t *testing.T) {
	s := &Session{ID: "x", Root: t.TempDir(), BaseBranch: "main",
		Worktrees: []WorktreeRef{{Model: "m1", Path: filepath.Join(t.TempDir(), "wt"), Branch: "agentum/x-m1"}}}
	r := NewRunner(&config.Config{}, func(protocol.Message) {}, nil)

	out, err := r.ExecuteVerdict(Verdict{Verdict: "reject", Reason: "bad"}, s)
	if err != nil {
		t.Fatalf("reject should succeed: %v", err)
	}
	if !strings.Contains(out, "REJECTED") || !strings.Contains(out, "cleaned up") {
		t.Fatalf("unexpected outcome: %s", out)
	}
	if !s.cleaned {
		t.Fatal("cleanup must run")
	}

	if _, err := r.ExecuteVerdict(Verdict{Verdict: "bogus"}, s); err == nil {
		t.Fatal("unknown verdict must error")
	}
	if _, err := r.ExecuteVerdict(Verdict{Verdict: "adopt", Model: "ghost"}, s); err == nil {
		t.Fatal("adopt of unknown model must error")
	}
}

func TestDefaultWhitelistCoversEssentials(t *testing.T) {
	has := map[string]bool{}
	for _, c := range defaultShellWhitelist {
		has[c] = true
	}
	for _, essential := range []string{"git", "go", "python", "node", "npm", "cargo", "make"} {
		if !has[essential] {
			t.Fatalf("whitelist missing %s", essential)
		}
	}
}
