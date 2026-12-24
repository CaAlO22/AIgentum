package install

import (
	"os/exec"
	"strings"
)

// probeDependencies checks shell availability without blocking installation.
// Patched WezTerm terminal binaries are bundled in the installer runtime/ payload,
// so external WezTerm is not required and never warned about.
func probeDependencies(o Options) []string {
	warnings := []string{}
	if o.SkipDepsProbe {
		return warnings
	}
	look := o.LookPath
	if look == nil {
		look = exec.LookPath
	}

	if o.GOOS == "windows" {
		hasBash := false
		for _, name := range []string{"bash.exe", "bash"} {
			if p, err := look(name); err == nil && strings.TrimSpace(p) != "" {
				hasBash = true
				break
			}
		}
		if !hasBash {
			warnings = append(warnings, "未检测到 Git Bash（bash.exe）。Windows 推荐安装 Git for Windows（https://gitforwindows.org/）提供 Git Bash；也可在 config.json 的 host.shell 指定其他 Shell。详情与复查命令：ag doctor。")
		}
	} else {
		if _, err := look("bash"); err != nil {
			warnings = append(warnings, "未检测到 Bash。请使用系统包管理器安装 bash（如 apt install bash），然后运行 ag doctor 复查。")
		}
		if _, err := look("zsh"); err != nil {
			warnings = append(warnings, "未检测到 Zsh（可选 Shell）。若希望使用 Zsh 可运行包管理器安装（如 apt install zsh）；使用 Bash 可不安装，复查命令：ag doctor。")
		}
	}
	return warnings
}
