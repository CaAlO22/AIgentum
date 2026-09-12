// Package fusion 实现 Fusion 编排引擎：多模型并行竞争工作流。
// 负责 git worktree 生命周期、Scope 配置下发、子代理并行执行、
// 材料汇总、主代理裁决执行，以及 spec 5.2 的硬拦截。
package fusion

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"aigentum/internal/config"
	"aigentum/internal/protocol"
)

// Runner Fusion 编排器。
type Runner struct {
	Cfg  *config.Config
	Emit func(protocol.Message) // 向主前端转发状态
	Log  *log.Logger
}

// NewRunner 创建编排器。
func NewRunner(cfg *config.Config, emit func(protocol.Message), logger *log.Logger) *Runner {
	if logger == nil {
		logger = log.New(os.Stderr, "[fusion] ", log.LstdFlags)
	}
	if emit == nil {
		emit = func(protocol.Message) {}
	}
	return &Runner{Cfg: cfg, Emit: emit, Log: logger}
}

// Verdict 主代理的结构化裁决。
type Verdict struct {
	Verdict string `json:"verdict"` // adopt | redo | reject
	Model   string `json:"model"`   // adopt 时必填
	Reason  string `json:"reason"`
}

// AgentReport 单个子代理的完整产出材料。
type AgentReport struct {
	Model      string
	Worktree   string
	Branch     string
	Success    bool
	Err        string
	Report     string // AGENTUM_REPORT.md
	Diff       string // base...branch
	Head       string
	Commits    int
	FinalSay   string // 最后一条助手消息
	Transcript string // 工具活动摘要
}

// WorktreeRef 记录一个已创建的临时 worktree。
type WorktreeRef struct {
	Model  string
	Path   string
	Branch string
}

// Session 一次 Fusion 会话。
type Session struct {
	ID         string
	Root       string // 主仓库根
	BaseBranch string
	Models     []string
	Worktrees  []WorktreeRef
	Reports    []AgentReport
	ScopeFiles []string
	cleaned    bool
}

// defaultShellWhitelist 子代理沙箱的默认命令白名单。
var defaultShellWhitelist = []string{
	// 版本控制
	"git",
	// 构建/运行时/包管理
	"go", "python", "python3", "pip", "pip3", "node", "npm", "npx", "yarn", "pnpm",
	"cargo", "rustc", "make", "cmake", "gcc", "g++", "clang", "clang++",
	"dotnet", "java", "javac", "mvn", "gradle", "deno", "bun", "tsc", "tsx",
	// 测试
	"pytest", "jest", "vitest",
	// 检查与常用文件操作
	"ls", "dir", "cat", "type", "echo", "grep", "findstr", "find", "rg", "sed", "awk",
	"diff", "wc", "head", "tail", "mkdir", "touch", "cp", "copy", "mv", "move",
	"rm", "del", "chmod", "curl", "tar", "zip", "unzip", "where", "which",
}

// sanitizeName 将模型名转为可安全用于路径/分支的字符串。
var unsafeNameChars = regexp.MustCompile(`[^A-Za-z0-9._-]+`)

func sanitizeName(s string) string {
	s = unsafeNameChars.ReplaceAllString(s, "-")
	return strings.Trim(s, "-")
}

func randomID(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return fmt.Sprintf("%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(b)
}

// ErrFromScratch 是 spec 5.2 规定的硬拦截错误（引擎层会加 "ERROR: " 前缀）。
const ErrFromScratch = "fusion_subagent is strictly forbidden for creating projects from scratch. " +
	"It is only allowed for debugging and modifying existing projects. " +
	"Please use standard generation or 'subagent' instead."

// RunSubagent 单模型委托（spec 5.1）：在主工作目录运行，无 worktree。
func (r *Runner) RunSubagent(ctx context.Context, mission, model string) (string, error) {
	cwd, err := os.Getwd()
	if err != nil {
		return "", err
	}
	sp, err := LaunchSubCore(ctx, model, cwd, SubModeSingle, "")
	if err != nil {
		return "", err
	}
	defer sp.Stop()

	if err := sp.SendMission(mission); err != nil {
		return "", fmt.Errorf("send mission: %w", err)
	}
	timeout := time.Duration(r.Cfg.Fusion.TimeoutSeconds) * time.Second
	final, err := sp.Stream(ctx, timeout, r.Log, func(m protocol.Message) {
		if m.Type == protocol.TypeToolCall {
			r.Emit(protocol.Message{Type: protocol.TypeStatus,
				Content: fmt.Sprintf("subagent[%s]: %s %s", model, m.Name, truncateFor(m.Arguments, 80))})
		}
	})
	if final == "" {
		if err != nil {
			return "", err
		}
		return "(sub-agent finished without a final summary)", nil
	}
	if err != nil {
		return final + "\n\n[WARNING] sub-agent ended abnormally: " + err.Error(), nil
	}
	return final, nil
}

// SubMode 子代理运行模式（透传给子进程环境变量）。
type SubMode string

const (
	SubModeSingle SubMode = "single"
	SubModeFusion SubMode = "fusion"
)

// RunFusion 多模型并行竞争工作流（spec 第六节）。
func (r *Runner) RunFusion(ctx context.Context, mission string, models []string) (*Session, error) {
	root, err := os.Getwd()
	if err != nil {
		return nil, err
	}

	// ---- 硬拦截（spec 5.2）：必须是已存在的 Git 仓库 ----
	if !IsExistingGitRepo(root) {
		return nil, fmt.Errorf("%s", ErrFromScratch)
	}
	// ---- spec 8.3：主工作树必须干净 ----
	if !IsWorkTreeClean(root) {
		return nil, fmt.Errorf(
			"main worktree has uncommitted changes. Commit or stash them before using fusion_subagent " +
				"(worktrees branch from HEAD and would silently miss dirty files)")
	}

	baseBranch, err := CurrentBranch(root)
	if err != nil {
		return nil, fmt.Errorf("resolve current branch: %w", err)
	}

	s := &Session{
		ID:         randomID(4),
		Root:       root,
		BaseBranch: baseBranch,
		Models:     models,
	}

	// ---- 阶段 1：环境准备 ----
	baseDir := filepath.Join(root, r.Cfg.Fusion.WorktreeBase)
	if err := os.MkdirAll(baseDir, 0o755); err != nil {
		return nil, fmt.Errorf("create %s: %w", baseDir, err)
	}
	// 让 git 忽略 worktree 根目录，否则 .ai/ 会让主工作树变脏，
	// 使后续每次 fusion 都被 IsWorkTreeClean 拒绝。
	if rel, relErr := filepath.Rel(root, baseDir); relErr == nil &&
		rel != "." && !strings.HasPrefix(filepath.ToSlash(rel), "..") {
		if err := EnsureExcluded(root, rel); err != nil && r.Log != nil {
			r.Log.Printf("could not add %s to .git/info/exclude: %v", rel, err)
		}
	}

	type slot struct {
		model     string
		worktree  string
		branch    string
		scopeFile string
	}
	var slots []slot
	for _, model := range models {
		wt := filepath.Join(baseDir, "wt-"+sanitizeName(model))
		branch := fmt.Sprintf("agentum/%s-%s", s.ID, sanitizeName(model))
		if err := WorktreeAdd(root, wt, branch); err != nil {
			s.Cleanup(r.Log)
			return nil, fmt.Errorf("create worktree for %s: %w", model, err)
		}
		s.Worktrees = append(s.Worktrees, WorktreeRef{Model: model, Path: wt, Branch: branch})
		// 为每个 worktree 写入 Scope 配置文件
		scopeFile := filepath.Join(baseDir, "scope-"+sanitizeName(model)+".json")
		scopeData, _ := json.MarshalIndent(map[string]any{
			"root":           wt,
			"allow_commands": defaultShellWhitelist,
		}, "", "  ")
		if err := os.WriteFile(scopeFile, scopeData, 0o644); err != nil {
			s.Cleanup(r.Log)
			return nil, fmt.Errorf("write scope file for %s: %w", model, err)
		}
		s.ScopeFiles = append(s.ScopeFiles, scopeFile)
		slots = append(slots, slot{model: model, worktree: wt, branch: branch, scopeFile: scopeFile})
	}

	// ---- 阶段 2：并行执行 ----
	r.Emit(protocol.Message{Type: protocol.TypeStatus,
		Content: fmt.Sprintf("fusion[%s]: %d agents competing (base: %s)", s.ID, len(slots), baseBranch)})

	reports := make([]AgentReport, len(slots))
	var wg sync.WaitGroup
	for i, sl := range slots {
		wg.Add(1)
		go func(idx int, sl slot) {
			defer wg.Done()
			reports[idx] = r.runOneFusionAgent(ctx, s, sl.model, sl.worktree, sl.branch, sl.scopeFile, mission)
		}(i, sl)
	}
	wg.Wait()

	// ---- 阶段 3：汇合（材料收集已随各 goroutine 完成） ----
	s.Reports = reports
	r.Emit(protocol.Message{Type: protocol.TypeStatus,
		Content: fmt.Sprintf("fusion[%s]: all agents finished, materials ready for adjudication", s.ID)})
	return s, nil
}

// runOneFusionAgent 运行单个 fusion 子代理并收集材料。
func (r *Runner) runOneFusionAgent(ctx context.Context, s *Session, model, worktree, branch, scopeFile, mission string) AgentReport {
	rep := AgentReport{Model: model, Worktree: worktree, Branch: branch}

	sp, err := LaunchSubCore(ctx, model, worktree, SubModeFusion, scopeFile)
	if err != nil {
		rep.Err = err.Error()
		return rep
	}
	defer sp.Stop()

	var events []protocol.Message
	var mu sync.Mutex
	final, streamErr := sp.Stream(ctx, time.Duration(r.Cfg.Fusion.TimeoutSeconds)*time.Second, r.Log, func(m protocol.Message) {
		mu.Lock()
		events = append(events, m)
		mu.Unlock()
		if m.Type == protocol.TypeToolCall {
			r.Emit(protocol.Message{Type: protocol.TypeStatus,
				Content: fmt.Sprintf("fusion[%s]: %s %s", model, m.Name, truncateFor(m.Arguments, 80))})
		}
	})

	rep.FinalSay = final
	rep.Transcript = summarizeEvents(events)
	rep.Report = readReportFile(worktree)
	rep.Diff = trunc(maxDiffLen, safe(func() string { d, _ := DiffBranch(worktree, s.BaseBranch, branch); return d }))
	rep.Head = HeadCommit(worktree, branch)
	rep.Commits = CommitCount(worktree, s.BaseBranch, branch)
	rep.Success = streamErr == nil && rep.Report != ""

	if streamErr != nil {
		rep.Err = streamErr.Error()
	}
	return rep
}

// readReportFile 读取 worktree 根目录的 AGENTUM_REPORT.md。
func readReportFile(worktree string) string {
	data, err := os.ReadFile(filepath.Join(worktree, "AGENTUM_REPORT.md"))
	if err != nil {
		return ""
	}
	return trunc(maxReportLen, string(data))
}

// Materials 阶段 3 产出：打包全部材料交还主代理审查。
func (s *Session) Materials() string {
	var b strings.Builder
	fmt.Fprintf(&b, "===== FUSION SESSION %s (base branch: %s, %d competing agents) =====\n\n", s.ID, s.BaseBranch, len(s.Reports))
	for i, rep := range s.Reports {
		fmt.Fprintf(&b, "----- [%d] Agent: %s ", i+1, rep.Model)
		if rep.Success {
			fmt.Fprintf(&b, "(SUCCESS, branch %s @ %s, +%d commits) -----\n", rep.Branch, rep.Head, rep.Commits)
		} else {
			fmt.Fprintf(&b, "(FAILED: %s) -----\n", rep.Err)
		}
		if rep.Report != "" {
			b.WriteString("\n>>> AGENTUM_REPORT.md:\n")
			b.WriteString(rep.Report)
			b.WriteString("\n")
		} else {
			b.WriteString("\n>>> AGENTUM_REPORT.md: (missing - the agent did not write its report)\n")
		}
		if rep.FinalSay != "" {
			b.WriteString("\n>>> Final summary:\n")
			b.WriteString(trunc(4000, rep.FinalSay))
			b.WriteString("\n")
		}
		if rep.Diff != "" && rep.Diff != "(no textual changes)" {
			fmt.Fprintf(&b, "\n>>> GIT DIFF %s...%s:\n", s.BaseBranch, rep.Branch)
			b.WriteString(rep.Diff)
			b.WriteString("\n")
		} else {
			b.WriteString("\n>>> GIT DIFF: (none)\n")
		}
		if rep.Transcript != "" {
			b.WriteString("\n>>> Tool activity:\n")
			b.WriteString(trunc(5000, rep.Transcript))
			b.WriteString("\n")
		}
		b.WriteString("\n")
	}
	return b.String()
}

// 单项材料长度上限。
const (
	maxDiffLen   = 30_000
	maxReportLen = 20_000
)

func trunc(n int, s string) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "\n...[truncated]"
}

func safe(fn func() string) string {
	defer func() { _ = recover() }()
	return fn()
}

// ExecuteVerdict 阶段 4：按裁决执行后续动作（并始终执行阶段 5 清理）。
func (r *Runner) ExecuteVerdict(v Verdict, s *Session) (string, error) {
	if s == nil {
		return "", fmt.Errorf("nil fusion session")
	}
	var outcome string
	switch v.Verdict {
	case "adopt":
		var rep *AgentReport
		for i := range s.Reports {
			if s.Reports[i].Model == v.Model {
				rep = &s.Reports[i]
				break
			}
		}
		if rep == nil {
			s.Cleanup(r.Log)
			return "", fmt.Errorf("adopt target model %q not found in session %s", v.Model, s.ID)
		}
		if !rep.Success {
			s.Cleanup(r.Log)
			return "", fmt.Errorf("adopt target %q did not complete successfully (%s)", v.Model, rep.Err)
		}
		if _, err := MergeBranch(s.Root, rep.Branch); err != nil {
			s.Cleanup(r.Log)
			return "", err
		}
		outcome = fmt.Sprintf(
			"ADOPTED %s: branch %s (head %s, +%d commits) merged into %s.\nReason on record: %s\nAll fusion worktrees and temporary branches have been removed.",
			v.Model, rep.Branch, rep.Head, rep.Commits, s.BaseBranch, v.Reason)
	case "redo":
		outcome = "REDO: all sub-agent work discarded (worktrees and branches removed). " +
			"Re-implement the task yourself now in the main worktree, using the reports above as reference."
	case "reject":
		outcome = "REJECTED: all proposals discarded and the fusion site has been cleaned up. Inform the user of the failure and the reasons."
	default:
		s.Cleanup(r.Log)
		return "", fmt.Errorf("unknown verdict %q (expected adopt|redo|reject)", v.Verdict)
	}

	// ---- 阶段 5：清理（无论裁决结果） ----
	s.Cleanup(r.Log)
	r.Emit(protocol.Message{Type: protocol.TypeStatus, Content: "fusion[" + s.ID + "]: cleanup done"})
	return outcome, nil
}

// Cleaned 报告阶段 5 清理是否已执行（测试/可观测性用）。
func (s *Session) Cleaned() bool { return s.cleaned }

// Cleanup 阶段 5：删除所有临时 worktree、分支与 scope 文件。
func (s *Session) Cleanup(logger *log.Logger) {
	if s.cleaned {
		return
	}
	s.cleaned = true
	for _, wt := range s.Worktrees {
		if wt.Path != "" {
			if err := WorktreeRemove(s.Root, wt.Path); err != nil && logger != nil {
				logger.Printf("worktree remove %s: %v", wt.Path, err)
			}
		}
		if wt.Branch != "" {
			if err := BranchDelete(s.Root, wt.Branch); err != nil && logger != nil {
				logger.Printf("branch delete %s: %v", wt.Branch, err)
			}
		}
	}
	for _, f := range s.ScopeFiles {
		_ = os.Remove(f)
	}
	_, _ = git(s.Root, "worktree", "prune")
}
