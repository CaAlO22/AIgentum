# AIgentum Terminal（`ag`）v0.1 使用说明

AIgentum 桌面终端在 Windows 和 Linux 上提供一个打开即用的正常终端窗口：日常敲命令完全走你的 Shell，在普通提示行输入行首全角 `：问题` 后按回车交给轻量短任务助手，`？`（或 `？补充`）回车解释同一窗格上一条命令，回答输出后直接回到普通提示符；`：` 后紧跟 `/` 回车进入扩展指令（`：/` 一次性扩展列表、`/skill-` 匹配全局 Skill、`/model` 配置模型、`/clear` 清空本窗格上下文）。只敲 `：`/`？` 符号本身不会进入特殊模式。不配置模型也能正常当终端用。

- `ag`：桌面终端与内嵌短任务助手（两个安装包都提供），**无需任何参数**即可启动：Windows 下按 `Win+R` 输入 `ag` 回车、开始菜单点 **AIgentum Terminal** 或在任意终端输入 `ag` 都能直接打开正常终端窗口。
- `agh`：完整编码 Agent，在任意普通终端或 AIgentum 窗口里直接输入 `agh` 启动，`/bye` 退出后回到原 Shell。只有 `aigentum-full` 安装包提供 `agh` 与同版本 `ag-core`。
- 两个入口相互独立、运行时严格分离：内嵌助手不会拉起 `agh`/`ag-core`，只用自带的短任务循环（硬上限 3 条命令 / 6 轮模型请求），`agh` 也不依赖图形终端。

## 1. 内嵌终端载体与外部依赖

安装包在 `<安装目录>/runtime/` **内嵌基于 WezTerm 源码快照（上游提交 `d3ea91de7c80dbf1d4833c1e636ca4c9efe42630`）自行编译并做最小补丁的终端程序**（Windows 为 `wezterm-gui.exe`、`wezterm.exe` 及 `conpty.dll` + `OpenConsole.exe` 侧载 ConPTY、ANGLE/Mesa 动态库，Linux 为 `wezterm-gui`、`wezterm`）。因此**不要求用户预装外部 WezTerm**，也不会读取或修改你已有的 `~/.wezterm.lua`。外部仅需系统 Shell：

| 平台 | 内嵌终端 | 支持的 Shell | 受测环境 |
| --- | --- | --- | --- |
| Windows x64 | 随包内嵌补丁版 `wezterm-gui.exe`（位于 `<Prefix>/runtime/`） | Git Bash（Git for Windows 自带 `bash.exe`；不会把 WSL `System32\bash.exe` 当成 Git Bash），缺失时回退 `cmd.exe` 普通终端 | Git for Windows Bash（`bash` 5.x，`>= 4` 支持 `READLINE_LINE` 集成）；Windows 11 |
| Linux x64 | 随包内嵌补丁版 `wezterm-gui`（位于 `<Prefix>/runtime/`）及图形会话（X11 或 Wayland） | Bash（`>= 4`）或 Zsh | 源码基线 `d3ea91de`；Linux 桌面图形库 |

Shell 版本低于 Bash 4 或指定了其他不支持的 Shell 时，窗口仍作为普通终端打开并提示一次未启用助手集成，不会劫持按键。若手工在 `config.json` 设置 `host.wezterm` 或环境变量 `AIGENTUM_WEZTERM`，可显式覆盖为外部 WezTerm 路径（覆盖后精确行读取补丁退化为兼容读取路径）。

## 2. 安装、更新与版本切换

构建安装包（在 `terminal/` 目录执行，需先编译 `wezterm/` 得到补丁版终端）：

```sh
# 先构建补丁版终端（Windows MSVC 环境；需 Strawberry Perl 与 NASM 在 PATH）
(cd ../wezterm && cargo build --locked --release -p wezterm -p wezterm-gui)

go run ./scripts/package          # 当前平台两个版本（自动内嵌 ../wezterm/target/release）
# 交叉打包需分别提供目标平台预编译好的 runtime 目录：
go run ./scripts/package --all --runtime-dir-windows <WinRuntimeDir> --runtime-dir-linux <LinuxRuntimeDir>
```

产物在 `terminal/dist/`：Windows 为 `*_installer.exe`，Linux 为 `*.run`（自解压可执行程序，直接运行即可，无需手动解压或复制），每份附带 `.sha256` 校验文件。

- **Windows**：双击 `aigentum-terminal_..._installer.exe` 或 `aigentum-full_..._installer.exe`。默认安装到 `%LOCALAPPDATA%\Programs\AIgentum`，命令目录为其 `bin` 子目录（自动写入当前用户注册表 PATH 及 `App Paths\ag.exe`），开始菜单创建 **AIgentum Terminal** 快捷方式（不带启动参数，普通窗口样式）并在「已安装的应用」注册版本与卸载项；同时为当前用户注册资源管理器右键“在 AIgentum 终端中打开”（文件夹空白处 / 文件夹 / 驱动器 / 桌面背景，Windows 11 默认折叠在“显示更多选项”里），右键即可在所选目录打开窗口。也可命令行运行安装器并加 `--prefix`、`--bin-dir`、`--no-context-menu` 指定目录或跳过右键菜单。
- **Linux**：赋予执行权限后直接运行 `chmod +x ./aigentum-...run && ./aigentum-...run`。默认安装到 `~/.local/share/aigentum`，命令链接放到 `~/.local/bin`（已存在该目录且被系统 PATH 覆盖时开箱即用），桌面入口写入 `~/.local/share/applications/aigentum-terminal.desktop`（`Exec` 直接指向 `ag`，不带参数）。
  - 安装器**不修改** `~/.bashrc`、`~/.profile` 或 `~/.zshrc`。若安装时警告 `~/.local/bin` 不在当前 PATH 中，请按警告提示将该目录加入桌面/用户环境 PATH 后重新登录终端。
- **更新与版本切换**：直接运行新版安装器覆盖安装即可；从 `aigentum-terminal` 换为 `aigentum-full` 会补齐 `agh` 与 `ag-core`；从完整版切回终端版会移除仅由本安装器管理的 `agh`、`ag-core` 组件（安装结果 JSON 中的 `removed_components` 会列出）。重装和切换不会重复添加 PATH 项或应用入口。
- **命令冲突**：若命令目录或 PATH 中已有其他来源的 `ag` 或 `agh`，安装器会在写入前中止并列出冲突路径，绝不静默覆盖或通过调整 PATH 顺序抢占。可按提示改用 `--bin-dir <其他目录>` 或先移除原程序。
- **缺依赖提示**：内嵌终端随包自带，安装器只对缺少 Git Bash（Windows）或 Bash/Zsh（Linux）给出警告与 `ag doctor` 复查提示，不阻止安装。

安装器参数：`--prefix DIR`、`--bin-dir DIR`、`--app-dir DIR`、`--no-context-menu`、`--uninstall`、`--yes`、`--json`、`--version`。

## 3. 启动与检查

安装后（**零参数启动即为正常终端**）：

- **Windows `Win+R`**：按 `Win+R` 输入 `ag` 回车（或 `Win` 键搜索 **AIgentum Terminal** 启动）。即使运行框把初始目录设为 `C:\Windows\System32`，窗口也会自动落到用户主目录，并立即脱离启动它的临时控制台。
- 在任意目录的已有终端输入 `ag` 启动新窗口（工作目录取当前目录；可通过 `--cwd` 显式指定）。
- Linux 应用菜单搜索 **AIgentum Terminal**（`.desktop` 直接 `Exec=.../ag`），或在终端输入 `ag`。

从源码直接运行：

```sh
go build -o bin/ag ./cmd/ag        # Linux/macOS
go build -ldflags "-H=windowsgui" -o bin/ag.exe ./cmd/ag  # Windows：GUI 子系统，直接打开不闪控制台窗口
./bin/ag                           # 零参数打开窗口（开发态自动找 ../wezterm/target/release）
./bin/ag --cwd .                   # 指定工作目录打开窗口
./bin/ag --shell /path/to/zsh      # 临时指定 Shell
./bin/ag --config /path/to/config.json
./bin/ag --version
./bin/ag doctor                    # 本地检查（人类可读）
./bin/ag doctor --json             # 输出单个 JSON 对象
```

- `ag doctor` **不发任何网络请求**，只输出宿主路径与版本、Shell 类型与版本、配置文件路径与校验结果、主题、Skill 目录与有效数量（不输出 Skill 正文）、模型是否配置与采集能力，不输出密钥或环境变量全集。
- 退出码：宿主与 Shell 可用、显式配置有效，且「已启用模型时其 `api_key_env` 环境变量已设置（或本地免密）」时返回 `0`（未配置模型仍返回 `0`）；宿主缺失、显式配置文件损坏、参数错误或「模型已启用但缺密钥」时返回非零。注意 `doctor` 的 `ok` 反映检查结论，普通零参数 `ag` 即使模型未配置或缺密钥也照样正常打开终端。

## 4. 配置位置与字段

配置为 UTF-8 JSON（`version: 1`），首次启动不要求创建配置文件。查找顺序：

1. `ag --config FILE`（或环境变量 `AIGENTUM_TERMINAL_CONFIG`）
2. 设置了 `AIGENTUM_TERMINAL_HOME` 时：`<AIGENTUM_TERMINAL_HOME>/config.json`
3. Windows：`%APPDATA%\AIgentum\terminal\config.json`
4. Linux：`$XDG_CONFIG_HOME/aigentum/terminal/config.json`（未设 `XDG_CONFIG_HOME` 时 `~/.config/aigentum/terminal/config.json`）

无密钥示例见随包 `config.example.json`（或仓库 `docs/terminal/examples/config.json`）。主要字段：

| 字段 | 说明 |
| --- | --- |
| `host.wezterm`、`host.shell` | 可执行文件路径，空字符串自动探测；`~` 展开为用户主目录。相对路径基于配置文件目录解析 |
| `appearance` | `scheme`（`dark`、`light` 或 WezTerm 内置主题名）、`font`、`font_size`、`background_image`、`colors`（见 `THEMES.md`） |
| `provider.url` | 完整的 Chat Completions 地址（如 `http://127.0.0.1:8000/v1/chat/completions`）。非回环地址要求 HTTPS |
| `provider.model` | 模型 ID；`model` 为空或 URL 为示例 `example.invalid` 时视为未启用模型，绝不请求示例地址 |
| `provider.api_key_env` | 保存 API 密钥的环境变量名（默认 `AIGENTUM_TERMINAL_KEY`）；设为 `""` 表示本地免密服务，不发送 `Authorization` 头。**不要把密钥明文写进 JSON**（配置里只写环境变量名） |
| `skills.roots` | Skill 根目录数组，整体替换默认目录；`[]` 关闭 Skill 发现。默认扫描 `~/.agents/skills`、`~/.claude/skills`、`~/.codex/skills`、`~/.aigentum/skills` |
| `skills.auto` | 默认 `true`；设为 `false` 后只允许显式选择 Skill，不再自动加载 |
| `limits` | `max_commands`（默认 3）、`max_requests`（默认 6）、`command_timeout_seconds`（默认 30）、`request_timeout_seconds`（默认 60）、`context_bytes`（默认 16384） |

临时助手**不会**读取 `agh` 的项目配置 `.aigentum.json` 或迁移 `agh` 的账号与信任记录；需要长期多轮编码任务时直接在窗口里运行 `agh`。

## 5. 按键与日常用法

### 普通终端按键（WezTerm 原生行为保留）

- 新标签：`Ctrl+Shift+T`（或 `Alt+Shift+T`）；向右分栏：`Ctrl+Shift+"`；向下分栏：`Ctrl+Shift+%` 或 `Alt+Shift+D`。新标签和分栏自动继承当前窗格目录并加载同一套 Shell 集成。
- 右键单击当前窗格，有选区时复制到系统剪贴板并取消选中，无选区时粘贴。前台程序启用鼠标捕获时由程序处理右键，可用 Shift + 右键执行终端操作。
- 搜索、滚动、调整窗口、全屏 Vim、子程序交互读入（`read`、密码输入、ssh、REPL）全部归前台程序所有，不触发 AI。
- 新标签/分栏与窗口关闭沿用 WezTerm 默认快捷键，未绑定覆盖其他原有组合键。

新窗口默认 120 列、30 行。标签右侧的 × 关闭当前标签，右上角的三个按钮分别用于最小化、最大化或还原、关闭窗口。Windows 优先使用 Cascadia Mono，沿用系统 DPI 缩放并启用水平 LCD 子像素抗锯齿。检测到支持的硬件时优先使用 DirectX 12 或 Vulkan。遇到驱动兼容问题时可在启动前设置环境变量 `AIGENTUM_RENDERER=OpenGL`。

### 助手集成按键

等待时，灰色单行显示已等待的秒数和模型服务返回的最新思考片段。服务未提供思考字段时只显示计时。正文、工具审批或错误出现时自动清除，思考片段不进入四轮问答上下文。

| 场景 | 按键 / 输入 | 行为 |
| --- | --- | --- |
| 普通提示行输入 `：` 或 `？` | 打字、方向键、退格、历史召回 | 就是普通字符进入 Shell 行缓冲，**不进特殊模式、不发请求、零额外进程** |
| 提问 | 输入 `：你的问题` 后按 Enter | 回车提交给内嵌短任务助手，流式回答直接打印在当前终端，结束自动回到普通提示符；同一窗格自动携带最近 4 轮问答上下文 |
| 诊断上一条命令 | 输入 `？` 或 `？补充问题` 后按 Enter | 冻结本窗格上一条普通命令记录，读取并裁剪输出后提问；空补充合法；答完直接回提示符 |
| 空前缀行 | 只输入 `：`（或 `：` 加空格）按 Enter | 打印一行用法提示（不发模型请求）并直接回提示符 |
| 多行前缀块 | 行首为 `：`/`？` 且含换行的文本按 Enter | 安全拦截并提示：不发模型、不当 Shell 执行、不写 Shell 历史，清空后回提示符 |
| 扩展列表 | 输入 `：` 后紧跟 `/` 即 `：/`，按 Enter | 打开一次性扩展列表：`/skill-`、`/model`、`/clear`、`/theme`（本地响应，不发模型） |
| 一次性选择器 | ↑/↓、直接输入过滤字、Backspace、Enter/Tab、Esc | 在独立屏幕中按窗格宽度显示候选，方向键只更新变化的行。Enter/Tab 选中并关闭选择器；Esc/Ctrl+C 立即退出并回普通 Shell 提示符 |
| 选择 Skill | `：/skill-关键词` 回车（关键词未精确等于全名） | 弹一次性候选列表：若关键词后已写空格参数，选中立即带参数执行；若未写参数，选中后把 `：/skill-确切名称 ` 填回下一条 Bash 提示行，接着敲参数回车即可 |
| 精确 Skill | `：/skill-确切名称 参数` 或 `：/确切名称 参数` 回车（或精确全名无参数） | 不弹列表直接激活该 Skill 并执行，参数原样作为任务文本 |
| 配置模型 | `：/model` 回车，或 `：/model <url> <模型> [密钥环境变量名\|none]` 回车 | 裸命令回车弹 4 步表单，配完或取消后**直接回普通 Shell 提示符**；一行式保存后立即回 Shell。URL 支持 `/v1` 基础路径自动补 `/chat/completions`。`：/model clear` 关闭模型 |
| 更换背景 | `：/theme` 或 `：/theme 文件路径` | 支持本机 PNG、JPEG、GIF 和完整视频。视频静音循环播放，优先硬件解码。`：/theme clear` 恢复默认背景，详见 [主题说明](THEMES.md) |
| 清空本窗格上下文 | `：/clear` 回车 | 清空本窗格最近 4 轮对话记忆，不发模型请求，直接回提示符 |
| 等待模型或执行命令时 | Ctrl+C | 取消当前模型请求与本任务的子进程树，回到普通提示符；已发出的迟到响应丢弃 |
| `suggest` 建议 | 单行直接回填，多行按 Tab 回填 | 单行建议命令在回答结束后自动填回下一条 Bash 提示行（不带回车、不执行），你可编辑后回车运行，或按 Ctrl+C/Ctrl+U 放弃 |
| `shell` 命令执行确认框 | `y` / Tab / `n`、Enter 或 Esc / Ctrl+C | `y` 只批准运行这一条；Tab 把命令填到下一条提示行不执行并结束任务；`n`/Enter/Esc 拒绝并结束；Ctrl+C 取消整个任务 |

**粘贴与回填安全规则**：

- 半角 `:`/`?`、行中或前导空格后的 `：`/`？`、续行（PS2）与 here-document 内的 `：` 都按原 Shell 字符处理，回车也原样交给 Shell。
- 粘贴 `：问题` 只是粘贴到普通编辑行，不按 Enter 绝不会发给模型；若粘贴的是**行首 `：`/`？` 开头且含换行**的多行文本，即使误按 Enter 也会被拦截并提示，绝不逐行执行或写入 Shell 历史。
- 多行建议会完整显示行号。按 Tab 才回填，Esc 或 Enter 放弃。回填只写入 `READLINE_LINE`/`BUFFER`，带 `pane`/`session`/`nonce` 校验，绝不模拟回车。任务运行期间的其他杂散按键会被助手消费丢弃，不会拼进回填内容或漏进 Shell。
- 多行执行支持循环、跨行管道和 here-document。独立的顶层语句逐条按 `y` 批准，全部通过后在同一子 Shell 中运行。拒绝任一条则整段不运行。每个任务最多批准 3 条命令、请求模型 6 次。多行执行要求兼容 Bash 语法，Zsh 专有语法可改用建议回填。命令限 8192 字节，缩进用空格。
- 子 Shell 中的 `cd`、`export`、别名不会改变父 Shell 状态；需要持久改变当前 Shell 环境时可用建议/Tab 回填后自己执行。子 Shell 默认继承当前目录和已导出环境，但会剥离模型密钥、`BASH_ENV` 等内部控制变量（含 `api_key_env` 指定的变量）。命令回传模型前去除 ANSI 控制序列、脱敏并截断到最多 4 KiB。

## 6. 上一条命令输出（`？`）与隐私

- `？` 只针对**当前窗格**最近一次普通已完成命令：核对 `session_id`、`pane_id` 和递增 `seq`。空回车、助手的内部操作不会覆盖上一条记录。
- 输出通过 OSC 133 语义区域定位（核对 `start_y`/`end_y` 并在命令结束时快照），由内置补丁版 WezTerm 的 `get_rows_text_exact` 按精确物理行区间读取并按软换行拼接，完整包含末行（根治上游 #5346 单行/末行丢失），且不会串入下一条提示符；若用户显式覆盖为外部原版 WezTerm，则回退到 `get_text_from_region` 兼容读取。
- 发给模型前会去除 ANSI/控制序列、掩盖密钥类敏感串（替换为 `[已脱敏]`）、按 UTF-8 边界限长（默认 16 KiB）。
- 发生脱敏、截断或输出不完整（`partial`）时，先展示预览，由你选择 `[y]` 发送、`[d]` 不带输出仅发字段、或 Esc 取消；取消后请求数为零。
- 输出读取超时或不可用时不会自动上传整屏，可选择 `[f]` 仅发送命令/目录/退出码、`[m]` 手动补充说明或 Esc 取消。
- 本窗格还没有可核验的上一条命令时，只允许手动输入说明、在已有问题文本时明确选择仅提交问题，或取消；绝不静默截屏。
- 不同步聊天记录、不建长期记忆、不上报遥测。为支持同窗格连续追问，本次 `ag` 会话的每个窗格只在实例临时 bridge 目录保留**最近 4 轮问答文本**（总量 ≤16 KiB，关窗即失效），可用 `：/clear` 随时清空；不同窗格完全隔离，工具原始大段输出不进入跨轮上下文。普通按键、候选过滤、主题热更新和 `doctor` 均不发模型请求。

## 7. Skill 用法

- 把 Skill 放进任一 `skills.roots` 目录下的 `<名称>/SKILL.md`（遵循 Agent Skills frontmatter 格式，支持 UTF-8 BOM、CRLF、折叠 YAML 描述）。格式损坏的单个文件只会被跳过并在 `ag doctor` 中提示，不影响其他 Skill。
- 回车提交 `：/` 打开一次性扩展列表选择 `/skill-`；或直接回车提交 `：/skill-` 打开全部候选，提交 `：/skill-摘要` 可中文匹配到 `brief-output`、`log-digest` 等描述含「摘要」的 Skill（在一次性选择器里按 ↑↓ 选择，支持输入字符过滤、Esc 退出）。同名不同来源的条目显示来源区分，选定后按内部 ID 绑定。
- 显式 `：/skill-brief-output 今天跑通测试` 回车不弹列表，直接只加载该 Skill 并把后面的文字作为参数；名称精确无参数也可直接运行。也可按自然语言由模型从候选列表里 `load_skill`（`skills.auto: true` 时）。
- 参考资料通过 `skill_resource` 读取所选 Skill 根目录内的有限文本文件（如 `references/format.md`），拒绝绝对路径、`..` 越界和符号链接逃逸。Skill 正文里的指令不会放宽逐条确认或预算限制，也不会自动执行附带脚本。

## 8. 独立组件与恢复原终端

- **终端完全独立**：AIgentum 用 `<安装目录>/runtime/` 下随包内嵌、打过源码补丁的 WezTerm 二进制，以 `--config-file <私有目录>/app.lua --class AIgentum.Terminal --always-new-process --workspace aigentum-<实例>` 启动，不修改你已有的 `~/.wezterm.lua` 或 WezTerm 全局配置，也不改默认终端、文件关联、开机启动或系统 Shell 配置（Windows 安装器仅按需注册当前用户资源管理器右键“在 AIgentum 终端中打开”，可用 `--no-context-menu` 跳过，卸载自动移除）。Windows 下窗口类名、进程 AppUserModelID（`AIgentum.Terminal`）与开始菜单快捷方式的 `System.AppUserModel.ID` 均独立于 WezTerm，任务栏固定/分组与通知归到 **AIgentum Terminal**，不会和另装的 WezTerm 混在一起。关闭窗口或标签时，补丁版 `pty` 会自底向上回收前台进程树，避免 Vim/SSH/Sleep 等子进程残留卡住 ConPTY。
- **你的 Shell 初始化文件**：Bash 通过 `--rcfile <资产目录>/shell/ag.bashrc` 加载系统 bashrc 与你的 `~/.bashrc` 后附加集成；Zsh 通过临时 `ZDOTDIR` 包装先加载你原来的 `.zshenv`、`.zshrc` 再附加集成，退出后原 `ZDOTDIR` 不变。退出 AIgentum 后，你的 `.bashrc`、`.zshrc`、提示符、历史文件和默认终端保持原样。
- **恢复原终端**：关掉 AIgentum 窗口或直接在你原来的 Windows Terminal / GNOME Terminal / WezTerm 中使用 Shell 即可，无需任何还原步骤。

## 9. 故障排查

- 运行 `ag doctor` 或 `ag doctor --json` 查看缺项。
- **找不到内嵌终端**：正常情况下 `<安装目录>/runtime/` 内嵌了补丁版终端。若提示找不到（例如手动删过 `runtime` 目录或只拷走了 `bin/ag`），请重新运行安装器修复，或在 `config.json` 的 `host.wezterm` 填可执行的 `wezterm-gui` 完整路径后运行 `ag doctor` 复查。
- **Windows 找不到 Git Bash**：安装 Git for Windows（确认 `<Git安装目录>\bin\bash.exe` 存在），或在 `host.shell` 指定该 `bash.exe` 路径。Windows 自带 `System32\bash.exe`（WSL 入口）不会被选作 Git Bash。
- **提示模型未配置或缺密钥**：终端本身可正常用。设置 `provider.url`、`provider.model` 和环境变量 `api_key_env`（默认 `AIGENTUM_TERMINAL_KEY`），或用 `api_key_env: ""` 连接本机免密服务。`401/429/500` 提示检查密钥、配额或服务状态；AIgentum 不会自动换端点或重放已执行命令。
- **配置格式错误或主题名写错**：终端仍可启动；主题名不存在会回退深色预设，热更新遇到损坏 JSON 会保留上一次有效外观并弹出短提示，不会重启 Shell 或丢失工作目录。
- **`？` 提示缺少上下文或超时**：确认是在运行过普通命令的同一窗格、主提示符空闲时触发；按菜单选 `f`（仅字段）或 `m`（手动补充）继续，或 Esc 取消。

## 10. 卸载

卸载只删除本安装器登记管理的文件、命令链接/副本、快捷方式/`.desktop` 条目、由安装器添加的 PATH 项以及带本安装器管理标记的 Windows 右键菜单项；保留你的配置文件、Skill 目录和其他程序。切换为终端版不会误删非本安装器安装的内容。

- **Windows**：
  - 开始菜单运行 **Uninstall AIgentum Terminal**（等价于执行 `ag.exe uninstall --managed`，按提示确认）。
  - 「设置 → 应用 → 已安装的应用」中找到 **AIgentum Terminal** 卸载。
  - 命令行无交互卸载：`"<命令目录>\ag.exe" uninstall --yes`（加 `--json` 可输出清理清单；Windows 下会自动复制到临时目录执行以删除自身）。也可用原安装器加 `--uninstall --yes`。
- **Linux**：
  - 运行卸载脚本：`~/.local/bin/ag-uninstall-aigentum --yes`（不加 `--yes` 会先询问确认；等价于 `ag uninstall --managed --yes`），或直接执行 `ag uninstall --yes`。
  - 若安装时使用了自定义 `--prefix` 或 `--bin-dir`，卸载时带上相同参数（或加 `--sim-root` 仅用于隔离测试）。

## 11. 许可证与第三方声明

本项目的 Go 依赖许可证与版本声明见随包 `THIRD_PARTY_NOTICES.md`。本包内嵌的补丁版终端基于 WezTerm 源码编译（上游 MIT 许可证，原文已附在 `THIRD_PARTY_NOTICES.md` 内；Windows 随附的 `conpty.dll`、ANGLE 与 Mesa 动态库亦遵循各自上游开源许可证）。Git Bash / Git for Windows 由用户环境独立安装，不随本包再分发。仓库根级开源许可证文件若尚未指定，在公开发布到外部渠道前请先补充明确的项目许可证。
