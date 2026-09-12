// session.go：SSH 会话胶水。每个远端 shell 请求在此拉起一个
// ag-core 子进程（--pipe --link），把 SSH 通道桥接到协议管线：
// 通道输入 -> 行编辑器 -> 协议消息；协议消息 -> 远端 UI -> 通道输出。
// 会话工作目录为 ag-remote 的启动目录。
package main

import (
	"bytes"
	"fmt"
	"io"
	"time"

	"aigentum/internal/cui"
	"aigentum/internal/ipc"
	"aigentum/internal/protocol"
	"aigentum/internal/sshserver"
)

// runSession 运行一条远端会话（sshserver 的 shell Handler，阻塞直至会话结束）。
func runSession(ch *sshserver.Channel, corePath string) {
	linkID := ipc.GenerateLinkID()
	u := newRemoteUI(newCRLFWriter(ch), ch.Width, ch.Height)
	defer close(u.stopTick)
	defer ch.Close()

	link := &ipc.Link{CorePath: corePath, LinkID: linkID}
	if err := link.Start(); err != nil {
		fmt.Fprintf(u.out, "ag-remote: start ag-core failed: %v\n", err)
		return
	}
	defer link.Close()

	// 即时反馈：core 就绪（session_ready）前的占位行，就绪后被擦除。
	fmt.Fprint(u.out, cui.Dim+"starting ag-core..."+cui.Reset)

	go u.renderLoop(link.Messages(), link.StderrLogPath())
	go u.tickLoop()

	// 就绪看门狗：core 长时间未就绪时给出诊断线索。
	go func() {
		select {
		case <-u.readyCh:
		case <-time.After(10 * time.Second):
			fmt.Fprintf(u.out, "\nag-remote: core not ready after 10s, core log: %s\n", link.StderrLogPath())
		}
	}()

	ed := &editor{u: u, link: link, ch: ch}
	ed.inputLoop() // 阻塞：SSH 断开 / 用户退出 / core 退出
	_ = link.Send(protocol.Message{Type: protocol.TypeShutdown})
}

// crlfWriter 把输出中的 "\n" 翻译为 "\r\n"。
// SSH 客户端 pty 处于 raw 模式时 LF 只下移不回列，必须显式回车；
// 已有的 "\r\n" 保持不变（跨 Write 边界也正确）。
type crlfWriter struct {
	w       io.Writer
	last    byte
	started bool
}

func newCRLFWriter(w io.Writer) *crlfWriter { return &crlfWriter{w: w} }

func (c *crlfWriter) Write(p []byte) (int, error) {
	if bytes.IndexByte(p, '\n') < 0 {
		n, err := c.w.Write(p)
		if n > 0 {
			c.last = p[n-1]
			c.started = true
		}
		return n, err
	}
	var buf bytes.Buffer
	for _, b := range p {
		if b == '\n' && !(c.started && c.last == '\r') {
			buf.WriteByte('\r')
		}
		buf.WriteByte(b)
		c.last = b
		c.started = true
	}
	if _, err := c.w.Write(buf.Bytes()); err != nil {
		return 0, err
	}
	return len(p), nil
}
