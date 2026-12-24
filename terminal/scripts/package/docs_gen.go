package main

import (
	"strings"
)

func bt(s string) string { return strings.ReplaceAll(s, "§", "`") }

func fallbackREADME(version string) string {
	s := bt(`# AIgentum Terminal 使用说明

版本：__VER__

AIgentum Terminal 是一个以原版 WezTerm 为宿主的开源桌面终端启动器，内置短任务助手与全局 Skill 补全。未配置模型或未安装完整 Agent 时，也能作为正常终端使用。两版均自动注册应用名 **AIgentum Terminal** 与全局命令 §ag§；完整版（§aigentum-full§）额外安装并注册 §agh§ 及同目录的 §ag-core§。

## 1. 外部依赖（不由本安装包分发）

- **WezTerm**（§wezterm-gui§）：桌面窗口宿主，需独立安装。可从 <https://wezterm.org/installation.html> 获取官方安装包或便携版。缺少 WezTerm 不会阻止安装或 §agh§ 的使用，但 §ag§ 打开桌面窗口需要它（或在 §host.wezterm§ 配置可执行文件路径）。
- **Shell**：Windows 推荐已安装的 Git for Windows Git Bash（§bash.exe§），也支持 PowerShell / CMD；Linux 支持 Bash 与 Zsh（优先当前受支持的登录 Shell）。
- §agh§ 是完整编码 Agent，**不依赖 WezTerm**，可在任意已有终端（PowerShell、CMD、Git Bash、Linux Bash/Zsh）中独立运行。安装器不接管系统默认终端、文件关联或 Shell 启动脚本。

## 2. 安装、升级与切换版本

安装包是可直接运行的自解压安装器（无需手动解压或复制）：

Windows（PowerShell / CMD / Git Bash）：

~~~powershell
.\aigentum-terminal_<版本>_windows_amd64_installer.exe
# 或完整版：
.\aigentum-full_<版本>_windows_amd64_installer.exe
~~~

Linux（赋予执行权限后运行，或先运行 sha256sum 核对随附 .sha256 文件）：

~~~bash
chmod +x ./aigentum-terminal_<版本>_linux_amd64_installer.run
./aigentum-terminal_<版本>_linux_amd64_installer.run
~~~

常用安装参数：

- §--prefix DIR§：覆盖安装根目录（默认 Windows §%LOCALAPPDATA%\\Programs\\AIgentum§，Linux §$HOME/.local/share/aigentum§）。
- §--bin-dir DIR§：覆盖命令目录（默认 Windows §<安装根>\\bin§ 并加入当前用户注册表 PATH，Linux §$HOME/.local/bin§；安装器不修改 §.bashrc§、§.profile§ 等启动脚本）。
- §--no-context-menu§：不注册 Windows 资源管理器右键“在 AIgentum 终端中打开”菜单（默认注册；若此前已注册过会顺手清理）。
- §--json§：向标准输出打印安装/卸载结果 JSON（含 §ok§、§edition§、§files§、§commands§、§app_entry§、§path_entry§、§removed_components§、§warnings§），日志写入标准错误。
- §--sim-root DIR§：完全隔离的模拟安装（PATH 与注册表写入 §DIR/env.json§，不触碰真实系统），供测试和试用验证使用。

注册结果：

- 应用菜单搜索 **AIgentum**（Windows 开始菜单快捷方式 / Linux §.desktop§ 条目，启动参数带 §--desktop§）；Windows“已安装的应用”中可见版本与卸载入口。
- 新开终端可直接运行 §ag§；完整版还可运行 §agh§。Windows 安装器广播 §WM_SETTINGCHANGE§，请重开新的 PowerShell/CMD/Git Bash 窗口使 PATH 生效。
- Windows 资源管理器右键菜单（仅 Windows）：安装器为当前用户注册“在 AIgentum 终端中打开”，出现在文件夹空白处、文件夹、驱动器与桌面背景的右键菜单（Windows 11 默认折叠在“显示更多选项”中，Shift + 右键可直接看到），可在所选目录打开 AIgentum 窗口。菜单项只写在 §HKCU\Software\Classes\...\shell\AIgentumTerminal§ 并带本安装器管理标记；遇到同名的其他程序菜单项会跳过且不覆盖。
- 重复安装或升级幂等，PATH 与快捷方式不会重复；从 §aigentum-terminal§ 升级到 §aigentum-full§ 会补齐 §agh§ 与 §ag-core§；从完整版切回终端版只删除本安装器清单管理的 §agh§ 和 §ag-core§，并在 §removed_components§ 中报告。
- **冲突保护**：若命令目录或 PATH 已有不属于本安装器清单管理的 §ag§（或完整版要注册的 §agh§），安装器拒绝安装并给出冲突完整路径和处理建议，绝不覆盖他人命令或通过调整 PATH 顺序抢占。请改用 §--bin-dir§ 或先卸载原程序。

## 3. 启动与完整 Agent（§agh§）

- 在系统应用菜单搜索 §AIgentum§ 打开窗口，或在任意目录执行 §ag§（支持 §--cwd DIR§、§--shell SHELL§、§--config FILE§）。
- 外部终端或 AIgentum 窗口中输入 §agh§ 启动完整编码 Agent；输入 §/bye§ 退出后回到原 Shell 原目录。§agh§ 与 §ag-core§ 始终位于同一命令目录。
- 诊断：§ag doctor§ 或 §ag doctor --json§；安装器自检：§ag-install --version§。

## 4. 配置位置与模型密钥

- 用户配置文件：Windows §%APPDATA%\\AIgentum\\terminal\\config.json§，Linux §~/.config/aigentum/terminal/config.json§（或 §$XDG_CONFIG_HOME/aigentum/terminal/config.json§）；环境变量 §AIGENTUM_TERMINAL_HOME§ 可指定配置目录。
- 安装包内提供 §config.example.json§（无密钥）及 §share/aigentum/config.example.json§。将其复制为用户配置后按需修改；§provider.url§ 与 §provider.model§ 留空即关闭助手，终端本身完全可用。
- API 密钥通过环境变量提供（默认 §api_key_env§ 指定的 §AIGENTUM_TERMINAL_KEY§），不要把真实密钥写入安装目录或分享出去。未配置模型时不发送任何模型请求。

## 5. 按键与日常操作

- 普通输入照旧；行首输入全角 §：§ 后输入问题并回车。灰色单行显示思考进度。单行建议直接回填，多行建议按 Tab 回填，均需自行回车才执行。
- 单独输入全角 §？§（或 §？补充要求§）解释同一窗格上一条命令及退出状态与输出。
- 输入 §：/§ 或 §：/关键词§ 浏览/补全全局 Skill（支持中文与模糊匹配）。
- 半角 §:§、§?§、命令中间的全角字符、Vim/全屏程序输入和粘贴均保留原终端行为。助手调用外部命令前逐条请求确认，可随时 Esc/Ctrl+C 中断。

## 6. 主题设置

输入 §：/theme§ 选择本地 PNG、JPEG 或 GIF 图片，§：/theme clear§ 恢复默认背景。配色、字体、字号与主题参数见随附 §THEMES.md§。安装包内 §config.example.json§ 的 §appearance§ 段展示配置结构。

## 7. 全局 Skill

助手从 §skills.roots§ 配置的目录读取本机 Skill（默认 §~/.agents/skills§、§~/.claude/skills§、§~/.codex/skills§、§~/.aigentum/skills§）。本安装包**不包含**任何用户 Skill；卸载不会删除你的 Skill。

## 8. 隐私

普通命令输入不触发模型请求；未明确触发助手时不发送上一条命令内容。包内不含密钥、审计文件或工作树隐私文件；第三方许可与发布限制见 §THIRD_PARTY_NOTICES.md§。

## 9. 故障排查

1. 运行 §ag doctor§（或 §ag doctor --json§）查看 WezTerm、Shell 与配置诊断结果和缺项指引。
2. 刚安装完在旧窗口找不到 §ag§：请新开一个终端窗口让 PATH 刷新。
3. 窗口打不开但 §agh§ 正常：多半是 WezTerm 未安装或 §host.wezterm§ 路径不对，按第 1 节安装后重试。
4. 配置损坏：助手配置异常不会阻止终端正常使用；参考 §config.example.json§ 修正或移走损坏的 §config.json§。

## 10. 卸载与恢复

- Windows：在“设置 → 应用 → 已安装的应用”找到 **AIgentum Terminal** 卸载，或执行安装器 §--uninstall --yes§，或执行 §ag uninstall --managed§。
- Linux：执行命令目录中的卸载脚本 §<bin-dir>/ag-uninstall-aigentum§（或 §ag uninstall --managed§），也可重新运行安装器加 §--uninstall --yes§。
- 卸载只删除安装清单记录的文件、快捷方式/桌面入口、由安装器添加的 PATH 项、卸载注册项以及带本安装器管理标记的 Windows 右键菜单项；**保留用户配置文件与 Skill 目录**，保留命令目录中的其他非本安装文件。本工具从未修改系统默认终端、文件关联或 Shell 启动脚本，无需恢复；§agh§ 若另有独立安装（如 §~/.local/bin§ 手动构建）不受终端版安装/卸载影响。
`)
	return strings.ReplaceAll(s, "__VER__", version)
}

func themesMarkdown() string {
	return bt(`# 主题与外观设置说明（THEMES）

AIgentum Terminal 使用内置的 WezTerm 渲染窗口，并将主题参数传递给终端配色与内嵌助手提示/候选界面。所有外观设置都位于用户配置文件的 §appearance§ 段（用户配置路径见 §README.md§；随包 §config.example.json§ 含同样字段的示例，且不含任何密钥）。

## 配置示例

~~~json
{
  "version": 1,
  "appearance": {
    "scheme": "dark",
    "font": "",
    "font_size": 12,
    "colors": {
      "foreground": "#D8DEE9",
      "background": "#161A21",
      "cursor": "#8EC5FF",
      "selection": "#2E435B",
      "accent": "#8EC5FF"
    }
  }
}
~~~

## 字段说明

- §appearance.scheme§（字符串）：配色方案名，例如 §"dark"§、§"light"§（深浅色基准方案）或 WezTerm 已内置的其他配色名称。设置 §colors§ 中的具体颜色时可对前景/背景等局部覆盖。
- §appearance.font§（字符串）：字体族名称，留空 §""§ 在 Windows 上优先使用 Cascadia Mono，在 Linux 上优先使用 JetBrains Mono；建议配置支持中文与 Emoji 回退的等宽字体。
- §appearance.background_image§ 保存本地图片的绝对路径。用 §：/theme 图片路径§ 更换背景，§：/theme clear§ 清除背景。支持 PNG、JPEG 和 GIF，图片不会发送给模型。
- §appearance.font_size§（数值）：字号点数，默认 §12§。非法值（<=0 或非数字）会被配置检查报告并回退到默认字号。
- §appearance.colors§（对象，可选）：颜色统一使用 §#RRGGBB§ 十六进制格式：
  - §foreground§ 前景文字色
  - §background§ 背景色
  - §cursor§ 光标颜色
  - §selection§ 选区背景色
  - §accent§ 助手提示、候选高亮等强调色

## 深浅色与可读性

无论选择深色还是浅色方案，助手候选、批准/拒绝等状态都会同时用文字和符号区分，不只依赖颜色。若自定义颜色导致对比度不足，可将 §appearance§ 恢复为 §"scheme": "dark"§ 并移除 §colors§ 覆盖。

## 无效主题与复查

- 配置文件中颜色格式错误（不是 §#RRGGBB§）或未知字段时，配置加载器会给出字段级错误或警告并回退到可用默认项，**不会**因此中断原 Shell。
- 修改配置后，可运行 §ag doctor§ 或 §ag doctor --json§ 检查配置解析与宿主状态。
- 由于窗口渲染由外部原版 WezTerm 提供，WezTerm 自身的窗口外观选项仍由 WezTerm 处理；AIgentum 使用独立配置启动，不改写用户全局 §.wezterm.lua§。
`)
}
