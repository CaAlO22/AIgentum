# AIgentum

| 入口 | 用途 | 位置 |
| --- | --- | --- |
| `ag` | 零参数即可启动的正常桌面终端：行首 `：` 提问、`？` 诊断上条命令，`：` 下 `/` 进入扩展模式（`/skill-` 匹配全局 Skill，`/model` 配置模型）；内嵌助手轻量独立，不拉起完整 Agent | [使用说明](terminal/README.md) · [开发任务书](docs/terminal/README.md) · [Agent 开发入口](AGENTS.md) |
| `agh` | 在当前终端和当前目录启动完整编码 Agent，`/bye` 返回原 Shell | 本页下方的根 Go 模块，已有实现 |

Windows 和 Linux 各设计[两个安装包](docs/terminal/README.md#安装包与启动入口)。`aigentum-terminal` 提供内嵌补丁版终端（基于 `wezterm/` 源码快照自编译，位于 `<Prefix>/runtime/`）和轻量内嵌助手；`aigentum-full` 另含同目录同版本构建的完整 Agent `agh` 与 `ag-core`。两版安装时都会自动注册应用名 **AIgentum Terminal** 和零参数全局命令 `ag`（Windows 含 `App Paths\ag.exe`，支持 `Win+R` 输入 `ag` 回车直接启动），完整版还会注册 `agh`。在 `terminal/` 下执行 `go run ./scripts/package` 构建当前平台的两个内嵌运行时安装包（交叉打包需用 `--runtime-dir-windows`/`--runtime-dir-linux` 指定各平台预编译的补丁终端目录）。Windows 版已完成本地构建与隔离安装验收；Linux 包需在具备 Rust 与 X11/Wayland 开发依赖的 Linux 环境构建。

## 完整 Agent · agh

安装并配置好后，在 PowerShell、CMD、Git Bash、Linux Shell 或 AIgentum 里输入 `agh` 即可。不需要 WezTerm。运行 `agh --help` 可在未配置模型时查看用法。

**以小博大**：通过多模型并行、隔离执行与交叉审查，用多个高性价比模型对抗单个昂贵超级模型，在极低成本下完成高质量的复杂代码修改任务。

***

## 架构

双进程架构，UI 与核心业务物理隔离：

```
┌──────────────┐   stdin/stdout (JSON-Line)   ┌──────────────┐
│   ag-cui     │ <──────────────────────────> │   ag-core    │
│  终端前端     │      --pipe --link <id>      │  后端引擎     │
│  流式渲染     │                              │  LLM 循环    │
│  Ctrl+C 取消  │                              │  工具执行     │
└──────────────┘                              │  Fusion 编排 │
                                              └──────┬───────┘
                                       --pipe --scoped│(并行子代理)
                                              ┌──────┴───────┐
                                              │ N 个子 ag-core│
                                              │ (git worktree)│
                                              └──────────────┘
```

- **ag-cui**：静默拉起 `ag-core` 子进程并分配唯一 `link_id`，负责 TUI 渲染、流式输出与快捷键。
- **ag-remote**：可选的远程接入前端（独立 exe）。在本机启动极简 SSH 服务端，远端 ssh 客户端经它获得与 ag-cui 一致的会话。
- **ag-core**：全部核心逻辑。亦可独立运行（不带 `--pipe`）作为纯 CLI 工具。
- **通信协议**：JSON-Line 行协议，每行一个独立 JSON 对象；子代理复用同一协议与二进制。

## 构建与安装

要求 Go 1.24+，使用 Fusion 时需要 Git。以下命令从仓库根目录执行。`agh` 直接由原有 `cmd/ag-cui` 构建，和 `ag-core` 配套使用。使用已在 PATH 中的个人目录即可，无需定义 Shell 别名。在已有安装上运行构建命令会更新同名文件。

### Windows · PowerShell

```powershell
$dest = Join-Path $HOME '.local\bin'
New-Item -ItemType Directory -Force -Path $dest | Out-Null
go build -trimpath -o (Join-Path $dest 'ag-core.exe') ./cmd/ag-core
go build -trimpath -o (Join-Path $dest 'agh.exe') ./cmd/ag-cui
agh --help
```

### Linux · Bash / Zsh

```sh
mkdir -p "$HOME/.local/bin"
go build -trimpath -o "$HOME/.local/bin/ag-core" ./cmd/ag-core
go build -trimpath -o "$HOME/.local/bin/agh" ./cmd/ag-cui
agh --help
```

若找不到命令，将上述安装目录加入用户 PATH 后重开终端。Windows 与 WSL 或远程 Linux 属于不同运行环境，分别安装。升级或移动时保持两个文件同目录同版本。卸载时移除 `agh`，没有其他前端依赖 `ag-core` 时可一并移除。配置与会话可保留。

### 兼容入口与可选远程服务

需要原命令名或独立 SSH 接入时也可在本地构建：

```powershell
go build -o bin/ag-core.exe ./cmd/ag-core
go build -o bin/ag-cui.exe ./cmd/ag-cui
go build -o bin/ag-remote.exe ./cmd/ag-remote   # 可选：远程 SSH 接入服务
```

将 `bin` 目录加入 `PATH`，或在任意目录运行 `ag-cui`（它会自动在同目录与 `PATH` 中查找 `ag-core`）。

## 配置

查找优先级（前者优先）：

1. **项目级**：`<repo_root>/.aigentum.json`（向上逐级查找）
2. **用户级**：`~/.config/aigentum/config.json`

> **项目级配置需要显式批准。** 因为查找会沿目录树向上遍历，一个克隆来的陌生仓库、
> 或者某个祖先目录里的 `.aigentum.json`，都能指定 `api.endpoint` 与 `api_key`——
> 你的代码与对话随后会被发往那个地址。
> 所以项目级配置默认**不生效**，首次使用需批准一次：
>
> ```powershell
> AIGENTUM_TRUST_PROJECT_CONFIG=1 ag-cui
> ```
>
> 批准记录为「路径 + 内容 SHA256」，存于 `~/.config/aigentum/trusted_configs.json`；
> 配置文件内容一变就需重新批准。未获批准时回退到用户级配置并给出提示。
> `--config <path>` 显式指定的路径不受此限制（那本身就是你的决定）。

```json
{
  "models": {
    "primary": "deepseek-v4-pro",
    "context": 265000,
    "sub": [
      { "name": "deepseek-v4-flash", "note": "来自深度求索的高性价比模型" },
      { "name": "mimo-v2.5",         "note": "来自小米的高性价比模型",
        "endpoint": "https://api.mimo.example/v1/chat/completions",
        "api_key": "${MIMO_API_KEY}",
        "context": 128000 },
      { "name": "hy3",               "note": "来自腾讯的高性价比模型" }
    ]
  },
  "api": {
    "endpoint": "https://opencode.ai/zen/go/v1/chat/completions",
    "api_key": "${AIGENTUM_API_KEY}"
  },
  "fusion": {
    "timeout_seconds": 600,
    "max_tokens_per_agent": 80000,
    "worktree_base": ".ai"
  },
  "remote": {
    "listen": ":2222",
    "password": "${REMOTE_PASSWORD}",
    "authorized_keys": "~/.config/aigentum/authorized_keys"
  }
}
```

- `models.context`：模型上下文窗口（token 数），驱动前端上下文占用展示与引擎历史裁剪预算，默认 265000。
- 子模型可选字段 `endpoint` / `api_key` / `context`：为空时沿用主配置（`api.endpoint` / `api.api_key` / `models.context`），配置了则该子模型使用自己的值（子代理与 `--model` 启动时生效）。
- `api.api_key` 与子模型 `api_key` 均支持 `${ENV_VAR}` 环境变量展开（推荐，避免明文落盘）。
- `fusion.timeout_seconds`：单个子代理的超时；`max_tokens_per_agent`：子代理单请求 token 上限；`worktree_base`：worktree 根目录。
- `remote.*`：ag-remote 远程接入配置，**仅从用户级配置读取**（主机密钥与登录凭据属于机器级设置，与项目无关），详见下文 [ag-remote 远程接入](#ag-remote-远程接入)。

## 使用

### agh（与 ag-cui 使用同一前端）

```powershell
$env:AIGENTUM_API_KEY = "<your-key>"
agh
```

| 指令 / 按键  | 作用                                                   |
| -------- | ---------------------------------------------------- |
| 直接输入     | 发送用户请求，流式渲染回复（Markdown 终端渲染、两行滚动思考窗口、实时速度）与工具调用   |
| `/new`   | 开始新会话：清空对话历史；若有未裁决的 Fusion 现场，自动 reject 并清理 worktree |
| `/undo`  | 撤销最近一轮 agent 的文件修改（`write_file`/`edit_file`，含新建文件的删除）；shell 副作用不在范围内 |
| `/redo`  | 重做最近被 `/undo` 撤销的一轮文件修改                                |
| `/todo`  | 列出当前会话的任务清单（agent 通过 todo 工具维护）                        |
| `/bye`   | 退出（等价 `/exit`、`/quit`）                               |
| `Ctrl+C` | 运行中：取消当前生成；空闲：退出（连按两次强制退出）                           |

### ag-remote 远程接入

`ag-remote` 是独立的 SSH 接入服务（需手动启动）：在本机开启一个极简 SSH 服务端，远端用户用任意 ssh 客户端连接，即可获得与 ag-cui 一致的交互式会话——思考窗口、流式 Markdown、工具审批全部可用。服务本身只监听本地端口，跨网络访问由用户自行配置隧道 / 内网穿透 / 局域网直连。

```powershell
ag-remote                      # 监听 127.0.0.1:2222（仅本机）
ag-remote -listen 0.0.0.0:2222 # 显式暴露到所有网卡（有风险，见下）
```

**默认只监听回环地址。** 连入者拿到的是一个带完整 shell 工具的 agent 会话，
不应无意间暴露到局域网或公网；需要远端直连时请显式指定监听地址，
并优先使用 SSH 隧道 / VPN。监听非回环地址时启动横幅会给出警告。

启动横幅会打印主机密钥指纹（首次连接时供客户端核对）与本机局域网地址。

**认证**（`remote` 节，密码与公钥至少配置其一，否则拒绝启动）：

| 字段               | 说明                                                                 |
| ---------------- | ------------------------------------------------------------------ |
| `remote.listen`  | 监听地址，默认 `127.0.0.1:2222`（仅本机）                                     |
| `remote.password`| 登录密码，支持 `${ENV_VAR}` 展开                                               |
| `remote.hostkey` | ssh-ed25519 主机密钥文件；缺省 `~/.config/aigentum/ssh_host_ed25519_key`，缺失自动生成 |
| `remote.authorized_keys` | 公钥白名单文件；缺省 `~/.config/aigentum/authorized_keys`（ssh-ed25519 格式，每行一个）  |

```powershell
# 公钥方式：把自己的公钥追加进白名单文件
Add-Content ~/.config/aigentum/authorized_keys (Get-Content ~/.ssh/id_ed25519.pub)
```

**远端连接**：

```powershell
ssh -p 2222 localhost            # 配合端口转发 / 隧道 / 内网穿透使用（推荐）
ssh -p 2222 <本机IP>             # 局域网直连（需先 -listen 到非回环地址）
```

远端会话支持与 ag-cui 相同的指令（`/new`、`/undo`、`/sessions` 等），另加 `/img <服务端路径>` 附加附件（远端无剪贴板，只接受服务器本地路径）。`Esc Esc` 打断生成，双击 `Ctrl+C` 退出会话。会话工作目录为 ag-remote 的启动目录（通常是项目根）。

实现说明：SSH 服务端为纯标准库实现（curve25519-sha256 密钥交换 + Terrapin 缓解、ssh-ed25519 主机密钥、aes-ctr 加密 + hmac-sha2、password/publickey 认证），并支持会话中的**密钥重协商**——收发数据量达到 1 GiB 或距上次交换满 1 小时后自动换密钥，避免整段会话长期复用同一份临时密钥。刻意不支持端口转发、exec、sftp 等能力——唯一目的是把一个交互式 AIgentum 会话安全地暴露给 ssh 客户端。

### ag-core 独立模式

```powershell
ag-core
```

在标准终端直接人机交互，支持与 CUI 相同的 `/new`、`/bye` 等指令。

### ag-core 参数

| 参数                | 说明                                                 |
| ----------------- | -------------------------------------------------- |
| `--pipe`          | JSON-Line 协议模式（由 ag-cui / Fusion 编排器拉起）            |
| `--link <id>`     | 唯一链路 ID                                            |
| `--scoped`        | 子代理沙箱模式（读取 `AIGENTUM_SCOPE_FILE` 环境变量指定的 Scope 配置） |
| `--model <name>`  | 覆盖配置中的模型                                           |
| `--config <path>` | 显式指定配置文件                                           |

## 任务状态接口（供外部集成）

引擎把"当前任务处在什么状态"作为**机器可读**数据对外暴露，供脚本、监控、编辑器插件等
外部消费方使用——不再需要去解析人类可读的 `status` 文本。

### 三条通道

| 通道 | 触发方式 | 适用场景 |
| --- | --- | --- |
| `task_state` 协议消息 | 状态变更时主动广播（stdout JSON-Line） | 已经在消费协议流的进程（ag-cui / ag-remote / 自研前端） |
| `heartbeat` 协议消息 | 周期性发送（`--pipe` 模式默认 5s） | 存活探测：连续多个周期收不到即判定 core 崩溃/挂死 |
| 状态文件 | 原子写 `<路径>`（需显式启用） | 完全解耦的外部轮询：CI、监控、桌面小工具 |

三者的内容都是同一份 `TaskState` 快照。

### 状态枚举

`state` 是**终局 / 阻塞**语义——只看这一层就足以判断任务死活：

| `state` | 语义 | 终结 |
| --- | --- | --- |
| `idle` | 空闲：无进行中的任务（初始态、`/new`、`/resume` 之后） | 否 |
| `running` | 执行中：模型推理或工具执行 | 否 |
| `awaiting_user` | **阻塞等待用户介入**（工具审批等），必须有外部应答才能继续 | 否 |
| `done` | 任务正常完成 | 是 |
| `cancelled` | 用户主动中断（Ctrl+C / `cancel`） | 是 |
| `failed` | 任务因错误终止 | 是 |
| `interrupted` | **意外中断**：进程退出、panic、宿主放弃会话等非用户意图 | 是 |

`phase` 只在 `running` 内部有意义，终结态与 `idle` 下一律为空：

| `phase` | 说明 | `detail` |
| --- | --- | --- |
| `llm` | 调用模型（等待 / 接收输出） | 空 |
| `tool` | 执行工具 | 工具名 |
| `subagent` | 单模型子代理 | 模型名 |
| `fusion` | 多模型并行竞争 | 参与模型 |
| `verdict` | 等待主模型对 fusion 结果裁决 | 空 |
| `approval` | 等待用户审批 | 工具名 |

### 快照字段

```json
{
  "state": "awaiting_user",
  "prev_state": "running",
  "phase": "approval",
  "detail": "shell",
  "seq": 3,
  "turn_id": 1,
  "since_ms": 1793115310227,
  "session_id": "20261027-233509-944e94",
  "pid": 14292
}
```

- `seq` 单调递增，标识"哪一次状态变更"。**同 seq 表示同一份快照的重发**（例如应答
  `query_state`），消费方据此去重、也可据此发现漏收。
- `turn_id` 是回合序号，从 1 开始；`0` 表示还没有过回合。
- `since_ms` 是进入当前状态的 Unix 毫秒时间戳。
- `pid` 供外部做存活校验：**状态是 `running` 但该 pid 已不存在 → 判定意外中断**。

### 方式一：轮询状态文件

设置 `AIGENTUM_STATUS_FILE` 后，引擎会把快照原子写入该路径（先写 `.tmp` 再 rename，
读方永远不会看到写了一半的 JSON）。父目录会自动创建，进程退出后文件**保留**——
这是事后排查中断的现场证据。

```powershell
$env:AIGENTUM_STATUS_FILE = "$PWD\.aigentum\status.json"
ag-core --pipe --link demo
```

```powershell
# 外部轮询
Get-Content .aigentum\status.json | ConvertFrom-Json | Select-Object state, phase, detail, pid
```

未设置该环境变量时不会写盘（零副作用）。

### 方式二：消费协议消息

`--pipe` 模式下状态变更会以 `task_state` 消息主动推送，与 `tool_call`、
`assistant_delta` 等事件**同序**（不会插队）：

```jsonl
{"type":"session_ready","model":"deepseek-v4-pro","state":"idle","heartbeat_sec":5,...}
{"type":"task_state","state":"running","phase":"llm","seq":1,"turn_id":1,...}
{"type":"task_state","state":"running","phase":"tool","detail":"shell","seq":2,...}
{"type":"task_state","state":"awaiting_user","phase":"approval","detail":"shell","seq":3,...}
{"type":"approval_request","id":"appr-...","name":"shell","arguments":"..."}
{"type":"task_state","state":"done","seq":6,...}
```

`session_ready` 会携带 `state` 与 `heartbeat_sec`：后者为 0 表示本连接未启用心跳。

外部也可以主动问一次当前状态——发送 `{"type":"query_state"}`，
引擎会以 `task_state` 消息回应当前快照（同一个 `seq`），不会改变状态。

### 方式三：Go 内嵌

```go
eng, _ := engine.New(engine.Options{
    Config: cfg,
    OnStateChange: func(st protocol.TaskState) {
        log.Printf("state=%s phase=%s detail=%s", st.State, st.Phase, st.Detail)
    },
    StateSinks: []engine.StateSink{mySink}, // 自定义落盘 / webhook / HTTP 端点
})

snap := eng.State()          // 随时读当前快照
eng.MarkInterrupted("...")   // 宿主侧非用户意图的中断
```

回调与 Sink 由后台 goroutine **串行**调用，不会阻塞 Agent 主循环；队列满时丢弃中间态
（状态是"最新值"语义）并计数到 `Tracker.Dropped()`。实现 `StateSink` 只需两个方法：

```go
type StateSink interface {
    Write(protocol.TaskState) error
    Close() error
}
```

### 如何判定"意外中断"

进程被强杀（崩溃、OOM、断电）时来不及写任何收尾状态，因此外部判定要靠组合证据：

1. 状态文件/最后一次广播停在 `running` 或 `awaiting_user`（非终结态）；
2. `pid` 对应的进程已不存在（或连接已断开）；
3. `--pipe` 模式下连续 3 个 `heartbeat_sec` 周期收不到**任何**消息。

`ag-cui` / `ag-remote` 内置了第 3 条的看门狗，超时后打印
`[interrupted] no message from ag-core ...` 并提示 core 日志位置。

反之，用户主动 Ctrl+C 会得到 `cancelled`，任务自身报错会得到 `failed`——
三者语义互斥，便于自动化区分"该重试"还是"该通知人"。

### 环境变量

| 变量 | 默认 | 说明 |
| --- | --- | --- |
| `AIGENTUM_STATUS_FILE` | 空（不写盘） | 状态文件路径；相对路径按当前工作目录解析 |
| `AIGENTUM_HEARTBEAT_SEC` | `5` | 心跳周期；`0` 关闭心跳（仅 `--pipe` 模式生效） |

## 标准工具集

主/子代理统一使用以下工具（OpenAI Function Calling 规范）：

| 工具               | 说明                                   |
| ---------------- | ------------------------------------ |
| `shell`          | 执行命令，返回 stdout/stderr/退出码；受 Scope 管控 |
| `read_file`      | 带行号读取文件，支持 `offset`/`limit` 分页       |
| `write_file`     | 新建或全量覆写文件                            |
| `edit_file`      | 精确匹配 `old_str` 唯一出现并替换为 `new_str`    |
| `list_directory` | 列目录，支持递归                             |

主代理额外持有两个元工具：

| 元工具               | 说明                    |
| ----------------- | --------------------- |
| `subagent`        | 将明确子任务委托给**单个**指定子模型  |
| `fusion_subagent` | 将复杂任务分发给**多个**子模型并行竞争 |

## Fusion 工作流

`fusion_subagent` 被合法调用后，引擎执行五个阶段：

1. **环境准备** — 校验主工作树干净；为确保这一点，`worktree_base`（默认 `.ai`）会被自动写入 `.git/info/exclude`（不改动你的 `.gitignore`，也不进版本历史）。随后为每个模型 `git worktree add` 到 `.ai/wt-<model>`，并写入 Scope 配置（路径限制 + 命令白名单）。
2. **并行执行** — 拉起 N 个子 `ag-core --pipe --scoped` 进程，各自在 worktree 内独立编码、测试；越界操作被 Scope 拦截并把错误回传给子代理；完成后须写 `AGENTUM_REPORT.md` 并 commit。
3. **汇合审查** — 收集每个 worktree 的报告、`git diff` 与工具活动摘要，打包交还主代理。
4. **主代理裁决** — 输出结构化 JSON：`{"verdict": "adopt"|"redo"|"reject", "model": "...", "reason": "..."}`；引擎据此 merge 分支 / 主代理亲自重做 / 清理报错。解析失败自动重试，3 次后强制 reject。
5. **清理** — 无论裁决结果，一律 `git worktree remove` + 删除临时分支，保证项目目录干净。

### 硬性禁令

`fusion_subagent` **仅限用于现有项目的调试、重构与修改，严禁从零创建新项目**。该限制在引擎代码层面硬拦截：调用时若当前目录不是有 commit 历史的 Git 仓库，直接返回错误——

```
ERROR: fusion_subagent is strictly forbidden for creating projects from scratch.
It is only allowed for debugging and modifying existing projects.
Please use standard generation or 'subagent' instead.
```

## 安全（Scope 拦截）

子代理的所有工具调用经过三层拦截：

1. **硬黑名单**：`rm -rf /`、`git push --force`、`shutdown`、格式化磁盘等灾难性命令一律拒绝。
   判定在 **argv 级别**进行（先把命令按 `;` `|` `&&` 切段、再分词，然后按
   「程序名 + flag + 操作数」匹配），所以 `rm -r -f /`、`rm --recursive --force /`、
   `rm -rf $HOME`、`cd /tmp && rm -rf /`、`del /f /s /q c:\` 这类等价变体同样被拦下。
   对整条命令做子串匹配的老做法加个空格就能绕过，已不再使用。
2. **路径沙箱**：文件操作必须落在 worktree 内，且**解析符号链接后**再判定，
   避免用软链把读写导向沙箱之外；shell 命令中的 `../` 相对路径逃逸同样被拒绝。
3. **命令白名单**：Fusion 子代理仅允许常用构建/测试/检查命令（git、go、python、node、npm、cargo、make 等）。

> **⚠️ 这层拦截的准确定位：防误操作，不是防对抗。**
>
> 白名单必须包含 `python`、`node`、`go` 等通用解释器（构建与测试离不开它们），
> 而 `python -c "…"`、`node -e "…"`、`go run x.go` 可以执行任意代码——
> 它们通过白名单校验后不再受其它检查约束。同理，shell 命令最终交给
> `sh -c` / `cmd /c` 执行，绝对路径、`$HOME`、环境变量展开等方式都能触达沙箱之外的文件。
>
> 所以这套机制适用于"让自家模型在自家项目里干活时别手滑"，
> **不能**作为抵御不可信输入的边界（例如让模型处理来路不明的仓库内容）。
> 需要真正的隔离时，应使用容器 / macOS seatbelt / Windows Job Object 等 OS 级机制。

此外 `shell` 工具有两条护栏：单条命令默认 **5 分钟超时**（超时后连进程树一起终止），
输出捕获上限 **4 MB**（超出部分丢弃，避免 `yes` 这类命令把内存吃光）。

## 日志与排障

Pipe 模式下 ag-core 的日志**只写文件不写 stdout**（保护协议通道）：

- 主代理：`%TEMP%\aigentum-core-<link>.log`
- 子代理：`%TEMP%\aigentum-sub-<id>.log`

## 开发

```powershell
go test ./...     # 全量测试（含 LLM 模拟、ReAct 全链路、Fusion 硬拦截、Scope 拦截）
go vet ./...
gofmt -l .
```

### 目录结构

```
aigentum/
├── cmd/
│   ├── ag-core/main.go       # Core 入口：--pipe/--link/--scoped 与独立 CLI
│   ├── ag-cui/               # CUI 前端（装配 + 状态机 + 输入循环）
│   │   ├── main.go           #   进程装配：信号、ipc、Ctrl+C、看门狗
│   │   ├── ui.go             #   UI 状态机：协议消息 -> 渲染组件
│   │   └── input.go          #   输入循环：审批响应、斜杠命令表、用户输入
│   └── ag-remote/            # 远程 SSH 接入前端（独立 exe，手动启动）
│       ├── main.go           #   配置加载、主机密钥、监听横幅
│       ├── session.go        #   会话胶水：SSH 通道 <-> ag-core 管道桥接（CRLF 适配）
│       ├── ui.go             #   远端 UI 状态机（复用 cui 渲染组件）
│       └── input.go          #   远端输入编辑器：按键解析、斜杠命令、/img 附件
├── internal/
│   ├── config/               # .aigentum.json 加载（项目级 > 用户级）+ remote 节
│   ├── protocol/             # cui <-> core JSON-Line 协议
│   ├── ipc/                  # 管道管理与子进程拉起
│   ├── cui/                  # 终端渲染组件：思考窗口、流式 Markdown（活动行实时重绘）、速率计
│   ├── sshserver/            # 纯标准库 SSH-2 服务端（KEX/认证/通道/流控）
│   ├── llm/                  # OpenAI 兼容客户端（流式 + Function Calling）
│   ├── tools/                # 标准工具集 + Scope 拦截器
│   ├── fusion/               # Fusion 编排：worktree、并行子代理、裁决、清理
│   └── engine/               # ReAct 循环、提示词注入、裁决状态机
└── .aigentum.json            # 本地项目级配置（不入库，示例见上）
```

## 许可证

本项目源码采用 [MIT 许可证](LICENSE)。内嵌的 `wezterm/` 源码快照及由其编译的终端二进制遵循上游 WezTerm 的 MIT 许可证（Copyright (c) 2018-Present Wez Furlong）；安装包内附带的 `THIRD_PARTY_NOTICES.md` 列出 Go 依赖、WezTerm、Go 运行时及其他组件的许可证原文。
