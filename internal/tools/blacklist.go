package tools

// 命令安全分析。
//
// 早先的实现对整条命令做子串匹配（strings.Contains("rm -rf /")），
// 这类检查极易绕过：加个空格、调换参数顺序、换长选项、用变量展开都能穿过。
// 这里改成先把命令按 shell 分隔符切段、逐段分词成 argv，
// 再按「程序名 + flag + 操作数」判定，覆盖常见的等价变体。
//
// 注意定位：这层拦的是灾难性误操作（`rm -rf /`、格式化磁盘、强制推送），
// 不是对抗性沙箱——命令最终仍交给 sh -c / cmd /c 执行，
// 能执行任意代码的解释器（python -c 等）不在这一层的处理范围内。

import (
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
)

// rawDangerousPatterns 无法用 argv 结构表达、只能对整条命令做特征匹配的情况。
// 命令会先做小写化与空白折叠，再比对。
var rawDangerousPatterns = []string{
	":(){ :|:& };:",            // fork bomb
	"> /dev/sda", "> /dev/hda", // 直接覆写磁盘设备
	"> /dev/nvme", "> /dev/disk",
	"chmod -r 777 /", "chmod -r a+rwx /",
	"chown -r ",                          // chown -R 的根目录情形由 argv 规则处理，此处兜底类似变体
	"mkfs", "mkswap", "mkdosfs", "newfs", // 建文件系统（擦盘）
}

// powerCommands 直接改变机器电源/运行状态的命令，无条件拒绝。
var powerCommands = map[string]bool{
	"shutdown": true, "reboot": true, "poweroff": true,
	"halt": true, "init": true, "telinit": true,
}

// windowsStyleProgs 这些程序的选项用 /f /s /q 形式而非 -f。
var windowsStyleProgs = map[string]bool{
	"del": true, "erase": true, "rd": true, "rmdir": true,
	"format": true, "remove-item": true, "attrib": true, "takeown": true,
}

// longFlagNames 单横线长选项（PowerShell / GNU 混合风格）识别表。
// 用于区分 `rm -rf`（短选项组合）与 `remove-item -Recurse`（单横线长选项）。
var longFlagNames = map[string]bool{
	"recurse": true, "recursive": true, "force": true, "hard": true,
	"quiet": true, "no-preserve-root": true, "preserve-root": true,
	"delete": true, "add": true,
}

// dangerousCommand 检查命令是否命中硬黑名单。
// 返回空串表示放行，否则返回可读的判定原因（供错误信息展示）。
func dangerousCommand(command string) string {
	lower := foldSpaces(strings.ToLower(command))
	for _, p := range rawDangerousPatterns {
		if strings.Contains(lower, p) {
			return fmt.Sprintf("matches destructive pattern %q", p)
		}
	}

	for _, seg := range splitSegments(command) {
		argv := tokenize(seg)
		if len(argv) == 0 {
			continue
		}
		if reason := dangerousArgv(argv); reason != "" {
			return reason
		}
	}
	return ""
}

// dangerousArgv 对单条命令的 argv 做危险判定。argv[0] 为程序名。
func dangerousArgv(argv []string) string {
	prog := progName(argv[0])
	args := argv[1:]
	flags, operands := splitArgs(prog, args)
	set := expandFlags(prog, flags)

	switch {
	case powerCommands[prog]:
		return prog + ": system power/run-level command"

	case prog == "format":
		return "format: disk formatting"

	case strings.HasPrefix(prog, "mkfs"), strings.HasPrefix(prog, "mkdosfs"),
		strings.HasPrefix(prog, "mkswap"), strings.HasPrefix(prog, "newfs"):
		return prog + ": filesystem creation (destroys disk contents)"
	}

	switch prog {
	case "rm", "del", "erase", "rd", "rmdir", "remove-item":
		recursive := hasFlag(set, "r", "recursive", "recurse", "s")
		forced := hasFlag(set, "f", "force", "q")
		if recursive || forced {
			for _, op := range operands {
				if isDestructiveTarget(op) {
					return fmt.Sprintf("%s: recursive/forced deletion of a protected root path (%q)", prog, op)
				}
			}
			// 无显式目标时，shell 下的 rm -rf 会作用于当前目录；
			// 结合沙箱相对路径限制，这里只对递归+强制且无目标的情况拦截。
			if recursive && forced && len(operands) == 0 {
				return prog + ": recursive forced deletion with no explicit target"
			}
		}

	case "dd":
		for i, a := range args {
			if v, ok := cutPrefixFold(a, "of="); ok && isBlockDevice(v) {
				return fmt.Sprintf("dd: writing directly to block device %q", v)
			}
			if strings.EqualFold(a, "of") && i+1 < len(args) && isBlockDevice(args[i+1]) {
				return fmt.Sprintf("dd: writing directly to block device %q", args[i+1])
			}
		}

	case "chmod", "chown", "chgrp", "attrib", "icacls", "takeown":
		if hasFlag(set, "r", "recursive", "recurse", "s") {
			for _, op := range operands {
				if isDestructiveTarget(op) {
					return fmt.Sprintf("%s: recursive permission change on a protected root path (%q)", prog, op)
				}
			}
		}

	case "shutdown", "reboot":
		return prog + ": system power command"

	case "systemctl", "service":
		for _, op := range operands {
			switch strings.ToLower(op) {
			case "poweroff", "reboot", "halt", "halt-local":
				return fmt.Sprintf("%s %s: system power command", prog, op)
			}
		}

	case "reg":
		if len(args) > 0 {
			sub := strings.ToLower(args[0])
			if sub == "delete" || sub == "add" {
				for _, a := range args {
					if strings.HasPrefix(strings.ToLower(a), "hklm") {
						return fmt.Sprintf("reg %s: modifying HKLM registry hive", sub)
					}
				}
			}
		}

	case "git":
		if reason := dangerousGit(args); reason != "" {
			return reason
		}
	}

	return ""
}

// dangerousGit 处理 git 子命令中的破坏性操作。
func dangerousGit(args []string) string {
	if len(args) == 0 {
		return ""
	}
	sub := strings.ToLower(args[0])
	rest := args[1:]
	flags, operands := splitArgs("git", rest)
	set := expandFlags("git", flags)

	switch sub {
	case "push":
		if hasFlag(set, "force", "f") {
			return "git push --force overwrites remote history"
		}
	case "reset":
		if hasFlag(set, "hard") {
			return "git reset --hard discards uncommitted work"
		}
	case "clean":
		if hasFlag(set, "f", "force") && hasFlag(set, "d") {
			return "git clean -fd removes untracked files and directories"
		}
	case "checkout":
		// git checkout -- <root> 会丢弃工作树改动
		for i, a := range rest {
			if a == "--" && i+1 < len(rest) && isDestructiveTarget(rest[i+1]) {
				return fmt.Sprintf("git checkout -- %q discards local modifications", rest[i+1])
			}
		}
	case "branch":
		// git branch -D Force delete
		if hasFlag(set, "d") && hasFlag(set, "force") {
			return "git branch -D force-deletes a branch"
		}
	}
	_ = operands
	return ""
}

// progName 从 argv[0] 提取规范化的程序名：取 basename、去 Windows 扩展名、转小写。
func progName(s string) string {
	base := strings.ToLower(filepath.Base(s))
	for _, ext := range []string{".exe", ".cmd", ".bat", ".ps1", ".com"} {
		base = strings.TrimSuffix(base, ext)
	}
	return base
}

// splitArgs 把参数分成 flag 与操作数两组。
func splitArgs(prog string, args []string) (flags, operands []string) {
	win := windowsStyleProgs[prog]
	for _, a := range args {
		switch {
		case strings.HasPrefix(a, "-"):
			flags = append(flags, a)
		case win && len(a) == 2 && a[0] == '/':
			// Windows 风格开关 /f /s /q
			flags = append(flags, "-"+a[1:])
		default:
			operands = append(operands, a)
		}
	}
	return flags, operands
}

// expandFlags 展开 flag 为小写名字集合：
// -rf -> {r, f}；--force -> {force}；-Recurse -> {recurse}（单横线长选项）。
func expandFlags(prog string, flags []string) map[string]bool {
	set := make(map[string]bool, len(flags))
	add := func(name string) { set[strings.ToLower(name)] = true }
	for _, f := range flags {
		if win := windowsStyleProgs[prog]; win && strings.HasPrefix(f, "/") {
			add(strings.TrimPrefix(f, "/"))
			continue
		}
		body := strings.TrimPrefix(f, "-")
		if strings.HasPrefix(f, "--") || longFlagNames[strings.ToLower(body)] {
			// 长选项（GNU --xxx 或 PowerShell -Recurse）
			add(strings.TrimPrefix(body, "-"))
			continue
		}
		for _, r := range body {
			add(string(r))
		}
	}
	return set
}

// hasFlag 判断 flag 集合中是否含任一名字（不区分大小写）。
func hasFlag(set map[string]bool, names ...string) bool {
	for _, n := range names {
		if set[strings.ToLower(n)] {
			return true
		}
	}
	return false
}

// isDestructiveTarget 判断删除/改权限的目标是否属于"根目录级"的灾难目标。
// 具体子目录（如 ~/old-project）不在此列，避免过度拦截正常清理操作。
func isDestructiveTarget(op string) bool {
	t := strings.ToLower(strings.TrimSpace(op))
	// 归一化：shell 的引号与反斜杠转义不应成为绕过手段
	// （rm -rf "~"、rm -rf \/ 与 rm -rf ~ 、rm -rf / 等价）。
	t = strings.ReplaceAll(t, `\`, "")
	t = strings.Trim(t, `"'`)
	switch t {
	case "", "/", "//", "/*", ".", "..", "*",
		"~", "~/", "$home", "${home}", "$home/", "${home}/",
		"%userprofile%", "%systemdrive%", "%homedrive%":
		return true
	}
	// 通配删除整个家目录：~/*、$HOME/*
	if strings.HasSuffix(t, "*") &&
		(strings.HasPrefix(t, "~/") || strings.HasPrefix(t, "$home") || strings.HasPrefix(t, "${home}")) {
		return true
	}
	// Windows 盘符根：c:\、c:/、c:
	if len(t) >= 2 && t[1] == ':' && t[0] >= 'a' && t[0] <= 'z' {
		rest := t[2:]
		return rest == "" || rest == "\\" || rest == "/"
	}
	return false
}

// blockDeviceRe 匹配块设备路径（对它们写入等于擦盘）。
// 用完整命名规则而非前缀截断，避免把 /dev/stdout 之类误判为磁盘。
var blockDeviceRe = regexp.MustCompile(
	`^/dev/(sd[a-z]|hd[a-z]|vd[a-z]|xvd[a-z]|nvme[0-9]+n[0-9]+|mmcblk[0-9]+|disk[0-9]+|da[0-9]+|ada[0-9]+|md[0-9]+)`)

// isBlockDevice 判断路径是否指向块设备。
func isBlockDevice(v string) bool {
	t := strings.ToLower(strings.TrimSpace(v))
	if t == "" {
		return false
	}
	// Windows 物理驱动器：\\.\PhysicalDrive0
	if strings.Contains(t, "physicaldrive") {
		return true
	}
	t = strings.ReplaceAll(t, `\`, "")
	t = strings.Trim(t, `"'`)
	return blockDeviceRe.MatchString(t)
}

// cutPrefixFold 大小写不敏感地切掉前缀，返回值与是否命中。
func cutPrefixFold(s, prefix string) (string, bool) {
	if len(s) >= len(prefix) && strings.EqualFold(s[:len(prefix)], prefix) {
		return s[len(prefix):], true
	}
	return "", false
}

// splitSegments 按 shell 分隔符（; | & 换行）把命令切成若干段。
// 引号内的分隔符不生效。
func splitSegments(command string) []string {
	var segs []string
	var cur strings.Builder
	var quote byte
	flush := func() {
		if strings.TrimSpace(cur.String()) != "" {
			segs = append(segs, cur.String())
		}
		cur.Reset()
	}
	for i := 0; i < len(command); i++ {
		c := command[i]
		switch {
		case quote != 0:
			if c == '\\' && quote == '"' && i+1 < len(command) {
				cur.WriteByte(c)
				i++
				cur.WriteByte(command[i])
				continue
			}
			cur.WriteByte(c)
			if c == quote {
				quote = 0
			}
		case c == '\'' || c == '"':
			quote = c
			cur.WriteByte(c)
		case c == '\\':
			cur.WriteByte(c)
			if i+1 < len(command) {
				i++
				cur.WriteByte(command[i])
			}
		case c == ';' || c == '|' || c == '&' || c == '\n' || c == '\r':
			// 合并 && 与 || 的第二个字符
			if (c == '&' || c == '|') && i+1 < len(command) && command[i+1] == c {
				i++
			}
			flush()
		default:
			cur.WriteByte(c)
		}
	}
	flush()
	return segs
}

// tokenize 把一段命令分词，处理引号与反斜杠转义。
// 不做 $() / 反引号展开——那些由 Raw 特征与执行层兜底。
func tokenize(s string) []string {
	var out []string
	var cur strings.Builder
	var quote byte
	has := false
	flush := func() {
		if has {
			out = append(out, cur.String())
		}
		cur.Reset()
		has = false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case quote != 0:
			has = true
			if c == '\\' && quote == '"' && i+1 < len(s) {
				cur.WriteByte(c)
				i++
				cur.WriteByte(s[i])
				continue
			}
			cur.WriteByte(c)
			if c == quote {
				quote = 0
			}
		case c == '\'' || c == '"':
			quote = c
			has = true
			cur.WriteByte(c) // 保留引号：调用方按需自行去除
		case c == '\\':
			has = true
			cur.WriteByte(c)
			if i+1 < len(s) {
				i++
				cur.WriteByte(s[i])
			}
		case c == ' ' || c == '\t':
			flush()
		default:
			has = true
			cur.WriteByte(c)
		}
	}
	flush()
	return out
}

// foldSpaces 把连续空白折叠成单个空格并去掉首尾空白。
func foldSpaces(s string) string {
	return strings.Join(strings.Fields(s), " ")
}
