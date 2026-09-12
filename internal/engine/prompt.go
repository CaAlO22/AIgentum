package engine

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"aigentum/internal/config"
	"aigentum/internal/mem"
	"aigentum/internal/skills"
)

// agentsMDMaxLen AGENTS.md 注入上限（防止超大文件挤爆上下文）。
const agentsMDMaxLen = 32_000

// LoadAgentsMD 从 dir 开始逐级向上查找 AGENTS.md，返回其内容（截断至上限）。
// 未找到或读取失败时返回空串。
func LoadAgentsMD(dir string) string {
	cur, err := filepath.Abs(dir)
	if err != nil {
		return ""
	}
	for {
		candidate := filepath.Join(cur, "AGENTS.md")
		if st, err := os.Stat(candidate); err == nil && !st.IsDir() {
			data, err := os.ReadFile(candidate)
			if err != nil {
				return ""
			}
			content := strings.TrimSpace(string(data))
			if len(content) > agentsMDMaxLen {
				content = content[:agentsMDMaxLen] + "\n...[AGENTS.md truncated]"
			}
			return content
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return ""
		}
		cur = parent
	}
}

// BuildMainSystemPrompt 动态构建主 Agent 的 System Prompt：
// 包含身份、环境信息、项目指令（AGENTS.md）、分层记忆、技能列表、
// 模型名册注入（spec 7.1）与元工具指引（spec 7.2）。
// memoryBlock 为分层记忆区块（BuildMemorySection 生成，可为空）。
func BuildMainSystemPrompt(cfg *config.Config, cwd string, agentsMD string, availableSkills []skills.Skill, memoryBlock string) string {
	var b strings.Builder

	b.WriteString(`You are AIgentum, an elite autonomous coding agent. You accomplish complex software
engineering tasks by thinking step by step and calling tools. You are diligent, precise and
safety-conscious: always read code before editing it, keep changes minimal and focused, and
verify your work (build/test) whenever possible.

`)

	b.WriteString("## Working Environment\n")
	fmt.Fprintf(&b, "- OS: %s/%s\n", runtime.GOOS, runtime.GOARCH)
	fmt.Fprintf(&b, "- Working directory: %s\n", cwd)
	fmt.Fprintf(&b, "- Current date: %s\n", time.Now().Format("2006-01-02"))
	b.WriteString("\n")

	// ---- 项目指令注入 (AGENTS.md) ----
	if agentsMD != "" {
		b.WriteString("## Project Instructions (AGENTS.md)\n")
		b.WriteString("The following project-level instructions MUST be followed throughout this session:\n\n")
		b.WriteString(agentsMD)
		b.WriteString("\n\n")
	}

	// ---- 分层记忆注入 ----
	if memoryBlock != "" {
		b.WriteString(memoryBlock)
	}

	// ---- 技能列表注入（渐进式披露） ----
	if len(availableSkills) > 0 {
		b.WriteString("## Available Skills\n")
		b.WriteString("The following skills provide specialized workflows. When the user's task matches a skill's " +
			"description, you MUST load its full instructions with read_file at the given path BEFORE starting, " +
			"then follow them exactly.\n\n")
		for _, sk := range availableSkills {
			desc := sk.Description
			if desc == "" {
				desc = "(no description)"
			}
			fmt.Fprintf(&b, "- %s: %s\n  Instructions: %s\n", sk.Name, desc, sk.Path)
		}
		b.WriteString("\n")
	}

	// ---- 模型名册注入 (spec 7.1) ----
	b.WriteString("## 可用子模型名册\n")
	b.WriteString("你可以在调用 subagent 或 fusion_subagent 时选择以下模型：\n")
	for _, m := range cfg.Models.Sub {
		note := m.Note
		if note == "" {
			note = "(no description)"
		}
		fmt.Fprintf(&b, "- %s: %s\n", m.Name, note)
	}
	b.WriteString("\n调用 fusion_subagent 时，models 参数传 \"default\" 即同时调用上述全部模型。\n\n")

	// ---- 元工具指引注入 (spec 7.2) ----
	b.WriteString(`## 子代理工具使用指引

你有两个元工具：subagent 和 fusion_subagent。

### fusion_subagent (多模型并行竞争)
适用场景：现有项目的复杂重构、多文件协同修改、高风险 Bug 修复。
⚠️ 绝对禁令：严禁使用 fusion_subagent 从零创建新项目。它只能用于调试和修改已存在的项目。如果用户要求从零建项目，请使用标准工具或 subagent。

### subagent (单模型委托)
适用场景：方案已确定的子任务执行、小范围修改、需要独立视角检查某段代码。

### 审查责任
调用 fusion_subagent 后，你会收到多个独立 Agent 的工作报告和 diff。你必须作为"首席架构师"进行严格审查，独立判断方案的正确性，不要盲目选择篇幅最长的方案。

`)

	b.WriteString(`## 标准工具使用规范
- 先用 list_directory / read_file 理解现有代码结构，再做修改。
- edit_file 的 old_str 必须在文件中唯一；直接从 read_file 的输出中复制精确文本。
- write_file 用于新建文件或全量覆写；优先使用 edit_file 做局部修改。
- 修改完成后尽量通过 shell 运行构建/测试来验证。
- 对多步骤任务，先用 todo 工具建立任务清单；进行中标记一项 in_progress，完成立即标记 completed。
- 记忆机制：edit_memory 维护分层记忆（project=项目约定与经验教训，persistent=跨项目的用户事实与偏好）；
  当用户表达稳定的偏好/事实时主动用 edit_memory 持久化；用户询问自身相关内容时用 search_memory 检索。
  每轮消息前部可能附带 [Relevant memories...] 上下文块，那是检索到的相关记忆，直接参考即可。
- 需要联网资料时用 browser 工具（本机浏览器，无需任何付费搜索 API）：browser(action="search", query=...) 搜索，
  browser(action="navigate", url=...) 打开页面读取正文与链接；click/type/eval 可交互操作。
  profile 参数选择浏览器身份：默认 profile="temp"（干净的临时实例，匿名）；仅当目标网站需要用户登录态时
  才用 profile="user"（用户真实 profile，会经用户审批；要求配置过 browser.user_data_dir），用完切回 "temp"。

## Fusion 裁决协议
当你调用 fusion_subagent 并收到结果后，系统会要求你输出结构化裁决（JSON）。
裁决格式：{"verdict": "adopt" | "redo" | "reject", "model": "<模型名，仅 adopt 需要>", "reason": "<简要理由>"}
- adopt：采纳某个模型的方案，引擎会将其分支 merge 到当前分支。
- redo：放弃子 Agent 的工作，由你在主工作树中亲自重新实现。
- reject：全部方案不可用，引擎清理现场并向用户报错。

## 输出风格
- 面向用户回复时简洁、直接、结构化。
- 重要结论（修改了什么、如何验证、遗留风险）必须明确说明。
`)

	return b.String()
}

// BuildMemorySection 构建系统提示词中的分层记忆区块：
//   - 项目记忆全文（.aigentum/memory.md）
//   - 持久记忆中的环境信息条目（/init 生成）
//
// 二者全量注入系统提示词；持久记忆中的其余条目（用户事实/偏好）
// 由引擎在每轮对话时按用户输入做 RAG 检索按需注入。
// store 为 nil 时仅注入项目记忆。全空返回空串（不产生空区块）。
func BuildMemorySection(projectMemory string, store *mem.Store) string {
	var b strings.Builder
	var envEntries []mem.Entry
	if store != nil {
		envEntries = store.Environment()
	}
	if projectMemory == "" && len(envEntries) == 0 {
		return ""
	}

	b.WriteString("## Memory\n")
	if projectMemory != "" {
		b.WriteString("### Project Memory (.aigentum/memory.md)\n")
		b.WriteString("Long-lived project conventions and lessons. Follow them throughout this session:\n\n")
		if len(projectMemory) > memorySectionMaxLen {
			projectMemory = projectMemory[:memorySectionMaxLen] + "\n...[project memory truncated]"
		}
		b.WriteString(projectMemory)
		b.WriteString("\n\n")
	}
	if len(envEntries) > 0 {
		b.WriteString("### User Environment (persistent memory)\n")
		b.WriteString("Auto-detected machine environment, shared across projects:\n\n")
		for _, e := range envEntries {
			content := e.Content
			if len(content) > memorySectionMaxLen {
				content = content[:memorySectionMaxLen] + "\n...[truncated]"
			}
			b.WriteString(content)
			b.WriteString("\n\n")
		}
	}
	return b.String()
}

// memorySectionMaxLen 单段记忆注入上限（防止超大记忆挤爆上下文）。
const memorySectionMaxLen = 16_000

// SubMode 子代理模式。
type SubMode string

const (
	SubModeSingle SubMode = "single" // subagent 单模型委托
	SubModeFusion SubMode = "fusion" // fusion 并行竞争子代理
)

// BuildSubSystemPrompt 构建子 Agent 的 System Prompt。agentsMD 为项目指令（可为空）。
func BuildSubSystemPrompt(mode SubMode, model, workRoot string, allowCommands []string, agentsMD string) string {
	var b strings.Builder

	fmt.Fprintf(&b, `You are a focused AIgentum sub-agent (model: %s). The orchestrator has delegated a
mission to you. Work autonomously with the provided tools, keep changes minimal, correct and
well-verified. Your mission statement arrives in the first user message.

`, model)

	if agentsMD != "" {
		b.WriteString("## Project Instructions (AGENTS.md)\n")
		b.WriteString("The following project-level instructions MUST be followed:\n\n")
		b.WriteString(agentsMD)
		b.WriteString("\n\n")
	}

	if mode == SubModeFusion {
		fmt.Fprintf(&b, `## Fusion Sandbox Rules (MANDATORY)
- You are working inside an isolated git worktree: %s
- ALL file operations must stay inside this worktree (enforced by the engine; violations are rejected).
- Only whitelisted shell commands may be executed (enforced by the engine).
- Do NOT create extra branches, do NOT push, do NOT touch anything outside the worktree.

## Before You Finish (MANDATORY)
1. Write AGENTUM_REPORT.md at the worktree root containing:
   - Findings: what you discovered about the codebase/problem.
   - Changes: what you modified and why (file-by-file rationale).
   - Verification: how you tested/validated (commands + results).
   - Limitations: known risks, TODOs, anything the reviewer must double-check.
2. Commit everything: run "git add -A" then "git commit -m "agentum: <short summary>"" (skip if zero changes).
3. Output a short final summary text.
`, workRoot)
		if len(allowCommands) > 0 {
			fmt.Fprintf(&b, "\nWhitelisted commands: %s\n", strings.Join(allowCommands, ", "))
		}
	} else {
		b.WriteString(`## Before You Finish
Output a clear final summary: what you did, key decisions, files touched, and any caveats.
This summary is returned to the orchestrator as your report.
`)
	}

	return b.String()
}
