# AIgentum 终端选型与交互验证

调研日期为 2026-12-22。目标平台是 Windows 和 Linux，macOS 沿用跨平台设计，单独验收。本文记录技术调研，不改变当前 Go 程序。

**建议先用原版 WezTerm、独立配置和 Bash / Zsh 行编辑扩展做原型。** 用户从 AIgentum 入口启动一个正常的终端窗口。主题和字体交给终端处理，只有显式求助才调用模型。原型阶段可以依赖本机安装的 WezTerm。独立安装包的分发方式留到验证后决定。

选择依据是中文输入完整性、输出边界、全屏程序兼容、主题及维护成本。发布时间只用来定位具体版本的问题。若现有扩展无法实现光标旁的候选菜单或可靠的命令捕获，再评估小范围上游补丁和 Tabby 插件。

## 相似产品和前例

| 先例 | 已有能力 | 对 AIgentum 的启发 |
| --- | --- | --- |
| [Betty](https://github.com/pickhardt/betty)（[2015 年已有交互包装](https://gist.github.com/rshipp/fffd6ab4ff53a3410939)） | 用英语短语查找并运行常用命令 | 忘记具体参数时，用户希望留在当前窗口 |
| [The Fuck](https://github.com/nvbn/thefuck) | 按规则纠正上一条失败命令，支持确认 | 保留简短的事后求助入口 |
| [Warp AI Command Search](https://www.warp.dev/blog/story-behind-ai-command-search) | 2022 年 4 月上线自然语言转命令 | 命令回填即可解决大量问题 |
| [GitHub Next Copilot CLI](https://githubnext.com/projects/copilot-completions-cli/) | 2023 年 3 月的预览用 `??`、`git?`、`gh?` 区分查询 | 半角 `??` 当时用于通用命令生成，和我们的全角 `？` 语义不同 |
| [ShellGPT](https://github.com/Cloude-Labs/shell_gpt#shell-integration) | Bash、Zsh 中通过快捷键替换当前编辑行 | 优先把命令交回用户编辑 |
| [wut](https://github.com/shobrook/wut) | 在 tmux 或 screen 会话里解释上一次输出 | 最接近 `？` 的单一用途工具 |
| [AI Commander for WezTerm](https://github.com/dimao/ai-commander.wezterm) | 用快捷键提问、生成命令、选择输出作为上下文并回填 | 轻量交互最接近。README 里的默认示例使用 Alt+Shift+X |
| [Warp 当前能力](https://www.warp.dev/warp-ai) | [携带最近命令块](https://docs.warp.dev/agents/local-agents/active-ai/)，[自动发现全局 Skill 并支持斜杠菜单](https://docs.warp.dev/agents/capabilities/skills/) | 功能重叠最多。仅仅加入 Skill 很难形成差异 |
| [Tabby Pilot](https://github.com/Hanmo123/TabbyPilot) | 侧栏聊天与操作确认 | 可参考终端插件结构，首版无需常驻聊天面板 |

本次查到的项目中，未发现默认同时采用全角 `：` 和 `？` 做这两个动作的现成终端。检索不能证明首创，也不能仅凭已有项目数量估算需求规模。建议用真实日常任务比较从忘记命令到回填所需的操作次数、误触和等待时间。

## 实验结果

### 中文标点是谁处理的

**原版 WezTerm 没有这两个 AI 模式。** 实验在临时 Git Bash 启动文件中用 Readline 的 `bind -x` 绑定标点，查看 `READLINE_LINE`，只在编辑缓冲区为空时发出测试信号。通过 [WezTerm 用户变量事件](https://wezterm.org/config/lua/window-events/user-var-changed.html)观察信号，并用 [pane:send_text](https://wezterm.org/config/lua/pane/send_text.html) 回放固定文本。没有修改用户的 Bash 启动脚本、WezTerm 配置或调用模型。

| 输入 | Windows 实测 | 设计含义 |
| --- | --- | --- |
| `：/生图`、`？为什么` | 各收到一次对应的信号，中文编辑行完整 | 可以先在行编辑器里处理入口 |
| `echo ：` | 原文保留，无信号 | 普通命令不受影响 |
| 已有内容后移动到行首再插入标点 | 单独的 Readline 测试显示原缓冲区仍有内容 | 用缓冲区状态判断，避免只看光标列号 |
| 括号粘贴整段 `：粘贴` | 原文保留，逐键绑定没有触发 | 建议粘贴时不发请求，提交前识别前缀并提示，避免误送 Shell |
| Git 自带 Vim 全屏编辑 | 向测试缓冲区输入并写回 `VIM_TEST_START：？中文`，没有多出标点信号 | 让前台程序掌握输入。只看备用屏幕状态仍无法覆盖密码提示等普通程序 |

这里模拟了已经提交的 Unicode 文本。尚未验证 Windows 微软拼音、Linux IBus / Fcitx、macOS 输入法的预编辑、候选框定位、退格和切换焦点。也未验证所有终端程序。真实交互还要区分续行、here-document、历史回填、Ctrl+C、Esc 和多行粘贴。

### 字符与配色

在同一 WezTerm 窗口中逐行输出测试串，用 `pane:get_cursor_position()` 读取从第 0 列开始的输入结束位置。下面测到的是光标移动的单元格数，无法据此判断字体缺字、渲染清晰度或选区的像素级对齐。

| 文本 | 占用列数 | 检查项 |
| --- | ---: | --- |
| `A中文：？` | 9 | 中文和全角标点各占两列 |
| `A中B` | 4 | 中英文混排 |
| `Aé` | 2 | e 后接 U+0301 组合重音 |
| `A🙂` | 3 | 普通 Emoji |
| `A👨‍👩‍👦` | 3 | 多个码点由零宽连接符组成一个字形 |

进程运行时把临时 Lua 配置中的前景色和背景色从深色方案换成浅色方案。`window:effective_config()` 记录到背景色从 `#152030` 变为 `#f2eee8`，测试脚本继续输出，未重启 Shell。

### 为什么要实测上一条错误

Windows 便携版 [WezTerm 20240203-110809-5046fc22](https://github.com/wezterm/wezterm/releases/tag/20240203-110809-5046fc22) 的 ZIP 已对照官方 SHA-256。使用无个人配置的 Git Bash 5.2.37、隐藏窗口和固定的 OSC 133 控制序列，生成一段三行输出和一段单行中文错误。分区坐标和屏幕文本都正确，但 Lua 读取不完整。

| 分区 | 屏幕文字 | 原始区域读取 | 调试时把结束行加一 |
| --- | --- | --- | --- |
| 三行输出 | 含末行 `third-line` | 缺最后一行 | 三行完整 |
| 单行输出 | `one line 你好：？` | 空串 | 整行完整 |

三次复现结果一致。为排除模拟文本造成的偏差，又在独立交互式 Bash 中执行了 `ls -- ./aigentum-fixture-does-not-exist`。通过 PS1、PS0、PROMPT_COMMAND 标记边界，得到退出码 2。原始读取为空，使用 `pane:get_text_from_region(z.start_x, z.start_y, 0, z.end_y + 1)` 得到了完整的单行报错，未带入下一个提示符。

上游有同样症状的 [issue #5346](https://github.com/wezterm/wezterm/issues/5346)。开发分支尚未实测。**不要把结束行加一写成全版本规则**，修过的版本可能带入下一条提示符。应对选定版本做能力测试，遇到不完整或不明确的边界时允许用户预览、手动选区，不能默认改发整屏。

复现脚本为 [wezterm-probe.ps1](./wezterm-probe.ps1)，需要 Windows、PowerShell 7、已安装的 Git Bash 和可信的 WezTerm 可执行文件。在仓库根目录运行以下命令，按需调整程序路径。

```powershell
./docs/research/wezterm-probe.ps1 -WezTermGui 'C:\Program Files\WezTerm\wezterm-gui.exe' -Runs 3
```

脚本仅测试受控终端输出和启动指标，标点与 Vim 试验另行执行。每轮写入独立临时目录，保留 `zones.json` 供核对。若原始输出已完整，`RawComplete` 应为 True。扩展范围仅用于比对。

| 轮次 | 启动至 Bash 写入标记 | GUI 工作集 | GUI 私有字节 |
| --- | ---: | ---: | ---: |
| 1 | 540 ms | 112.7 MiB | 158.7 MiB |
| 2 | 553 ms | 112.9 MiB | 158.4 MiB |
| 3 | 491 ms | 112.6 MiB | 157.9 MiB |

同机此前已启动过应用。计时包含创建进程、终端初始化和启动 Bash 的开销，约每 10 ms 检查一次标记，随后约 1.9 秒采样 GUI 单进程。没有清理文件缓存，未测可见窗口首帧、完整进程树、模型延迟或 Linux 性能。工作集与私有字节不可相加。

### 与 Tabby 同机对照

另用 [Tabby v1.0.238](https://github.com/Eugeny/tabby/releases/tag/v1.0.238) Windows x64 便携版复测，ZIP 已比对 GitHub 发布页 SHA-256。使用独立配置，关闭欢迎页、分析、更新和标签恢复，启动隐藏窗口，指定同一 Git Bash、同一输出样例与同一计时方法。此项另行执行，没有包含在 WezTerm 脚本里。

| 轮次 | 启动至 Bash 写入标记 | Tabby.exe 进程数 | 工作集之和 | 私有字节之和 |
| --- | ---: | ---: | ---: | ---: |
| 1 | 2971 ms | 5 | 633.7 MiB | 496.9 MiB |
| 2 | 2148 ms | 5 | 635.2 MiB | 498.4 MiB |
| 3 | 2130 ms | 5 | 637.6 MiB | 500.9 MiB |

两组启动时间中位数分别为 WezTerm 540 ms、Tabby 2148 ms。私有字节中位数约为 158.4 MiB 和 498.4 MiB。Tabby 第一轮使用新配置，WezTerm 已有启动记录，第二和第三轮仍有明显差距。两组都排除 Bash 和 OpenConsole。多进程工作集求和会重复统计共享页，比较时优先看私有字节。这个结果支持先测 WezTerm，不能外推到所有系统和交互负载。

还在 Tabby 解压后的 `resources/extras/clink` 中确认了 Clink 的 EXE、DLL 和 GPLv3 许可文件，发行包根目录另有 Electron、Chromium 声明。

### Skill 检索

本机用户级 `~/.agents/skills/*/SKILL.md` 有 27 项。Python 3.13 和 PyYAML 6.0.2 只解析 YAML 头部，连续六次耗时 18.7–20.4 ms，不含解释器启动。这验证了小规模本地检索的可行性。描述内含反例和排除条件，单纯按子串匹配会产生误报。

- 首次 `：/` 展开候选，在本地匹配名称和描述。Tab 填入、上下键选择、Esc 收起。选中后可继续加参数，操作候选时不调用模型。
- 允许配置用户级 Skill 目录，重点兼容 `~/.agents/skills`。同名项展示来源。编辑后刷新索引，不复制用户的 Skill 到发行包。
- 选择或自动识别后才读取完整说明和必要资源。候选只展示名称和简短概要，不能因为发现某个 Skill 就执行它的脚本。[Agent Skills 客户端建议](https://agentskills.io/client-implementation/adding-skills-support)

## 工程选型

| 维度 | WezTerm | Tabby |
| --- | --- | --- |
| 核对的开发提交 | [d3ea91de](https://github.com/wezterm/wezterm/commit/d3ea91de7c80dbf1d4833c1e636ca4c9efe42630)，2026-12-21 | [4f0654da](https://github.com/Eugeny/tabby/commit/4f0654da4b95ed5b68a34abd09e15d268535c82d)，2026-12-02 |
| 发行版本 | [稳定版](https://github.com/wezterm/wezterm/releases)与开发提交相距较远 | [v1.0.238](https://github.com/Eugeny/tabby/releases/tag/v1.0.238)，2026 年 10 月 |
| 输入链路 | [单字符与组合文本分流](https://github.com/wezterm/wezterm/blob/d3ea91de7c80dbf1d4833c1e636ca4c9efe42630/wezterm-gui/src/termwindow/keyevent.rs#L723-L786)，[粘贴单列](https://github.com/wezterm/wezterm/blob/d3ea91de7c80dbf1d4833c1e636ca4c9efe42630/mux/src/pane.rs#L243-L245) | [xterm.js onData](https://github.com/Eugeny/tabby/blob/4f0654da4b95ed5b68a34abd09e15d268535c82d/tabby-terminal/src/frontends/xtermFrontend.ts#L182-L187) 和 [会话中间件](https://github.com/Eugeny/tabby/blob/4f0654da4b95ed5b68a34abd09e15d268535c82d/tabby-terminal/src/session.ts#L34-L67) 可观察收发 |
| 命令边界 | [Bash / Zsh 集成](https://github.com/wezterm/wezterm/blob/d3ea91de7c80dbf1d4833c1e636ca4c9efe42630/assets/shell-integration/wezterm.sh#L464-L506) 可标记输入、输出和退出状态 | [OSC 处理器](https://github.com/Eugeny/tabby/blob/4f0654da4b95ed5b68a34abd09e15d268535c82d/tabby-terminal/src/middleware/oscProcessing.ts#L15-L17) 列出的处理集合不含 133，需另做命令分区接入 |
| 候选界面 | [InputSelector](https://wezterm.org/config/lua/keyassignment/InputSelector.html) 有模糊搜索和回调，属于覆盖层。光标旁实时菜单尚未验证 | 插件可以用前端组件开发浮层，仍需解决窗口缩放、焦点和输入法竞争 |
| 构建 | [Rust MSVC、Strawberry Perl、递归子模块](https://wezterm.org/install/source.html)，Linux 需系统依赖 | [CI](https://github.com/Eugeny/tabby/blob/4f0654da4b95ed5b68a34abd09e15d268535c82d/.github/workflows/build.yml) 用 Node 22、Yarn，另有 Electron 和原生 node-pty 等依赖 |

本机已有 Rust MSVC 工具链和 VS 2022 Build Tools，未在 PATH 找到 Strawberry Perl。Node 为 24，未找到独立 Yarn。没有为调研切换全局工具链或完整编译两个项目。

**自定义主题建议直接沿用现有能力。** WezTerm 支持[内置及自定义配色](https://wezterm.org/config/appearance.html)、[字体回退](https://wezterm.org/config/lua/config/font.html)和[配置热重载](https://wezterm.org/config/files.html)。普通提示符保持 Shell 原样。AI 输入状态用符号和主题强调色共同标识，避免只靠颜色区分。浅色、深色、用户覆盖色都要检查光标与候选项对比度。无需重做排版器或主题商店。

## 开源发行检查

这是对锁定源码和部分原生依赖的抽查。开源应用也要满足每个随包组件的再分发条件。没有对最终安装包进行穷尽审计，未给 AIgentum 指定许可证。

| 范围 | 已核对事实 | 建议处理 |
| --- | --- | --- |
| [WezTerm](https://github.com/wezterm/wezterm/blob/d3ea91de7c80dbf1d4833c1e636ca4c9efe42630/LICENSE.md) 和 [Tabby](https://github.com/Eugeny/tabby/blob/4f0654da4b95ed5b68a34abd09e15d268535c82d/LICENSE) 主体 | MIT | 复用代码时保留版权声明和完整许可文本，独立使用自己的品牌 |
| WezTerm 字体与 [ANGLE](https://github.com/wezterm/wezterm/tree/d3ea91de7c80dbf1d4833c1e636ca4c9efe42630/licenses) | 多款字体为 [OFL 1.1](https://openfontlicense.org/open-font-license-official-text/)，库有独立声明 | 随包带上各自版权及协议，修改字体时检查保留名称 |
| WezTerm 的 libssh | [GUI 引用](https://github.com/wezterm/wezterm/blob/d3ea91de7c80dbf1d4833c1e636ca4c9efe42630/wezterm-gui/Cargo.toml#L102) 的 [SSH 模块](https://github.com/wezterm/wezterm/blob/d3ea91de7c80dbf1d4833c1e636ca4c9efe42630/wezterm-ssh/Cargo.toml#L12-L37) 默认包含 libssh-rs。核对 [libssh-rs-sys 0.2.8 源码包](https://static.crates.io/crates/libssh-rs-sys/libssh-rs-sys-0.2.8.crate) 与锁文件校验值，内置 C 库带 LGPL 2.1 文本，构建配置包含静态编译 | 若再发行静态链接的产物，按 [LGPL 2.1 第 6 条](https://opensource.org/license/lgpl-2-1) 核实对应源码、修改与重新链接途径。可评估只保留其他 SSH 后端，须验证最终依赖图 |
| WezTerm 的 Cairo | [构建脚本](https://github.com/wezterm/wezterm/blob/d3ea91de7c80dbf1d4833c1e636ca4c9efe42630/deps/cairo/build.rs#L209) 编译内置 Cairo，[库许可](https://github.com/wezterm/wezterm/blob/d3ea91de7c80dbf1d4833c1e636ca4c9efe42630/deps/cairo/cairo/COPYING) 允许 LGPL 2.1 或 MPL 1.1 | 记录所选路径并履行对应义务，不能只看 Rust 包装层 |
| Tabby 的 Clink | [打包配置包含 extras](https://github.com/Eugeny/tabby/blob/4f0654da4b95ed5b68a34abd09e15d268535c82d/electron-builder.yml#L39-L41)，其中 [Clink 为 GPLv3](https://github.com/Eugeny/tabby/blob/4f0654da4b95ed5b68a34abd09e15d268535c82d/extras/clink/LICENSE) | 单独聚合不自动使全项目变成 GPL。若再发行，核对 GPLv3 第 5、6 条及对应源码。无需增强 CMD 时可剔除组件并调整默认配置 |
| [Git for Windows](https://gitforwindows.org/faq.html#licenses) | Bash、Git 等各有许可 | 原型调用用户已有的 Git Bash，不将整套工具链复制进发行包 |
| [Warp](https://github.com/warpdotdev/warp#licensing) | warpui 与 warpui_core 是 MIT，其余主体是 AGPLv3 | 调研交互，不引入主体代码。若改变方向，另核查源码和网络交互条款 |

WezTerm 该提交的 Cargo.lock 含 752 个注册表包记录、2 个 Git 包记录和 67 个本地记录。其中仅 136 个注册表记录在本机缓存匹配到版本，不能据此推断其他依赖的许可。锁文件包含潜在开发和跨平台依赖，并非实际分发清单。正式发布时按平台核对链接产物、原生库、子模块、主题、图标、字体和安装器，保存版本、哈希、许可证文本与对应源码入口。

## 原型验收顺序

1. 无模型配置也能使用正常终端。检查中文、Emoji、组合字符、宽度有歧义的符号、软换行、拖选复制、粘贴、缩放、Vim 和其他交互式程序。优先在 Windows + Git Bash 和 Linux + Bash / Zsh 跑同组样例。
2. 在独立启动配置中加入行编辑扩展。输入 `：` 切换模式，删除前缀立即恢复。行中、应用输入和粘贴不自动提交。输入 `：/` 时就能浏览全局 Skill，Tab 只补全。无法精确定位候选框时先测覆盖层是否可接受。
3. `？` 只附带当前窗格上一条已完成命令的必要信息。终端常把标准错误与普通输出合并，不能声称能无损分出 stderr。检查单行、换行、进度条覆盖、无尾换行、无输出、大日志、取消、无效标记和跨窗格串扰。缺少上下文时明确告知，敏感内容先预览、脱敏、限长。
4. 模型只在用户提交时启动短任务。普通提问给简短答案，命令默认回填。用户要求运行时，验证工作目录、已激活虚拟环境和 Shell 状态，可能破坏数据的操作先确认。终端输出和 OSC 信号可由程序生成，不能单独作为执行或上传授权。
5. 若不改上游也能通过以上验证，继续维护独立扩展和入口。若必须改终端，先记录无法解决的具体用例，再比较小补丁和 Tabby 插件成本。
