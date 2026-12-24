# AIgentum Terminal 主题与外观设置

外观只读取用户配置文件中的 `appearance` 字段（配置文件位置见 `README.md`）。外观数据与模型配置分离：主题 Lua 代码只收到 `settings.appearance` 这一小段数据，模型地址和密钥环境变量名不会进入窗口主题逻辑，也不会因为换主题重启 Shell 或改变工作目录。

## 用图片、动图或视频更换背景

在普通提示行输入 `：/theme` 后按回车，粘贴本地文件路径，再按回车。也可以直接输入以下命令。

```text
：/theme "D:\壁纸\夜空 01.png"
：/theme ~/Pictures/clouds.gif
：/theme "D:\视频\夜景 01.mp4"
：/theme clear
```

路径可包含空格，支持相对当前目录的路径。Windows 可直接粘贴资源管理器复制的路径。`clear` 清除图片或视频背景，保留配色、字体和模型设置。图片按比例居中铺满，边缘可能裁切，以 24% 不透明度叠在主题底色上。窗口获得焦点时播放动态 GIF。

图片留在原位置，程序仅保存路径，不上传图片。移动或删除图片后，请重新选择。支持 PNG、JPEG、GIF，文件最大 32 MiB，每边不超过 8192 像素，总像素不超过 2400 万。动图建议使用低帧率、短时长的小文件，避免占用过多内存。

### 完整视频背景

输入 `：/theme "D:\视频\夜景 01.mp4"`，终端会检查文件并保存原视频路径。检查期间按 Esc 或 Ctrl+C 可以取消。背景默认静音，播放到片尾自动从头循环。输入 `：/theme clear` 停止播放，也可以直接换另一段视频或图片。原视频留在本机，移动或删除后需要重新指定路径。

播放器按画面刷新需求读取视频帧，复用一块背景纹理。画面保持比例，最长边上限 1280 像素，刷新上限为每秒 30 帧。窗口停止绘制时暂停取帧，恢复绘制后继续。长视频无需先转码或写入 GIF 缓存。旧版本生成的 GIF 仍可作为图片使用，要改为完整播放需重新选择源视频。

- Windows 优先使用系统媒体引擎和 D3D11 硬件加速，常见 H.264 MP4 可以直接使用。原生解码不可用时尝试本机 FFmpeg。没有安装 FFmpeg 的 Windows 使用系统 Windows PowerShell 和媒体组件校验视频。
- Linux 使用 FFmpeg 自动选择可用硬件加速。可将 FFmpeg 放在安装目录的 `runtime` 下或加入 PATH 后启动终端。安装包不包含 FFmpeg。
- 支持选择 MP4、M4V、MOV、3GP、MKV、WebM、AVI、WMV、MPEG、MPG、TS、M2TS、FLV、OGV。实际能否播放及硬件解码取决于视频编码、显卡驱动和系统解码器。硬件不支持时可能使用软件解码。

## 1. 预设方案（`scheme`）

支持两种内置预设和 WezTerm 自带主题名：

| 设置值 | 基底 `color_scheme` | 前景 `foreground` | 背景 `background` | 光标 `cursor` | 选区 `selection` | 助手强调色 `accent` |
| --- | --- | --- | --- | --- | --- | --- |
| `"dark"`（默认） | `Builtin Solarized Dark` | `#d8dee9` | `#000000`（纯黑） | `#d8dee9` | `#334455` | `#7dcfff` |
| `"light"` | `Builtin Solarized Light` | `#2b2b2b` | `#f2eee8` | `#2b2b2b` | `#c9d6e3` | `#1f6feb` |

填其他字符串时，会查询当前 WezTerm 的 `wezterm.color.get_builtin_schemes()`：找到同名内置方案则使用该方案（强调色沿用深色预设的 `#7dcfff`）；找不到则回退到深色预设并弹出一次短提示，不影响终端运行。

`colors` 中的 `accent` 是 AIgentum 助手自己的强调色（用于 `：`/`？` 前缀、候选高亮和提示框），同时写入当前实例 `bridge/accent` 供行内输入器读取，并在配置热更新后立即生效。

## 2. 可配置字段

```json
{
  "version": 1,
  "appearance": {
    "scheme": "dark",
    "font": "JetBrains Mono",
    "font_size": 12,
    "colors": {
      "foreground": "#e5e9f0",
      "background": "#000000",
      "cursor": "#d8dee9",
      "selection": "#334455",
      "accent": "#7dcfff"
    }
  }
}
```

| 字段 | 类型与规则 |
| --- | --- |
| `scheme` | 字符串：`dark`、`light` 或宿主内置主题名。默认 `dark` |
| `font` | 自定义字体优先。Windows 默认优先 Cascadia Mono，随后尝试 Consolas、Microsoft YaHei、Segoe UI Emoji 和 JetBrains Mono。Linux 优先 JetBrains Mono，回退到 Noto Sans CJK SC、DejaVu Sans 和 Noto Color Emoji |
| `background_image` | 本地图片绝对路径。建议使用 `：/theme` 设置或清除 |
| `background_video` | 本地视频绝对路径。用 `：/theme` 设置时自动移除图片路径，反之亦然 |
| `font_size` | 数字（支持小数），仅当 `0 < font_size <= 200` 时生效；缺省为 `12` |
| `colors.foreground` | `#RRGGBB` 六位十六进制颜色，覆盖预设前景色 |
| `colors.background` | `#RRGGBB`，覆盖预设背景色 |
| `colors.cursor` | `#RRGGBB`，同时覆盖光标填充色（`cursor_bg`）与边框色（`cursor_border`），`cursor_fg` 保持预设值 |
| `colors.selection` | `#RRGGBB`，覆盖选区背景色（`selection_bg`） |
| `colors.accent` | `#RRGGBB`，覆盖助手强调色 |

颜色值严格匹配 `#RRGGBB`（`#` 加 6 位十六进制字符，大小写均可）。格式不合法的颜色项会被忽略并保留预设值；在 Go 侧 `config.Load` 校验中非法颜色也会产生明确字段错误并回退默认值。`font_size` 非正数或超过 `200` 不会写入覆盖。

## 3. 字体与 Emoji 回退说明

默认回退链同时覆盖西文等宽字体、常见中文无衬线字体（Noto Sans CJK SC / 微软雅黑）和彩色 Emoji 字体（Segoe UI Emoji / Noto Color Emoji），因此混排 `A中文：？`、带组合符的 `Aé`、`🙂` 和组合 Emoji 可以正常显示。实际落到的字体取决于本机已安装字体；具体字重视觉感受、真实输入法（IME）预编辑串与候选框定位属于人工复核项，自动测试只验证字符码点与终端文本一致、Shell 不中断。

## 4. 热更新与错误恢复

- 窗口的 `update-status` 定时器每次触发时检查配置文件原文：内容发生变化时解析 JSON 并校验 `version`（缺省或 `1`）及 `appearance` 类型（缺省或对象）。
- 校验通过后立即调用 `window:set_config_overrides` 应用新主题、更新当前强调色并原子更新实例的 `bridge/accent` 文件。整个过程不重启 Shell、不中断正在运行的命令、不改变当前目录。
- 配置文件不是合法 JSON、`appearance` 不是对象或 `version` 非 `1` 时，**保留上一次有效的主题与强调色设置**，并弹出一次提示「配置格式有误，已保留上次有效主题与设置」；修复配置文件后自动恢复热更新。
