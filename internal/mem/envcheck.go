// envcheck.go：/init 命令的核心——采集本机环境信息并生成汇总报告。
// 报告将作为 kind=environment 条目写入持久记忆，全量注入系统提示词。
package mem

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// probeTimeout 单个工具探测的超时上限。
const probeTimeout = 5 * time.Second

// devProbes 开发工具探测清单：名称 -> 版本参数。
var devProbes = []struct {
	name string
	args []string
}{
	{"git", []string{"--version"}},
	{"go", []string{"version"}},
	{"node", []string{"--version"}},
	{"python", []string{"--version"}},
	{"gcc", []string{"--version"}},
	{"cargo", []string{"--version"}},
	{"java", []string{"-version"}},
	{"docker", []string{"--version"}},
}

// CheckEnvironment 采集本机环境信息（OS/架构/CPU/主机名 + 常用开发工具版本），
// 返回多行文本报告。
func CheckEnvironment(workDir string) string {
	var sb strings.Builder
	now := time.Now().Format("2006-01-02 15:04")

	fmt.Fprintf(&sb, "Environment check %s:\n", now)
	host, _ := os.Hostname()
	fmt.Fprintf(&sb, "- OS: %s/%s", runtime.GOOS, runtime.GOARCH)
	if v := osVersion(); v != "" {
		fmt.Fprintf(&sb, " (%s)", v)
	}
	sb.WriteString("\n")
	if host != "" {
		fmt.Fprintf(&sb, "- Hostname: %s\n", host)
	}
	fmt.Fprintf(&sb, "- CPU cores: %d\n", runtime.NumCPU())
	if wd, err := filepath.Abs(workDir); err == nil {
		fmt.Fprintf(&sb, "- Working directory: %s\n", wd)
	}
	if sh := os.Getenv("SHELL"); sh != "" {
		fmt.Fprintf(&sb, "- Shell: %s\n", sh)
	} else if runtime.GOOS == "windows" {
		sb.WriteString("- Shell: cmd.exe / PowerShell\n")
	}

	sb.WriteString("- Dev tools:")
	found := 0
	for _, p := range devProbes {
		if v := probeTool(p.name, p.args); v != "" {
			fmt.Fprintf(&sb, "\n  %s", v)
			found++
		}
	}
	if found == 0 {
		sb.WriteString(" (none of git/go/node/python/gcc/cargo/java/docker detected)")
	}
	sb.WriteString("\n")

	return strings.TrimRight(sb.String(), "\n")
}

// osVersion 获取操作系统版本描述。
func osVersion() string {
	ctx, cancel := context.WithTimeout(context.Background(), probeTimeout)
	defer cancel()
	var cmd *exec.Cmd
	if runtime.GOOS == "windows" {
		cmd = exec.CommandContext(ctx, "cmd.exe", "/c", "ver")
	} else {
		cmd = exec.CommandContext(ctx, "uname", "-sr")
	}
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	v := strings.TrimSpace(string(out))
	// cmd.exe 的 ver 输出多行时取最后一行（版本行）
	if i := strings.LastIndexByte(v, '\n'); i >= 0 {
		v = strings.TrimSpace(v[i+1:])
	}
	return v
}

// probeTool 探测一个开发工具：在 PATH 中存在则返回 "name: 首行版本输出"，
// 不存在返回空串。超时或执行失败按"不可用"处理。
func probeTool(name string, args []string) string {
	path, err := exec.LookPath(name)
	if err != nil {
		return ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), probeTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, args...)
	out, err := cmd.CombinedOutput() // java -version 写 stderr
	if err != nil && len(out) == 0 {
		return fmt.Sprintf("%s: installed at %s (version query failed)", name, path)
	}
	first := strings.TrimSpace(string(out))
	if i := strings.IndexByte(first, '\n'); i >= 0 {
		first = first[:i]
	}
	first = strings.TrimSpace(first)
	if first == "" {
		return fmt.Sprintf("%s: installed at %s", name, path)
	}
	return fmt.Sprintf("%s: %s", name, first)
}
