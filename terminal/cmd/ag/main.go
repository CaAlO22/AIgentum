package main

import (
	"flag"
	"fmt"
	"io"
	"os"

	"aigentum/terminal/internal/host"
	"aigentum/terminal/internal/ui"
)

var buildVersion = host.Version

func main() {
	ensureConsoleAttached()
	os.Exit(run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}

func run(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) > 0 {
		switch args[0] {
		case "doctor":
			return runDoctor(args[1:], stdout, stderr)
		case "uninstall":
			return runUninstall(args[1:], stdin, stdout, stderr)
		case "__uninstall-worker":
			return runUninstallWorker(args[1:])
		case "__exec":
			return runExecCommand(args[1:], stderr)
		case "version":
			fmt.Fprintf(stdout, "AIgentum Terminal v%s\n", buildVersion)
			return 0
		case "help", "-h", "--help":
			printUsage(stdout)
			return 0
		}
	}

	fs := flag.NewFlagSet("ag", flag.ContinueOnError)
	fs.SetOutput(stderr)
	cwd := fs.String("cwd", "", "启动工作目录（默认调用方当前目录）")
	shell := fs.String("shell", "", "指定 Shell 可执行文件路径")
	cfg := fs.String("config", "", "指定配置文件路径")
	desktop := fs.Bool("desktop", false, "桌面入口模式（默认工作目录为主目录）")
	waitFlag := fs.Bool("wait", false, "等待窗口进程退出后返回")
	className := fs.String("class", "", "窗口类名/WM_CLASS 覆盖")
	showVersion := fs.Bool("version", false, "打印版本号")
	testHarness := fs.String("test-harness", "", "内部测试驱动 Lua 路径")
	harnessConfig := fs.String("harness-config", "", "内部测试驱动 JSON 配置")
	fs.Usage = func() { printUsage(stderr) }
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *showVersion {
		fmt.Fprintf(stdout, "ag version %s\n", buildVersion)
		return 0
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "无法识别的参数: %v\n", fs.Args())
		printUsage(stderr)
		return 2
	}

	if !*waitFlag {
		freeConsole()
	}
	lr, err := host.Launch(host.LaunchOptions{
		ConfigPath:    *cfg,
		CWD:           *cwd,
		CWDExplicit:   *cwd != "",
		ShellOverride: *shell,
		Desktop:       *desktop,
		Wait:          *waitFlag,
		WindowClass:   *className,
		TestHarness:   *testHarness,
		HarnessConfig: *harnessConfig,
	})
	if err != nil {
		fmt.Fprintf(stderr, "启动失败：%v\n\n可运行 ag doctor 检查宿主与 Shell 配置。\n", err)
		return 1
	}
	if *waitFlag {
		err := lr.Wait()
		lr.CleanupInstance()
		if err != nil {
			fmt.Fprintf(stderr, "窗口进程异常退出：%v\n", err)
			return 1
		}
		return 0
	}
	lr.Release()
	return 0
}

func runDoctor(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("ag doctor", flag.ContinueOnError)
	fs.SetOutput(stderr)
	cfg := fs.String("config", "", "配置文件路径")
	shell := fs.String("shell", "", "Shell 路径覆盖")
	asJSON := fs.Bool("json", false, "输出单个 JSON 对象")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "doctor 不接受位置参数: %v\n", fs.Args())
		return 2
	}
	rep := host.BuildDoctor(*cfg, *shell)
	if *asJSON {
		if err := host.WriteDoctorJSON(stdout, rep); err != nil {
			fmt.Fprintf(stderr, "输出 JSON 失败: %v\n", err)
			return 1
		}
	} else {
		host.WriteDoctorText(stdout, rep)
	}
	if !rep.OK {
		return 1
	}
	return 0
}

func runExecCommand(args []string, stderr io.Writer) int {
	fs := flag.NewFlagSet("ag __exec", flag.ContinueOnError)
	fs.SetOutput(stderr)
	mode := fs.String("mode", "ask", "回退模式：ask 或 diagnose（草稿行首为全角 ：/？ 时以前缀为准）")
	nonce := fs.String("nonce", "", "会话一次性随机标识")
	actionFile := fs.String("action-file", "", "回填动作文件")
	draftFile := fs.String("draft-file", "", "回车提交的原始草稿行文件（含全角前缀）")
	cwd := fs.String("cwd", "", "当前工作目录")
	cfg := fs.String("config", "", "配置文件路径")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	return ui.RunExec(ui.ExecOptions{
		In: os.Stdin, Out: os.Stdout, Mode: *mode, Nonce: *nonce,
		ActionFile: *actionFile, DraftFile: *draftFile, CWD: *cwd, ConfigPath: *cfg,
	})
}

func printUsage(w io.Writer) {
	fmt.Fprint(w, `AIgentum 桌面终端启动器

用法:
  ag [--cwd DIR] [--shell PATH] [--config FILE] [--desktop] [--wait]
  ag doctor [--config FILE] [--shell PATH] [--json]
  ag uninstall [--managed] [--yes] [--json] [--prefix DIR]
  ag --version

说明:
  不带参数（含 Windows Win+R 输入 ag 回车）时启动随包内嵌的补丁版终端窗口并注入回车时解析的前缀助手集成。
  在提示行输入 ：问题 或 ？（解释上一条命令）后按回车才发给内嵌助手，结果输出后直接回到普通提示符；同一窗格保留最近 4 轮上下文。
  ：/ 回车打开一次性扩展列表；：/skill-关键词 匹配全局 Skill；：/model 配置模型；：/clear 清空本窗格上下文。
  未配置模型或未安装完整 Agent 时仍是正常可用的终端；完整 Agent 请使用 agh。
`)
}
