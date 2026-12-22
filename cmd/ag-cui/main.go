// agh（兼容名 ag-cui）是 AIgentum 完整 Agent 的前端交互进程：
// 静默拉起 ag-core 子进程（--pipe --link <id>），维护终端 UI——
// 默认打开的两行滚动思考窗口（行尾实时速度/上下文/耗时）、
// 流式 Markdown 渲染的正文输出、输出间歇的瞬态状态行，
// 并把 Ctrl+C 转换为协议层的 cancel 事件。
//
// 本文件只做进程装配：信号、ipc、UI 与输入循环的启动与生命周期；
// 渲染逻辑见 ui.go，输入逻辑见 input.go，可复用组件见 internal/cui。
package main

import (
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"sync"
	"time"

	"aigentum/internal/cui"
	"aigentum/internal/ipc"
	"aigentum/internal/protocol"
)

// 终端输入模式恢复（raw 模式退出保护）：os.Exit 跳过 defer，
// 所有退出路径必须显式调用 restoreTerminal。
var (
	restoreMu    sync.Mutex
	restoreInput func()
)

// setRestoreInput 由 inputLoop 登记 raw 模式恢复函数。
func setRestoreInput(f func()) {
	restoreMu.Lock()
	restoreInput = f
	restoreMu.Unlock()
}

// restoreTerminal 恢复终端输入模式（幂等）。
func restoreTerminal() {
	restoreMu.Lock()
	f := restoreInput
	restoreInput = nil
	restoreMu.Unlock()
	if f != nil {
		f()
	}
}

func main() {
	if len(os.Args) == 2 && (os.Args[1] == "-h" || os.Args[1] == "--help") {
		fmt.Printf("Usage: %s\n\nAIgentum — start the full coding agent in the current directory.\n", filepath.Base(os.Args[0]))
		fmt.Println("Config: ~/.config/aigentum/config.json or a trusted .aigentum.json")
		fmt.Println("Commands: /skills, /sessions, /resume [id], /new, /undo, /redo, /bye")
		return
	}

	// 尽早接管 Ctrl+C：若在 signal.Notify 注册前收到中断，
	// 进程会被默认处理器直接终止——表现为“直接退出且无任何输出”。
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, os.Interrupt)

	initTerminal()

	// 渲染管线调试日志：默认开启（写临时文件，不污染终端），
	// AIGENTUM_CUI_DEBUG=0 关闭。
	setupDebugLog()

	corePath, err := ipc.FindCoreBinary()
	if err != nil {
		fmt.Fprintf(os.Stderr, "ag-cui: %v\n", err)
		os.Exit(1)
	}

	linkID := ipc.GenerateLinkID()
	cui.Debugf("main: starting core=%s link=%s", corePath, linkID)
	link := &ipc.Link{CorePath: corePath, LinkID: linkID}
	if err := link.Start(); err != nil {
		fmt.Fprintf(os.Stderr, "ag-cui: %v\n", err)
		os.Exit(1)
	}
	defer link.Close()
	cui.Debugf("main: core started, log=%s", link.StderrLogPath())

	// 即时反馈：core 就绪（session_ready）前屏幕不再空白，
	// 就绪后该占位行会被擦除并替换为正式 banner。
	fmt.Print(cui.Dim + "starting ag-core..." + cui.Reset)

	ui := newUI(os.Stdout, terminalWidth, terminalHeight)
	go ui.renderLoop(link.Messages(), link.StderrLogPath())
	go ui.tickLoop()

	// 就绪看门狗：core 长时间未就绪时给出诊断线索，避免无提示挂死。
	go func() {
		select {
		case <-ui.readyCh:
		case <-time.After(10 * time.Second):
			fmt.Fprintf(os.Stderr, "\nag-cui: core not ready after 10s, core log: %s\n", link.StderrLogPath())
		}
	}()

	// Ctrl+C：运行中 -> 发送 cancel 优雅打断（1.5s 未恢复则强制退出）；
	// 空闲 -> 第二次退出。双击 ESC 亦可打断（见 input.go）。
	go func() {
		for range sigCh {
			if ui.busy() {
				_ = link.Send(protocol.Message{Type: protocol.TypeCancel})
				ui.note(cui.Yellow + "\n[cancelling... press Ctrl+C again to force quit]" + cui.Reset)
				select {
				case <-time.After(1500 * time.Millisecond):
					// 未退出则强制
				case <-sigCh:
				}
				if ui.busy() {
					ui.closing.Store(true)
					restoreTerminal()
					fmt.Fprintln(os.Stderr, "\nag-cui: forced exit")
					link.Close()
					os.Exit(130)
				}
			} else {
				ui.closing.Store(true)
				restoreTerminal()
				fmt.Fprintln(os.Stderr, "\nag-cui: bye")
				link.Close()
				os.Exit(0)
			}
		}
	}()

	inputLoop(link, ui)
	// 先登记主动退出，再请求 core 关闭，避免渲染协程把正常 EOF 当作崩溃。
	ui.closing.Store(true)
	_ = link.Send(protocol.Message{Type: protocol.TypeShutdown})
}

// setupDebugLog 初始化渲染管线调试日志（%TEMP%\ag-cui-debug.log）。
func setupDebugLog() {
	if os.Getenv("AIGENTUM_CUI_DEBUG") == "0" {
		return
	}
	// 追加模式（带 pid 起始行）：静默失败的启动仍留下痕迹，
	// 不会被下一次成功启动覆盖——用于区分"进程根本没起来"
	// （外部拦截/杀软）与"进了 main 但中途退出"。
	path := filepath.Join(os.TempDir(), "ag-cui-debug.log")
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return
	}
	cui.SetDebugLogger(f)
	cui.Debugf("main: debug log start, pid=%d", os.Getpid())
}
