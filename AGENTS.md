# AIgentum 开发入口

本仓库的当前开发目标是 **AIgentum 开源桌面终端 v0.1**。在 Windows 和 Linux 上零参数运行 `ag`（或 Win+R 输入 `ag` 回车）就能当正常终端用，在普通提示行输入行首全角 `：问题` 或 `？` 后按回车才交给内嵌助手（`？` 解释同一窗格上一条命令，流式结果直接输出并回普通 Shell 提示符，同窗格保留最近 4 轮上下文、可用 `：/clear` 清空）；只敲这两个符号本身不进入特殊模式。回车执行 `：/` 打开一次性扩展列表，`：/skill-` 匹配全局 Skill，`：/model` 配置模型。未配置模型也能正常用终端。

**桌面终端的全局命令是 `ag`，完整 Agent 的命令是 `agh`。** Windows 和 Linux 各交付两个[安装包](docs/terminal/README.md#安装包与启动入口)。`aigentum-terminal` 包含终端和内嵌助手，`aigentum-full` 在此基础上增加 `agh` 和配套 `ag-core`。安装时自动注册可搜索的应用名称和对应的全局命令。

两个入口独立运行。在任意终端输入 `agh` 启动完整 Agent，退出后回到原 Shell。内嵌助手不启动完整 Agent，不自动升级任务。**内嵌 agent 与 `agh`/`ag-core` harness 严格分开实现、永不共用运行时**：内嵌助手只用 `terminal/internal/agent` 的轻量短任务循环（仅 `shell` 逐条审批与 `suggest` 回填工具，硬上限 3 条命令 / 6 轮模型请求，无常驻守护进程、无会话持久化、无多模型编排，按需拉起即退即回 Shell），不得把它替换或转交给 `agh`/`ag-core`，Rust 终端补丁也只能调这套轻量入口。

## 收到「开干吧」时

如果用户只说「开干吧」「开始开发」「继续」等且未指定其他范围，直接端到端实现或续做本版。先读下列文件，再按任务表写代码、运行、验证和交付。不用再问用户要需求、选栈或逐阶段确认。用户明确提出的其他任务按其范围处理。

1. [产品目标和实施顺序](docs/terminal/README.md) 定义范围、默认决策、里程碑。
2. [终端集成](docs/terminal/host.md) 定义启动、行编辑、主题、上条输出和回填。
3. [助手与 Skill](docs/terminal/assistant.md) 定义配置、模型协议、工具、授权及失败行为。
4. [验收和交付](docs/terminal/acceptance.md) 定义用例、离线端到端测试、双版本安装与卸载、完成证据。安装测试在隔离环境中进行，保留开发机已有的命令和系统设置。

先执行 `git status --short --branch --untracked-files=all`，查看已有的 `terminal/`、测试和 `docs/terminal/status.md`。首次没有这些文件很正常。从第一个缺失或证据不足的里程碑开始，逐项推进到本地可运行的成品。任务表用于执行和断点续做，不能停在计划、脚手架、假模型、单个 CLI 或单平台演示。若本版已完成，复核验收和剩余问题，不要反复重建。

## 仓库边界

- **终端载体路线（2026-12-23 用户拍板变更）**：直接 clone WezTerm 源码快照放进仓库顶层 `wezterm/`，去掉内层 `.git`，作为普通源码目录随本仓库管理。不是 fork，不设上游 remote，不跟踪或合并上游更新。固定基线为上游提交 `d3ea91de7c80dbf1d4833c1e636ca4c9efe42630`（clone 来源 `https://github.com/wezterm/wezterm`）。
- 终端本体是从 `wezterm/` 自行编译并做最小源码补丁的 `wezterm-gui`（Windows）/ `wezterm`（Linux），随安装包内嵌在 `<Prefix>/runtime/` 交付，**不再要求用户预装外部原版 WezTerm**。Windows `runtime/` 必须包含 `wezterm-gui.exe`、`wezterm.exe`、`conpty.dll`、`OpenConsole.exe`（ConPTY 侧载宿主，漏拷会退回旧系统 ConPTY 或丢控制台行为）以及 `libEGL.dll`/`libGLESv2.dll`/`mesa/opengl32.dll`。避免改用户的默认终端、启动文件和全局配置。
- 职责分工：Rust 侧（`wezterm/`）只改终端载体三处最小补丁——Lua `pane:get_rows_text_exact(start_row, end_row)` 精确行区间读取（按软换行拼接、含末行、不带下一提示符，根治 #5346）、Windows `pty` 关窗/关 pane 用 ToolHelp 快照自底向上回收前台进程树、`wezterm-gui/build.rs` 可执行文件品牌字符串。行首全角 `：`/`？` 前缀只在回车提交/命令解析时由 Bash 回车包装（`__ag_enter_guard` + `\x187/\x188` 宏）/ Zsh `accept-line` 识别，并调用一次性内部入口 `ag __exec`（**不绑定 `：`/`？` 字符按键本身**、无常驻模态输入框、不劫持前台程序/Vim/密码/粘贴/PS2/here-document），不另写 Rust 行内输入器。`terminal/` 下的独立 Go 模块（`aigentum/terminal`）继续承担零参数全局命令 `ag` 启动器、内嵌助手大脑（UI、模型协议、工具审批、Skill、`/model` 配置、脱敏、`doctor`、安装卸载、打包），助手 UI 与工具链完全在 Go 侧。`ag` 拉起随包内置在 `<Prefix>/runtime/` 的改过源码的终端窗口。
- 根模块 `cmd/`、`internal/` 和 `go.mod` 继续维护完整 Agent。按[根 README](README.md)将 `./cmd/ag-cui` 构建为 `agh`，与同版本 `ag-core` 放在同一目录。不得删除或降级其会话、工具、Skill 和多模型能力。根目录可能存在的 `spec.md`、`todo`、`AUDIT.md` 不定义桌面终端需求。两个模块分别测试，根目录的 `go test ./...` 不能覆盖新模块。
- 保留用户已有改动及删除。不要把旧配置、密钥、本机 Skill、私有审计或日志带入新实现、测试与制品。不要默认执行真实模型请求、发布、推送或覆盖用户安装。
- [先期调研](docs/research/ai-terminal.md) 提供实验结果（其“先用原版二进制验证”属于变更前的原型阶段结论）。终端本身默认无中文标点切换。尤其复测单行错误（源码语义区间采集应完整）、粘贴、Vim 和中文输入法。
- 每阶段实际验证，在 `docs/terminal/status.md` 记录结果。受环境限制时继续能完成的部分，区分已验证、失败、跳过和未验证。交付时用中文列出实际启动命令、产物路径、验证结果、限制及下一步。
