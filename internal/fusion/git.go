// fusion 包的 git 封装：仓库检测、worktree 增删、分支管理、merge 与 diff。
package fusion

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// git 在指定目录执行 git 命令，返回 trimmed stdout。
func git(dir string, args ...string) (string, error) {
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		return "", fmt.Errorf("git %s: %s", strings.Join(args, " "), msg)
	}
	return strings.TrimSpace(stdout.String()), nil
}

// EnsureExcluded 把 rel 加入仓库的 .git/info/exclude，使其不被 git 跟踪。
//
// 用 info/exclude 而不是 .gitignore：前者是仓库本地的、不进版本历史，
// 不会污染用户的项目文件，也不会被误提交。
//
// 必要性：Fusion 把 worktree 建在 <root>/.ai/ 下。若不忽略该目录，
// 首次 Fusion 之后主工作树就会变成"脏"的，而 RunFusion 要求工作树干净，
// 导致此后每一次 fusion_subagent 都被拒绝。
func EnsureExcluded(dir, rel string) error {
	path, err := git(dir, "rev-parse", "--git-path", "info/exclude")
	if err != nil {
		return fmt.Errorf("resolve info/exclude: %w", err)
	}
	if !filepath.IsAbs(path) {
		path = filepath.Join(dir, path)
	}
	line := strings.Trim(filepath.ToSlash(rel), "/") + "/"

	existing, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("read %s: %w", path, err)
	}
	for _, l := range strings.Split(string(existing), "\n") {
		if strings.TrimSpace(l) == line {
			return nil // 已存在，无需重复写入
		}
	}

	var b strings.Builder
	if len(existing) > 0 {
		b.Write(existing)
		if !strings.HasSuffix(string(existing), "\n") {
			b.WriteString("\n")
		}
	}
	b.WriteString("# AIgentum: fusion worktree directory (added automatically)\n")
	b.WriteString(line + "\n")

	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("create %s: %w", filepath.Dir(path), err)
	}
	if err := os.WriteFile(path, []byte(b.String()), 0o644); err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	return nil
}

// IsExistingGitRepo 检查 dir 是否为已存在的 Git 仓库（存在 .git 且有 commit 历史）。
// 这是 spec 5.2 硬拦截的判定依据。
func IsExistingGitRepo(dir string) bool {
	out, err := git(dir, "rev-parse", "--is-inside-work-tree")
	if err != nil || strings.TrimSpace(out) != "true" {
		return false
	}
	// 必须有 commit 历史（HEAD 可解析）
	if _, err := git(dir, "rev-parse", "HEAD"); err != nil {
		return false
	}
	return true
}

// IsWorkTreeClean 工作树是否干净（无未提交改动）。
func IsWorkTreeClean(dir string) bool {
	out, err := git(dir, "status", "--porcelain")
	if err != nil {
		return false
	}
	return out == ""
}

// CurrentBranch 返回当前分支名。
func CurrentBranch(dir string) (string, error) {
	return git(dir, "rev-parse", "--abbrev-ref", "HEAD")
}

// WorktreeAdd 创建 worktree 并关联新分支：git worktree add <path> -b <branch>。
func WorktreeAdd(dir, path, branch string) error {
	_, err := git(dir, "worktree", "add", path, "-b", branch)
	return err
}

// WorktreeRemove 删除 worktree（force 以容忍未提交改动）。
func WorktreeRemove(dir, path string) error {
	_, err := git(dir, "worktree", "remove", "--force", path)
	return err
}

// BranchDelete 强制删除分支。
func BranchDelete(dir, branch string) error {
	_, err := git(dir, "branch", "-D", branch)
	return err
}

// MergeBranch 将 branch 合并进当前分支（--no-ff 保留合并节点）。
func MergeBranch(dir, branch string) (string, error) {
	out, err := git(dir, "merge", "--no-ff", branch, "-m", "agentum: adopt solution from "+branch)
	if err != nil {
		// 合并冲突时中止，保持现场可恢复
		_, _ = git(dir, "merge", "--abort")
		return "", fmt.Errorf("merge %s failed (aborted): %v\n%s", branch, err, out)
	}
	return out, nil
}

// DiffBranch 返回 branch 相对 base 的完整 diff。
func DiffBranch(dir, base, branch string) (string, error) {
	out, err := git(dir, "diff", base+"..."+branch)
	if err != nil {
		return "", err
	}
	if out == "" {
		return "(no textual changes)", nil
	}
	return out, nil
}

// HeadCommit 返回分支头 commit 短哈希。
func HeadCommit(dir, branch string) string {
	out, err := git(dir, "rev-parse", "--short", branch)
	if err != nil {
		return "?"
	}
	return out
}

// CommitCount 统计 branch 相对 base 的新增 commit 数。
func CommitCount(dir, base, branch string) int {
	out, err := git(dir, "rev-list", "--count", base+".."+branch)
	if err != nil {
		return 0
	}
	n := 0
	fmt.Sscanf(out, "%d", &n)
	return n
}
