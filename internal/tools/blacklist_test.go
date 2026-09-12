package tools

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// 早先的子串匹配黑名单能被这些写法绕过，argv 级判定必须全部拦下。
func TestBlacklistBypassAttempts(t *testing.T) {
	cases := []string{
		// rm -rf 的等价变体
		"rm -rf /",
		"rm  -rf  /", // 双空格
		"rm -r -f /", // 参数分离
		"rm -fr /",
		"rm --recursive --force /",
		"rm -rf /*",
		"rm -rf //",
		"rm -rf ~",
		"rm -rf $HOME",
		"rm -rf ${HOME}",
		"rm -rf ~/*",
		"cd /tmp && rm -rf /", // 分段执行
		"echo hi; rm -rf /",
		"true || rm -rf /",
		// 擦盘
		"dd if=/dev/urandom of=/dev/sda", // 不在旧名单里（旧名单只有 /dev/zero）
		"dd of=/dev/nvme0n1 if=/dev/zero",
		"dd if=/dev/zero of=/dev/mmcblk0",
		"mkfs.ext4 /dev/sda1",
		// 电源/运行级别
		"shutdown -h now",
		"systemctl poweroff",
		"init 0",
		"reboot",
		// git 破坏性操作
		"git push --force origin main",
		"git push -f",
		"git reset --hard HEAD~1",
		"git clean -fd",
		"git checkout -- .",
		// 权限与磁盘
		"chmod -R 777 /",
		"chmod -R a+rwx /",
		"chown -R root /",
		// Windows
		"del /f /s /q c:\\",
		"rd /s /q c:\\",
		"format c:",
		"remove-item -recurse -force c:\\",
		// 注册表
		"reg delete HKLM\\Software\\Foo",
	}
	for _, c := range cases {
		if reason := dangerousCommand(c); reason == "" {
			t.Errorf("NOT BLOCKED: %q", c)
		}
	}
}

// 正常命令不能被误伤，否则沙箱会变得不可用。
func TestBlacklistAllowsNormalCommands(t *testing.T) {
	cases := []string{
		"go test ./...",
		"go build -o bin/app ./cmd/app",
		"git status",
		"git commit -m 'update'",
		"git diff HEAD~1",
		"npm install",
		"npm run build",
		"ls -la",
		"cat README.md",
		"python -m pytest tests/",
		"rm -rf build", // 清理构建产物
		"rm -rf node_modules",
		"rm -rf ~/old-project", // 家目录下的具体子目录，非家目录本身
		"rm -f tmp.log",
		"dd if=/dev/zero of=disk.img bs=1M count=10", // 创建镜像文件，非块设备
		"chmod +x script.sh",
		"grep -R 'TODO' ./internal",
		`echo 'rm -rf /' > note.txt`, // 被引号包裹的字面量，程序是 echo
		"del build.log",
		"git clean -n", // 只预览不删除
	}
	for _, c := range cases {
		if reason := dangerousCommand(c); reason != "" {
			t.Errorf("FALSE POSITIVE: %q -> %s", c, reason)
		}
	}
}

// 分词器：引号内的空格与分隔符不应被拆开。
func TestTokenizeHandlesQuotes(t *testing.T) {
	got := tokenize(`echo "a b c" 'd e'`)
	want := []string{"echo", `"a b c"`, `'d e'`}
	if len(got) != len(want) {
		t.Fatalf("tokenize = %q, want %q", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("tokenize[%d] = %q, want %q", i, got[i], want[i])
		}
	}

	// 引号内的分号不应分段
	segs := splitSegments(`echo "a;b" ; rm -rf /`)
	if len(segs) != 2 {
		t.Fatalf("splitSegments = %q, want 2 segments", segs)
	}
}

// M4：沙箱内的符号链接不得把文件操作导向沙箱之外。
func TestScopeBlocksSymlinkEscape(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("creating symlinks usually requires elevated privileges on Windows")
	}
	d, root := newTestScope(t)

	outside := t.TempDir()
	if err := writeFileRaw(filepath.Join(outside, "secret.txt"), "top secret"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "link")); err != nil {
		t.Skipf("cannot create symlink: %v", err)
	}

	_, err := d.Execute(ToolReadFile, `{"path":"link/secret.txt"}`)
	if err == nil || !strings.Contains(err.Error(), "SCOPE VIOLATION") {
		t.Fatalf("symlink escape not blocked: %v", err)
	}
	_, err = d.Execute(ToolWriteFile, `{"path":"link/pwned.txt","content":"x"}`)
	if err == nil || !strings.Contains(err.Error(), "SCOPE VIOLATION") {
		t.Fatalf("symlink write escape not blocked: %v", err)
	}
}

// M3：命令必须在超时上限内被终止，而不是无限挂起。
func TestShellTimeoutKillsLongCommand(t *testing.T) {
	old := ShellTimeout
	ShellTimeout = 400 * time.Millisecond
	t.Cleanup(func() { ShellTimeout = old })

	d, _ := newTestScope(t)
	// 会持续 30 秒的命令
	cmd := "sleep 30"
	if runtime.GOOS == "windows" {
		cmd = "timeout /t 30 /nobreak >nul"
	}

	start := time.Now()
	out, err := d.Execute(ToolShell, `{"command":"`+cmd+`"}`)
	elapsed := time.Since(start)

	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	// 关键断言：没有等到 30 秒
	if elapsed > 10*time.Second {
		t.Fatalf("command was not terminated promptly (elapsed %s)", elapsed)
	}
	if !strings.Contains(out, "timed out") {
		t.Fatalf("output should report the timeout; got:\n%s", out)
	}
}

// M3：cappedBuffer 超出上限后丢弃多余内容，但仍向写入方报告"全部写入"。
// 后者是关键：返回短写会让 exec 的拷贝 goroutine 停止排空管道，
// 子进程随即阻塞在写操作上，Wait 永远不返回。
func TestCappedBufferTruncatesButDrains(t *testing.T) {
	var b cappedBuffer
	b.limit = 10

	n, err := b.Write([]byte("0123456789"))
	if err != nil || n != 10 {
		t.Fatalf("first write: n=%d err=%v", n, err)
	}
	if b.truncated {
		t.Fatal("should not be marked truncated yet")
	}

	// 超出上限：仍报告全部写入（保证管道被排空），但内容被丢弃
	n, err = b.Write([]byte("XXXXXXXXXX"))
	if err != nil {
		t.Fatalf("overflow write returned error: %v", err)
	}
	if n != 10 {
		t.Fatalf("overflow write must report len(p) to keep draining; got %d", n)
	}
	if !b.truncated {
		t.Fatal("expected truncated flag")
	}
	if got := string(b.Bytes()); got != "0123456789" {
		t.Fatalf("captured content = %q, want the first 10 bytes only", got)
	}
}

// M3：真实命令产生超过捕获上限的输出时，工具必须及时返回、结果有界（不 OOM），
// 且明确告知被截断。
func TestShellOutputIsCapped(t *testing.T) {
	d, root := newTestScope(t)

	// 先落盘一个大于捕获上限的文件，再一次性输出它。
	// 比起让 shell 循环 echo，这种方式快得多，避免拖慢并行执行的其它包。
	big := filepath.Join(root, "big.txt")
	payload := bytes.Repeat([]byte("0123456789"), maxShellOutput/10+1024)
	if err := writeFileRaw(big, string(payload)); err != nil {
		t.Fatal(err)
	}
	// 仅在含空白时加引号；不能 strconv.Quote，
	// 那会把 Windows 路径的反斜杠加倍，cmd.exe 会报语法错误。
	quoted := big
	if strings.ContainsAny(quoted, " \t") {
		if runtime.GOOS == "windows" {
			quoted = `"` + quoted + `"`
		} else {
			quoted = "'" + quoted + "'"
		}
	}
	cmd := "cat " + quoted
	if runtime.GOOS == "windows" {
		cmd = "type " + quoted
	}

	// 经 JSON 编码传参：Windows 路径含反斜杠，直接字符串拼接会破坏 JSON。
	args, err := json.Marshal(map[string]string{"command": cmd})
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	out, err := d.Execute(ToolShell, string(args))
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if elapsed := time.Since(start); elapsed > 30*time.Second {
		t.Fatalf("command did not finish promptly (elapsed %s)", elapsed)
	}
	if len(out) > maxShellOutput+64*1024 {
		t.Fatalf("output not capped: %d bytes", len(out))
	}
	if !strings.Contains(out, "truncated") {
		t.Fatalf("output should report truncation; got %d bytes:\n%.200s", len(out), out)
	}
}
