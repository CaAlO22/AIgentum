// Package runner 执行用户已确认的 Shell 命令，提供超时/取消杀进程树、合并输出与有界捕获。
package runner

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"aigentum/terminal/internal/redact"
)

const (
	defaultTimeout       = 30 * time.Second
	defaultMaxModelBytes = 4096
	defaultMaxCmdBytes   = 8192
	captureTruncateMark  = "\n...[输出已截断]...\n"
)

// Request 是一次命令执行请求。
type Request struct {
	Shell         string
	Command       string
	Cwd           string
	Env           []string
	ExtraStripEnv []string
	Timeout       time.Duration
	MaxModelBytes int
	OnOutput      func(string)
}

// Result 是一次命令执行结果。
type Result struct {
	ExitCode  int    `json:"exit_code"`
	Output    string `json:"output"`
	Truncated bool   `json:"truncated"`
	TimedOut  bool   `json:"timed_out"`
	Cancelled bool   `json:"cancelled"`
	Ran       bool   `json:"ran"`
	Error     string `json:"error,omitempty"`
}

// StripEnv 剥离模型密钥、内部控制变量、BASH_ENV/ENV 及 extraNames 指定的变量，保留普通用户环境。
func StripEnv(env []string, extraNames ...string) []string {
	extra := make(map[string]struct{}, len(extraNames))
	for _, name := range extraNames {
		name = strings.TrimSpace(name)
		if name != "" {
			extra[strings.ToUpper(name)] = struct{}{}
		}
	}

	out := make([]string, 0, len(env))
	for _, kv := range env {
		key, val, hasEq := splitEnv(kv)
		if shouldStripKey(key, extra) {
			continue
		}
		if hasEq {
			out = append(out, key+"="+val)
		} else {
			out = append(out, key+"=")
		}
	}
	return out
}

func splitEnv(kv string) (key, val string, hasEq bool) {
	// Windows 存在 "=C:=C:\dir" 形式的驱动器当前目录项
	start := 0
	if strings.HasPrefix(kv, "=") {
		start = 1
	}
	idx := strings.IndexByte(kv[start:], '=')
	if idx < 0 {
		return kv, "", false
	}
	idx += start
	return kv[:idx], kv[idx+1:], true
}

func shouldStripKey(key string, extra map[string]struct{}) bool {
	upper := strings.ToUpper(key)
	if _, ok := extra[upper]; ok {
		return true
	}
	switch upper {
	case "OPENAI_API_KEY", "BASH_ENV", "ENV", "AG_RC":
		return true
	}
	if upper == "AIGENTUM_TERMINAL_HOME" {
		return false
	}
	if strings.HasPrefix(upper, "AIGENTUM_TERMINAL_") {
		return true
	}
	return false
}

// Run 执行一条已经用户批准的命令。
func Run(ctx context.Context, req Request) Result {
	res := Result{ExitCode: -1}

	if err := redact.CheckCommand(req.Command, defaultMaxCmdBytes); err != nil {
		res.Error = err.Error()
		return res
	}
	if ctx == nil {
		ctx = context.Background()
	}

	cwd := req.Cwd
	if cwd == "" {
		wd, err := os.Getwd()
		if err != nil {
			res.Error = "无法获取当前工作目录"
			return res
		}
		cwd = wd
	}
	st, err := os.Stat(cwd)
	if err != nil || !st.IsDir() {
		res.Error = "工作目录不存在或不是目录"
		return res
	}

	shell := strings.TrimSpace(req.Shell)
	if shell == "" {
		shell, err = defaultShell()
		if err != nil {
			res.Error = err.Error()
			return res
		}
	}

	maxModelBytes := req.MaxModelBytes
	if maxModelBytes <= 0 {
		maxModelBytes = defaultMaxModelBytes
	}
	timeout := req.Timeout
	if timeout <= 0 {
		timeout = defaultTimeout
	}

	env := req.Env
	if env == nil {
		env = os.Environ()
	}
	cmdEnv := StripEnv(env, req.ExtraStripEnv...)

	cmd := exec.Command(shell, "-c", req.Command)
	cmd.Dir = cwd
	cmd.Stdin = nil // 空设备 stdin，避免非交互子 Shell 等待输入
	cmd.Env = cmdEnv
	cmd.WaitDelay = 3 * time.Second
	configureSysProc(cmd)

	pr, pw, err := os.Pipe()
	if err != nil {
		res.Error = "创建输出管道失败"
		return res
	}
	defer pr.Close()
	cmd.Stdout = pw
	cmd.Stderr = pw

	if ctxErr := ctx.Err(); ctxErr != nil {
		_ = pw.Close()
		if errors.Is(ctxErr, context.DeadlineExceeded) {
			res.TimedOut = true
		} else {
			res.Cancelled = true
		}
		return res
	}

	if err := cmd.Start(); err != nil {
		_ = pw.Close()
		res.Error = redact.StripANSI(err.Error())
		return res
	}
	res.Ran = true
	// 父进程关闭写端，子进程及其子代全部退出后读端才能收到 EOF
	_ = pw.Close()

	killTree, cleanupTree := newTreeKiller(cmd)
	defer cleanupTree()

	timer := time.NewTimer(timeout)
	defer timer.Stop()

	captureBudget := maxModelBytes * 4
	if captureBudget < 64*1024 {
		captureBudget = 64 * 1024
	}
	if captureBudget > 4*1024*1024 {
		captureBudget = 4 * 1024 * 1024
	}
	capBuf := &capture{}
	capBuf.init(captureBudget)

	readDone := make(chan struct{})
	go func() {
		defer close(readDone)
		buf := make([]byte, 8192)
		var pending []byte
		flush := func(n int) {
			if n <= 0 {
				return
			}
			chunk := string(pending[:n])
			copy(pending, pending[n:])
			pending = pending[:len(pending)-n]
			if req.OnOutput != nil {
				clean := redact.StripANSI(chunk)
				clean, _ = redact.Secrets(clean)
				if clean != "" {
					req.OnOutput(clean)
				}
			}
		}
		for {
			nr, rerr := pr.Read(buf)
			if nr > 0 {
				p := buf[:nr]
				capBuf.add(p)
				pending = append(pending, p...)
				if idx := bytes.LastIndexByte(pending, '\n'); idx >= 0 {
					flush(idx + 1)
				} else if len(pending) >= 16*1024 {
					flush(len(pending))
				}
			}
			if rerr != nil {
				flush(len(pending))
				return
			}
		}
	}()

	waitCh := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(waitCh)
	}()

	var timedOut, cancelled bool
	select {
	case <-waitCh:
	case <-timer.C:
		timedOut = true
		killTree()
		waitAfterKill(waitCh, cmd)
	case <-ctx.Done():
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			timedOut = true
		} else {
			cancelled = true
		}
		killTree()
		waitAfterKill(waitCh, cmd)
	}

	// 正常退出时也清理作业对象句柄中可能残留的后台子进程，避免孤儿持有管道
	cleanupTree()

	select {
	case <-readDone:
	case <-time.After(2 * time.Second):
		_ = pr.Close()
		<-readDone
	}

	raw, capTrunc := capBuf.string()
	out, sanTrunc := redact.SanitizeForModel(raw, maxModelBytes)

	res.Output = out
	res.Truncated = capTrunc || sanTrunc
	res.TimedOut = timedOut
	res.Cancelled = cancelled
	if cmd.ProcessState != nil {
		res.ExitCode = cmd.ProcessState.ExitCode()
	} else if !timedOut && !cancelled {
		res.ExitCode = -1
	}
	return res
}

func waitAfterKill(waitCh <-chan struct{}, cmd *exec.Cmd) {
	select {
	case <-waitCh:
		return
	case <-time.After(5 * time.Second):
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
	}
	select {
	case <-waitCh:
	case <-time.After(3 * time.Second):
	}
}

type capture struct {
	head  []byte
	tail  []byte
	total int64
}

func (c *capture) init(budget int) {
	half := budget / 2
	c.head = make([]byte, 0, half)
	c.tail = make([]byte, 0, budget-half)
}

func (c *capture) add(p []byte) {
	c.total += int64(len(p))
	if len(c.head) < cap(c.head) {
		need := cap(c.head) - len(c.head)
		if need > len(p) {
			need = len(p)
		}
		c.head = append(c.head, p[:need]...)
		p = p[need:]
	}
	if len(p) == 0 {
		return
	}
	tailCap := cap(c.tail)
	if len(p) >= tailCap {
		c.tail = append(c.tail[:0], p[len(p)-tailCap:]...)
		return
	}
	if len(c.tail)+len(p) <= tailCap {
		c.tail = append(c.tail, p...)
		return
	}
	drop := len(c.tail) + len(p) - tailCap
	copy(c.tail, c.tail[drop:])
	c.tail = c.tail[:len(c.tail)-drop]
	c.tail = append(c.tail, p...)
}

func (c *capture) string() (string, bool) {
	if c.total <= int64(len(c.head)+len(c.tail)) {
		b := make([]byte, 0, len(c.head)+len(c.tail))
		b = append(b, c.head...)
		b = append(b, c.tail...)
		return string(b), false
	}
	b := make([]byte, 0, len(c.head)+len(captureTruncateMark)+len(c.tail))
	b = append(b, c.head...)
	b = append(b, captureTruncateMark...)
	b = append(b, c.tail...)
	return string(b), true
}

func isBadWindowsBash(p string) bool {
	l := strings.ToLower(strings.ReplaceAll(p, "/", `\`))
	return strings.Contains(l, `\system32\`) || strings.HasSuffix(l, `\system32`) ||
		strings.Contains(l, `\windowsapps\`) || strings.Contains(l, `\syswow64\`)
}

func isFile(p string) bool {
	if p == "" {
		return false
	}
	st, err := os.Stat(p)
	return err == nil && !st.IsDir()
}

func defaultShell() (string, error) {
	if runtime.GOOS == "windows" {
		var candidates []string
		if pf := os.Getenv("ProgramFiles"); pf != "" {
			candidates = append(candidates, filepath.Join(pf, "Git", "bin", "bash.exe"))
		}
		candidates = append(candidates, `C:\Program Files\Git\bin\bash.exe`)
		if pf86 := os.Getenv("ProgramFiles(x86)"); pf86 != "" {
			candidates = append(candidates, filepath.Join(pf86, "Git", "bin", "bash.exe"))
		}
		candidates = append(candidates, `C:\Program Files (x86)\Git\bin\bash.exe`)
		if lad := os.Getenv("LOCALAPPDATA"); lad != "" {
			candidates = append(candidates, filepath.Join(lad, "Programs", "Git", "bin", "bash.exe"))
		}
		for _, c := range candidates {
			if isFile(c) {
				return c, nil
			}
		}
		for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
			dir = strings.TrimSpace(dir)
			if dir == "" {
				continue
			}
			p := filepath.Join(dir, "bash.exe")
			if isFile(p) && !isBadWindowsBash(p) {
				return p, nil
			}
		}
		if p, err := exec.LookPath("bash"); err == nil && !isBadWindowsBash(p) {
			return p, nil
		}
		return "", fmt.Errorf("未找到 Git Bash 可执行文件")
	}

	if p, err := exec.LookPath("bash"); err == nil {
		return p, nil
	}
	for _, p := range []string{"/bin/bash", "/usr/bin/bash"} {
		if isFile(p) {
			return p, nil
		}
	}
	return "", errors.New("未找到 bash Shell")
}
