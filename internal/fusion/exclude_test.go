package fusion

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// H4：Fusion 把 worktree 建在 <root>/.ai/ 下。若不把该目录排除出 git 跟踪，
// 首次 Fusion 之后主工作树就是"脏"的，而 RunFusion 要求工作树干净，
// 会导致此后每次 fusion_subagent 都被拒绝。
func TestEnsureExcludedKeepsWorkTreeClean(t *testing.T) {
	if !gitAvailable() {
		t.Skip("git not installed")
	}
	root := initRepo(t)

	if err := EnsureExcluded(root, ".ai"); err != nil {
		t.Fatalf("EnsureExcluded: %v", err)
	}

	// 模拟 Fusion 的现场：worktree 目录 + scope 配置文件
	if err := os.MkdirAll(filepath.Join(root, ".ai", "wt-model"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".ai", "scope-model.json"), []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}

	if !IsWorkTreeClean(root) {
		out, _ := git(root, "status", "--porcelain")
		t.Fatalf("worktree should stay clean after EnsureExcluded, status:\n%s", out)
	}

	// 幂等：重复调用不应写入重复条目
	if err := EnsureExcluded(root, ".ai"); err != nil {
		t.Fatalf("EnsureExcluded (second call): %v", err)
	}
	data, err := os.ReadFile(filepath.Join(root, ".git", "info", "exclude"))
	if err != nil {
		t.Fatalf("read info/exclude: %v", err)
	}
	if n := strings.Count(string(data), ".ai/"); n != 1 {
		t.Fatalf("exclude entry should appear exactly once, got %d:\n%s", n, data)
	}

	// 用的是 info/exclude 而非 .gitignore：不应污染用户的项目文件
	if _, err := os.Stat(filepath.Join(root, ".gitignore")); err == nil {
		t.Fatal("EnsureExcluded must not create or modify .gitignore")
	}
}
