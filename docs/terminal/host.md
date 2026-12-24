# 终端集成与输入契约

[任务书](README.md) · [助手与 Skill](assistant.md) · [验收编号](acceptance.md)

## 1. 窗口与进程

用户从系统应用菜单打开 **AIgentum Terminal**、在 Windows 按 `Win+R` 输入 `ag` 回车，或在任意终端零参数运行 `ag`。这些入口由[安装器自动注册](acceptance.md#打包与可重复运行)，共用同一套窗口配置且都不需要启动参数。Windows 从 Win+R/桌面启动不应留一个多余的控制台窗口（非 `--wait` 启动在拉起终端前调用 `FreeConsole` 脱离调用方控制台）。

```text
ag [可选：--cwd DIR] [--shell PATH] [--config FILE]
ag doctor [--config FILE] [--json]
ag --version
```

1. 解析[用户级设置](assistant.md)。显式参数优先，再取配置、宿主探测和默认值。零参数启动默认目录取调用方工作目录；若 Windows 工作目录是 `System32`（Win+R 的典型行为），自动改用用户主目录。桌面快捷方式使用用户主目录。显式目录不存在时说明错误。路径含空格、中文、引号时按独立参数传递。
2. 终端本体使用**安装包内嵌的补丁版 WezTerm**（由仓库 `wezterm/` 源码快照编译：Windows 为随包 `<Prefix>/runtime/wezterm-gui.exe`，Linux 为 `<Prefix>/runtime/wezterm-gui`），不要求用户另装外部 WezTerm。定位顺序：显式 `host.wezterm` / `AIGENTUM_WEZTERM` → 环境变量 `AIGENTUM_BUNDLED_WEZTERM_DIR` → `<ag所在目录>/runtime` → `<ag所在目录>/aigentum-managed.json` 指针指向的 `<Prefix>/runtime` → 开发态 `<repo>/wezterm/target/release` → 外部常见安装路径兜底。安装器在命令目录旁写入 `aigentum-managed.json` 指针，因此把 `ag.exe` 拷入 PATH 子目录后仍能找到 `<Prefix>/runtime`。Shell 方面：Windows 定位可信 `Git\bin\bash.exe`（如 `C:\Program Files\Git\bin\bash.exe`），勿把 Windows 自带的 `System32\bash.exe` 当成 Git Bash；Linux 定位 Bash、Zsh。程序路径须解析到实际可执行文件。
3. 物化随包的 Lua 和 Shell 资源至用户私有的版本目录。使用可重复的原子更新。配置作为数据传递，不拼入 Lua 源码或 Shell 字符串。创建独立运行目录，按实例和窗格隔离瞬时数据（`settings.json` 通过 `AIGENTUM_INSTANCE_SETTINGS` 传入）。禁止向当前项目写配置、运行记录或临时文件。
4. 按下列参数顺序启动。实际可执行名和选项以该平台 `--help` 为准。[WezTerm 启动选项](https://wezterm.org/cli/start.html) 与 [全局选项](https://wezterm.org/cli/general.html) 描述了参数层级。

   ```text
   <内置补丁版 wezterm-gui> --config-file <app.lua> start [--class <cls>] --always-new-process --workspace aigentum-<实例ID> --cwd <dir>
   ```
5. 在应用专用 Lua 中通过 [default_prog](https://wezterm.org/config/lua/config/default_prog.html) 设置带集成的交互 Shell 和独立参数，使首窗、后续新标签与分栏都能使用助手。新窗格跟随当前目录，失败时回退到有效目录并告知。新窗格有独立标识。不要让其他已打开的 WezTerm 窗口接管应用配置。
6. 入口进程可以退出。不得随之删掉新标签页还会用的资源。常规输入直接走终端与前台程序。AI 逻辑按需启动同一二进制的内部模式。无需守护进程、网络监听、模型预热和按键遥测。

`doctor` 只做本地检查，报告程序与宿主版本、解析后的 Shell 类型、配置位置及错误、主题状态、Skill 目录和有效数量、模型是否配置、输出采集能力及其验证状态。不得输出凭据、Skill 正文、完整环境或历史。`--json` 的标准输出只含一个对象，至少有 `ok`、`host`、`shell`、`config`、`skills`、`provider`、`checks`。宿主/Shell 缺失、显式配置无效、或「模型已启用但缺少 `api_key_env` 凭据环境变量」时 `ok=false` 且退出码非零；未启用模型或本地免密且其余检查通过时返回零。配置缺少可选项、模型未启用或缺密钥，普通零参数 `ag` 终端仍能打开。宿主缺失时给出可执行的安装与路径配置说明，避免静默退出。

## 2. 行首前缀触发的所有权（回车时 Shell 提交拦截 + 一次性 Go 助手执行，Rust 补丁只做载体增强）

经 2026-12-23 用户拍板变更，触发方式从「按 `：`/`？` 键立即 `bind -x` 进入常驻 `ag __input` 模态输入」改为「**回车时解析命令行前缀，一次性执行后直接回普通提示符**」：全角 `：`（U+FF1A）和 `？`（U+FF1F）**不绑定任何 Readline/ZLE 按键**，打字只是普通字符进入 Shell 编辑缓冲（零进程创建、零外部 `stty`、可正常光标移动/退格/Ctrl+R/历史召回）。回车（或任何 `accept-line`）提交时，由 Bash Enter 包装（`__ag_enter_guard`）或 Zsh `accept-line` widget 检查行缓冲并同步调用同一 `ag` 二进制的一次性内部入口 `ag __exec`。只在主提示符提交路径生效，天然不劫持前台程序、Vim/alt-screen、密码输入、SSH、REPL、PS2 续行和 here-document，也无需 Rust 行内输入器。Rust 侧只维护下列四项载体补丁。

- **Bash / Zsh 启动包装**：使用 `--rcfile` 或 `ZDOTDIR` 包装加载 Shell Integration（OSC 133 A/B/C/D 标记、`PROMPT_COMMAND`/`precmd`/`preexec` 记录 `last_<session>.json`）与用户 rc。验证 Git Bash 的路径转换、用户 PATH、主题、命令历史、别名、虚拟环境及原有键位。保留 `PROMPT_COMMAND` 的数组或字符串语义、PS0、PS1、precmd/preexec 的真实退出状态。测试时单独使用无个人配置的临时 HOME。
- **回车拦截条件**：仅在 Shell 主提示符（PS1，`__AG_AT_PS1 == 1`）且非续行（`__AG_CONTINUATION == 0`）提交的整行**第一个字符**（无前导空格）是全角 `：` 或 `？` 时交给助手。半角 `:`/`?`、行中或前导空格后的全角字符一律是普通 Shell 文本；PS2 续行、here-document、Vim/全屏程序、密码提示、`read`/ssh/REPL 内根本不进入主提示符 guard。Bash 通过 `\r`/`\n` → `\x187\x188` 宏先跑 `bind -x` 的 `__ag_enter_guard`：未命中时绑定 `\x188` 为 `accept-line` 原样执行，普通命令行零额外子进程；命中时把整行写入 bridge 私有草稿文件并清空 `READLINE_LINE`，`\x188` 临时绑定为 `__ag_nop` 防止空行再执行。另有 `__ag_preexec` 兜底：任何绕过该包装的 PS1 全角前缀命令绝不作为 Shell 命令执行。bridge/action 侧二次核对 `pane`/`session`/`nonce` 绑定。
- **触发后的动作**：Shell 钩子同步拉起一次性 `ag __exec`（Go 内嵌轻量助手，**无常驻输入循环、无后续按键接管**）。Bash 端只在调起前后各做一次 `stty` 并恢复启动时缓存的 termios 快照（不再每次查询 `stty -g`），Go 侧 `setupTerminal` 在退出时恢复 tty。`ag __exec` 直接在终端流式打印输出、处理一次性选择器与工具审批，结束后退出，Bash 重绘正常提示符。全角 `？` 读取本窗格冻结的上一条命令记录（见第 4 节）。**不向 PTY 发送伪造回车**，助手提交行不进入 Shell `history`；建议或选中技能前缀通过带 `pane`/`session`/`nonce` 校验的 `fill` action 文件写回 `READLINE_LINE`（或 ZLE `BUFFER`），绝不自动执行。
- **最小 Rust 补丁清单（`wezterm/`）**：
  1. `lua-api-crates/mux/src/pane.rs`：新增 Lua 方法 `pane:get_rows_text_exact(start_row, end_row)`，按精确 `StableRowIndex` 闭区间（含最后一行）读取物理行，逐行去尾部空格、按 `last_cell_was_wrapped()` 决定是否拼接 `\n`，从屏幕模型直接拿到软换行合并、不丢末行、不带下一提示符的完整文本（调用方 `app.lua` 在方法不存在时回退 `get_text_from_region`）。
  2. `pty/Cargo.toml` + `pty/src/win/mod.rs`：启用 `Win32_System_Diagnostics_ToolHelp`；`WinChild::do_kill` 与 `WinChildKiller::kill` 用 ToolHelp 进程快照按父子关系后序遍历（子孙先于父进程、跳过自身 PID、防环），逐个 `TerminateProcess` 后再终止根 shell 句柄，修复原版只杀 shell 导致 MSYS 前台子进程残留挂住 ConPTY 关窗的问题。附纯函数 `collect_tree_pids_postorder` 单元测试。
  3. `wezterm-gui/build.rs`：Windows 资源 `FileDescription` 改为 `AIgentum Terminal (WezTerm source carrier)`、`ProductName` 改为 `AIgentum Terminal`，保留上游 MIT 版权行不变。
  4. `wezterm-gui/src/termwindow/background.rs` 和同名子目录处理视频层。`build.rs` 通过现有 cc 依赖编译 Windows 媒体引擎接口。视频层按需获取画面，每次在原纹理位置更新像素。Windows 使用 Media Foundation 和 D3D11，Linux 与 Windows 后备路径使用本机 FFmpeg。
- 不支持的 Shell（无法提供 `bind -x`/ZLE 或可靠 OSC 133）优先保留普通终端并在本窗格提示一次可用替代 Shell；绝不为了触发 AI 而劫持交互程序按键。

## 3. 用户可见状态

| 当前状态 | 事件 | 结果 |
| --- | --- | --- |
| 普通主提示符 | 键入 `：` U+FF1A 或 `？` U+FF1F（含只敲一个符号、行首/行中/前导空格后） | 仅作为普通字符进入 Readline/ZLE 行缓冲。**不进特殊模式、不创建进程、不发模型请求**，退格/方向键/历史均走 Shell 原行为。 |
| 普通主提示符 | 提交以半角 `:`/`?`、前导空格+`：`，或行中含 `：` 的普通行 | 原样交给 Shell 执行，不拦截。 |
| 普通主提示符 | 提交行首全角 `：` 但正文为空或全空白并回车 | 不调模型，打印一行简短用法提示（含 `：/`、`：/model`、`：/clear`），直接回干净 Shell 提示符。 |
| 普通主提示符 | 提交行首全角 `：` 非空问题（非 `/` 扩展）并回车 | 调一次性 `ag __exec` 发短任务（同窗格带最近 4 轮上下文）；流式打印答案后自动退出回普通 Shell 提示符。 |
| 普通主提示符 | 提交 `？` 或 `？补充` 并回车 | 冻结本窗格紧邻上一条命令记录，按第 4 节采集、脱敏、必要时确认后发给助手；空补充合法。结束直接回 Shell 提示符。 |
| 普通主提示符 | 提交行首为 `：`/`？` 但含换行的多行文本并回车 | **拦截不发送、不作为 Shell 执行**，打印多行拦截提示后清空行并回干净提示符，不进 Shell 历史（防止粘贴块第二行漏进 Shell）。 |
| 普通主提示符 | 提交 `：` 后紧跟 `/`（扩展指令）并回车 | 进入 `ag __exec` 本地扩展分发：裸 `：`/`：` 即 `：/` 弹一次性扩展列表（`/skill-`、`/model`、`/clear`）；`/model` 走行内参数或 4 步表单，完成后直接回 Shell；`/clear` 清空本窗格上下文回 Shell；未知 `/xxx` 只提示用法回 Shell，不发模型请求。 |
| 一次性扩展/Skill 选择器（`ag __exec` 内） | ↑/↓、输入过滤字符、Backspace | 仅在内存索引缓存上过滤高亮（每次打开候选前刷新一次索引，按键不扫盘、不发请求）；固定行数重绘。 |
| 一次性选择器 | Enter 或 Tab | 选中后选择器立即关闭：若原行已带空格参数则直接带参数执行该 Skill（按内部 ID 绑定来源）；若无参数则把 `：/skill-<确切名称> ` 通过 `fill` action 填到下一条 Bash 提示行（不执行、可继续敲参数或 Ctrl+C 取消）。空匹配列表按 Enter 不动作。 |
| 一次性选择器 | Esc / Ctrl+C | 立即关闭选择器，不写草稿、不发模型请求，直接回普通 Shell 提示符。 |
| 精确显式 Skill | 提交 `：/skill-确切名称 参数`（或兼容 `：/确切名称 参数`），或 `：/skill-确切名称` 无参数且名称精确唯一 | 不弹选择器，直接按精确 Skill 运行并把参数原样作为任务文本；同名不唯一时进一次性列表按来源选择。 |
| 等待模型或执行 | Ctrl+C、SIGTERM 或窗格关闭 | 取消请求、结果回传和本任务的子进程树，退出并恢复光标与 termios。迟到的响应丢弃。任务执行期间非 Ctrl+C 按键由助手消费丢弃，不拼进回填建议也不漏给 Shell。 |
| `shell` 工具确认 | `y` / Tab / `n`、Enter 或 Esc / Ctrl+C | `y` 只批准这一条；Tab 把该命令经 `fill` 填到下一条提示行并结束任务（不执行）；`n`/Enter/Esc 拒绝并结束；Ctrl+C 取消整个任务。 |
| `suggest` 工具 | 模型提出合法单行建议 | 展示建议说明与命令，无需额外模态按键，直接把命令经 `fill` action 写回下一条 Bash 提示行末尾（不带回车、不执行），然后 `ag __exec` 退出。用户自行编辑回车或 Ctrl+C/Ctrl+U 放弃。 |
| 多行建议 | Tab 或 Esc/Enter | 带行号完整展示，Tab 回填整段，Esc 或 Enter 放弃。回填后 Ctrl+C 丢弃整段。 |
| 回填后（普通 Shell 提示符） | 用户编辑、Enter 或 Ctrl+C/Ctrl+U | 完全由 Shell 行编辑接管：Enter 执行的是普通 Shell 命令（记录进上条记录与 Shell 历史），Ctrl+C/Ctrl+U 清行。 |

**粘贴与 IME 处理。** 保持 bracketed paste。由于 `：`/`？` 不再绑定按键、所有提交都必须经过主提示符回车，**粘贴本身绝不触发助手、绝不自动提交**；只有用户显式按 Enter 时才按上述行首规则解析。单行 `：问题` 粘贴后回车即提交；多行且行首为 `：`/`？` 的粘贴块回车时被安全拦截并提示（不逐行执行、不写 Shell 历史）。多行普通 Shell 粘贴遵循原行为。IME 预编辑阶段没有独立 `：` 提交事件，只有上屏后进入行缓冲的普通字符；不做全半角折叠规范化。

**回填使用编辑器 API 与一次性 `fill` 文件。** 允许 ≤ 8192 字节的 UTF-8 文本，换行只接受 LF，禁止其他控制字符。首行用 `text=`，续行统一加 `+` 前缀，避免伪造绑定字段。只回填经过校验的内容（含 `：/skill-… ` 前缀或建议命令）。Bash 通过 action KV 文件设置 `READLINE_LINE` 并将 `READLINE_POINT` 移到末尾，Zsh 设置 `BUFFER`/`CURSOR` 并 `zle reset-prompt`。避免 `eval`、`source` 模型生成的内容和模拟回车。流式正文、诊断、命令输出都不能成为回填指令。回填前 `bridge.WriteAction` 与 Bash `__ag_read_kv_action` 双重校验当前请求的 `pane`/`session`/`nonce` 绑定，Go 侧另校验命令内容；回车提交时原 `READLINE_LINE` 已清空，故 `ag __exec` 退出后建议或技能前缀直接填回干净提示行供用户编辑。

## 4. 上一条命令的来源

目标是在用户按下 `？` 的那个窗格定位最近一次普通命令。实现应遵循[宿主 Shell Integration](https://wezterm.org/shell-integration.html) 的语义标记。具体传输方式可以替换，以下为推荐路径。

1. 每个本地交互 Shell 独立分配 `session_id`，每条顶层普通命令分配递增 `seq`。执行前记录原始命令和当时的目录。执行后首个 prompt 钩子收集退出状态。可用时复用 OSC 133 的 A/B/C/D 标记来界定提示符、输入、输出和完成。不要使用简单 `history 1` 作为唯一来源。空回车、助手的内部命令、打印的回答、切换主题均不覆盖上一条。
2. **主路径（Lua 语义区间定位 + 补丁版精确行读取）**：`app.lua` 通过 `pane:get_semantic_zones()` 定位最近一次 `Output` 区间（排除 `start_x == end_x` 的空区间；无新 Output 区间的 `true` 类命令给空 `complete`，不拿更早的非空区间充数），再用补丁方法 `pane:get_rows_text_exact(z.start_y, z.end_y)` 读取完整物理行（合并软换行、保留末行，根治 [issue #5346](https://github.com/wezterm/wezterm/issues/5346)；若下一提示符与末行同行则按 `next_prompt.start_x`/`prompt_line` 裁掉提示符尾巴）。命令完成时即快照写入按 `seq` 索引的 `snaps` 缓存并附 `session_id`，助手在输出自己的内容前冻结所指记录；外部原版 WezTerm（方法不存在）自动回退 `get_text_from_region`。
3. 可使用 [user-var-changed](https://wezterm.org/config/lua/window-events/user-var-changed.html) 通知宿主有本地读取请求。Go 先创建一次性请求，本地 Lua 只响应同一实例、同一 pane 的有效未完成请求。返回匹配 `request_id` 的有界结果。控制序列中不传正文、密钥、可执行路径或模型指令。目录由启动器建立，路径只取预设根和严格校验的标识。拒绝链接越界、旧序号、跨窗格、重复消费和非本实例请求。
4. 可采用下面的内部数据形状。`exit_code` 未知用 null。输出包含终端显示的合并文本，不假设 stderr 单独可取。支持软换行、无尾换行和可恢复的覆盖输出，无法还原时标明 `partial`。切换备用屏幕、清屏或读到歧义状态时允许 `unavailable`。

```json
{
  "v": 1, "session_id": "sample", "pane_id": "7", "seq": 12,
  "shell": "bash", "cwd": "/work/demo", "command": "ls ./missing",
  "exit_code": 2, "output": "ls: cannot access './missing': No such file or directory",
  "capture": "complete", "truncated": false
}
```

5. 对将发出的内容先去掉终端控制码，掩盖凭据和明显敏感片段，按 UTF-8 边界保留首尾，输出默认至多 16 KiB，标记截断。疑似敏感内容、截断或采集不完整时先展示实际脱敏内容，用户可以删减、取消或确认。缺少上下文时只允许手动提供内容，或明确选择仅提交可用字段。不要静默上传整屏、环境变量或其他窗格。
6. 补丁版 `get_rows_text_exact` 按行区间与 `last_cell_was_wrapped()` 精确切分，天然不带下一提示符（同行提示符由 Lua 侧二次裁切）也不丢最后一行；仍保留离线“模拟漏末行宿主”与“下一提示符哨兵”测试验证 Go 侧裁剪逻辑。关窗/关 pane 时补丁版 `pty` 在 Windows 通过 ToolHelp 快照后序遍历终止该 pane 关联的前台进程树（子孙先于 shell 父进程 `TerminateProcess`），避免原版只杀 shell 留下 MSYS 前台子进程导致 ConPTY/`WM_CLOSE` 挂起，同时不影响同窗口其他 pane 和外部会话。
7. 读请求有短超时，超时、关窗或取消时清除待处理项。优先保存在窗格内存中。若需临时写盘，限制当前用户访问，响应读完即删，处理崩溃残留。普通命令期间无需常驻 Go 进程。**OSC、终端文本和外部程序输出都是不可信输入，不能触发网络、读取任意文件、自动执行或替用户作出批准。**

## 5. 主题与体验

初始窗口 120 列 × 30 行。使用 WezTerm 内置标签关闭按钮、右侧集成窗口按钮和可调整大小的窗口边框。Windows 采用 Cascadia Mono 优先、系统 DPI 与水平 LCD 子像素渲染。`：/theme` 使用本机文件路径，支持 PNG、JPEG、GIF 或完整视频静音循环播放，`：/theme clear` 移除背景层。见[主题说明](../../terminal/THEMES.md)。

使用[原生主题和配色](https://wezterm.org/config/appearance.html)及[字体回退](https://wezterm.org/config/lua/config/font.html)。提供一套简洁的深色和一套浅色预设，支持覆盖字体、字号、前景、背景、光标、选区与助手强调色。默认保留系统中文及 Emoji 回退，不捆绑未知授权的字体。将外观数据与模型配置分开，敏感设置不进入 Lua。配置变更热重载，错误时保留最近有效配置并提供短提示，不能重启 Shell 或丢失工作目录。

Windows 关闭系统背景材质，有可用硬件时优先用 WebGPU 的 DX12 或 Vulkan 后端。设置 `AIGENTUM_RENDERER=OpenGL` 可以显式退回原后端。普通窗格右键复制选区并清除选中，无选区时粘贴。保留前台应用的鼠标捕获。

一次性选择器使用备用屏幕，优先从输出句柄获取尺寸，按实际显示列截断并用绝对坐标只更新变化行。覆盖层关闭后恢复原行和光标。窄窗口缩短描述并保持当前项可见。提示符、回答、确认框和工具输出不能伪装成可执行输入。到达终端底部时让内容自然滚动，保留已有输出和正常复制粘贴能力。
