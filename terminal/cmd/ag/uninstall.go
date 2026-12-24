package main

import (
	"bufio"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"aigentum/terminal/internal/install"
)

type uninstallFlags struct {
	prefix       string
	binDir       string
	appDir       string
	uninstallDir string
	simRoot      string
	homeDir      string
	localAppData string
	appData      string
	goos         string
	yes          bool
	asJSON       bool
	managed      bool
}

func (u *uninstallFlags) register(fs *flag.FlagSet) {
	fs.StringVar(&u.prefix, "prefix", "", "安装前缀目录")
	fs.StringVar(&u.binDir, "bin-dir", "", "命令安装目录")
	fs.StringVar(&u.appDir, "app-dir", "", "应用入口目录")
	fs.StringVar(&u.uninstallDir, "uninstall-dir", "", "卸载快捷方式目录")
	fs.StringVar(&u.simRoot, "sim-root", "", "完全隔离的模拟系统根目录")
	fs.StringVar(&u.homeDir, "home-dir", "", "覆盖 Home 目录（测试隔离用）")
	fs.StringVar(&u.localAppData, "local-appdata", "", "覆盖 LOCALAPPDATA（测试隔离用）")
	fs.StringVar(&u.appData, "appdata", "", "覆盖 APPDATA（测试隔离用）")
	fs.StringVar(&u.goos, "goos", runtime.GOOS, "目标平台路径约定")
	fs.BoolVar(&u.yes, "yes", false, "跳过卸载交互确认")
	fs.BoolVar(&u.asJSON, "json", false, "以 JSON 输出卸载结果")
	fs.BoolVar(&u.managed, "managed", false, "由开始菜单/卸载脚本入口调用的管理模式")
}

func (u *uninstallFlags) options() install.Options {
	return install.Options{
		Prefix:        u.prefix,
		BinDir:        u.binDir,
		AppDir:        u.appDir,
		UninstallDir:  u.uninstallDir,
		SimRoot:       u.simRoot,
		HomeDir:       u.homeDir,
		LocalAppData:  u.localAppData,
		AppData:       u.appData,
		GOOS:          u.goos,
		SkipDepsProbe: true,
		Bundle: install.Bundle{
			Edition: install.EditionTerminal,
			Version: install.DefaultVersion,
			GOOS:    u.goos,
		},
	}
}

func (u *uninstallFlags) extraArgs() []string {
	var out []string
	add := func(flagName, v string, def string) {
		if v != "" && v != def {
			out = append(out, flagName, v)
		}
	}
	add("--prefix", u.prefix, "")
	add("--bin-dir", u.binDir, "")
	add("--app-dir", u.appDir, "")
	add("--uninstall-dir", u.uninstallDir, "")
	add("--sim-root", u.simRoot, "")
	add("--home-dir", u.homeDir, "")
	add("--local-appdata", u.localAppData, "")
	add("--appdata", u.appData, "")
	add("--goos", u.goos, runtime.GOOS)
	out = append(out, "--yes", "--json")
	return out
}

func runUninstall(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	var uf uninstallFlags
	fs := flag.NewFlagSet("ag uninstall", flag.ContinueOnError)
	fs.SetOutput(stderr)
	uf.register(fs)
	if err := fs.Parse(args); err != nil {
		return 2
	}

	if !uf.yes {
		fmt.Fprint(stderr, "确认卸载 AIgentum Terminal？仅删除本安装器管理的文件、入口与 PATH 项，保留用户配置与 Skill。输入 y 确认: ")
		line, _ := bufio.NewReader(stdin).ReadString('\n')
		ans := strings.ToLower(strings.TrimSpace(line))
		if ans != "y" && ans != "yes" {
			msg := "已取消卸载，未删除任何文件（非交互确认请加 --yes）。"
			fmt.Fprintln(stderr, msg)
			if uf.asJSON {
				res := install.Result{
					OK: false, Action: "uninstall", Edition: install.EditionTerminal, Version: install.DefaultVersion,
					Files: []string{}, Commands: []string{}, Conflicts: []string{}, RemovedComponents: []string{},
					Warnings: []string{}, Error: msg,
				}
				_ = json.NewEncoder(stdout).Encode(res)
			}
			return 1
		}
	}

	// Windows 上正在运行的 ag.exe 无法直接删除自身：复制到临时目录执行卸载。
	// sim-root 模式同样外置，避免删除正在运行的 <sim>/bin/ag.exe 时文件锁定失败。
	if runtime.GOOS == "windows" && uf.goos == "windows" {
		return runWindowsExternalUninstall(&uf, stdout, stderr)
	}

	res, err := install.Uninstall(context.Background(), uf.options())
	return emitUninstallResult(res, err, uf.asJSON, stdout, stderr)
}

func emitUninstallResult(res *install.Result, err error, asJSON bool, stdout, stderr io.Writer) int {
	if res == nil {
		res = &install.Result{OK: false, Files: []string{}, Commands: []string{}, Conflicts: []string{}, RemovedComponents: []string{}, Warnings: []string{}}
		if err != nil {
			res.Error = err.Error()
		}
	}
	if asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetEscapeHTML(false)
		_ = enc.Encode(res)
	} else if res.Error != "" {
		fmt.Fprintf(stderr, "卸载结果：%s\n", res.Error)
	} else {
		fmt.Fprintf(stdout, "卸载完成：%s（保留用户配置与 Skill）\n", strings.Join(res.RemovedComponents, ", "))
		for _, w := range res.Warnings {
			fmt.Fprintf(stderr, "提示: %s\n", w)
		}
	}
	if err != nil || !res.OK {
		return 1
	}
	return 0
}

func runWindowsExternalUninstall(uf *uninstallFlags, stdout, stderr io.Writer) int {
	self, err := os.Executable()
	if err != nil {
		res := &install.Result{OK: false, Error: err.Error(), Files: []string{}, Commands: []string{}, Conflicts: []string{}, RemovedComponents: []string{}, Warnings: []string{}}
		return emitUninstallResult(res, err, uf.asJSON, stdout, stderr)
	}
	tmpDir, err := os.MkdirTemp("", "ag-uninstall-*")
	if err != nil {
		res := &install.Result{OK: false, Error: err.Error(), Files: []string{}, Commands: []string{}, Conflicts: []string{}, RemovedComponents: []string{}, Warnings: []string{}}
		return emitUninstallResult(res, err, uf.asJSON, stdout, stderr)
	}
	workerExe := filepath.Join(tmpDir, "ag-uninstall.exe")
	if err := copyExecutable(self, workerExe); err != nil {
		os.RemoveAll(tmpDir)
		res := &install.Result{OK: false, Error: err.Error(), Files: []string{}, Commands: []string{}, Conflicts: []string{}, RemovedComponents: []string{}, Warnings: []string{}}
		return emitUninstallResult(res, err, uf.asJSON, stdout, stderr)
	}
	resultFile := filepath.Join(tmpDir, "result.json")
	wArgs := append([]string{"__uninstall-worker", "--result-file", resultFile}, uf.extraArgs()...)
	cmd := exec.Command(workerExe, wArgs...)
	cmd.SysProcAttr = workerSysProc()
	cmd.Stdin = nil
	if err := cmd.Start(); err != nil {
		os.RemoveAll(tmpDir)
		res := &install.Result{OK: false, Error: err.Error(), Files: []string{}, Commands: []string{}, Conflicts: []string{}, RemovedComponents: []string{}, Warnings: []string{}}
		return emitUninstallResult(res, err, uf.asJSON, stdout, stderr)
	}
	_ = cmd.Wait()
	data, err := os.ReadFile(resultFile)
	if err != nil {
		res := &install.Result{OK: false, Error: "读取卸载工作进程结果失败: " + err.Error(), Files: []string{}, Commands: []string{}, Conflicts: []string{}, RemovedComponents: []string{}, Warnings: []string{}}
		return emitUninstallResult(res, err, uf.asJSON, stdout, stderr)
	}
	var res install.Result
	if err := json.Unmarshal(data, &res); err != nil {
		res = install.Result{OK: false, Error: "解析卸载结果失败: " + err.Error(), Files: []string{}, Commands: []string{}, Conflicts: []string{}, RemovedComponents: []string{}, Warnings: []string{}}
		return emitUninstallResult(&res, err, uf.asJSON, stdout, stderr)
	}
	return emitUninstallResult(&res, nil, uf.asJSON, stdout, stderr)
}

func runUninstallWorker(args []string) int {
	var uf uninstallFlags
	fs := flag.NewFlagSet("ag __uninstall-worker", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	uf.register(fs)
	resultFile := fs.String("result-file", "", "结果 JSON 文件路径")
	if err := fs.Parse(args); err != nil || *resultFile == "" {
		return 2
	}
	res, err := install.Uninstall(context.Background(), uf.options())
	if res == nil {
		res = &install.Result{OK: false, Files: []string{}, Commands: []string{}, Conflicts: []string{}, RemovedComponents: []string{}, Warnings: []string{}}
	}
	if err != nil {
		res.OK = false
		if res.Error == "" {
			res.Error = err.Error()
		}
	}
	data, _ := json.Marshal(res)
	tmp := *resultFile + ".tmp"
	if writeErr := os.WriteFile(tmp, data, 0600); writeErr == nil {
		_ = os.Rename(tmp, *resultFile)
		_ = os.Remove(tmp)
	}

	// 仅当本进程确实运行在系统临时目录下的 ag-uninstall-* 专属目录时，清理自身临时副本。
	if exe, e := os.Executable(); e == nil {
		dir := filepath.Dir(exe)
		rel, relErr := filepath.Rel(os.TempDir(), dir)
		if relErr == nil && strings.HasPrefix(rel, "ag-uninstall-") && !strings.Contains(rel, string(filepath.Separator)) {
			if cleanCmd := cleanupTempDirCmd(dir); cleanCmd.Start() == nil {
				_ = cleanCmd.Process.Release()
			}
		}
	}
	if res.OK {
		return 0
	}
	return 1
}

func copyExecutable(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0755)
	if err != nil {
		return err
	}
	_, cpErr := io.Copy(out, in)
	clErr := out.Close()
	if cpErr != nil {
		return cpErr
	}
	return clErr
}
