// channel.go：session 通道（RFC 4254 §5-6）。
// 提供 io.WriteCloser 风格的写入（受对端窗口与 maxPacket 约束、
// 自动分片）与面向行编辑器的 NextByte 超时读取；
// 维护 pty 尺寸（pty-req / window-change 更新）。
package sshserver

import (
	"errors"
	"io"
	"sync"
	"sync/atomic"
	"time"
)

const (
	// ourWindow 我方接收初始窗口（对端 -> 本端流量上限）。
	ourWindow = 2 << 20
	// ourMaxPacket 我方单包数据上限。
	ourMaxPacket = 32768
	// adjustThreshold 触发 WINDOW_ADJUST 的累计消费字节数。
	adjustThreshold = 64 << 10
)

// ErrTimeout 由 NextByte 在等待超时且无数据时返回。
var ErrTimeout = errors.New("sshserver: read timeout")

// ErrChannelClosed 通道已关闭（对端关闭或连接断开）。
var ErrChannelClosed = errors.New("sshserver: channel closed")

// Channel 一条已打开的 session 通道。
type Channel struct {
	conn     *conn
	id       uint32 // 我方通道号
	remoteID uint32

	peerMaxPacket uint32 // 对端单包上限（约束我方发送分片）

	// pty 状态（pty-req / window-change 更新）
	term          string
	width, height atomic.Int32

	mu        sync.Mutex
	win       int64 // 对端接收窗口余额（我方可发送量）
	pend      []byte
	eof       bool // 对端已发 EOF
	closed    bool // 通道已关闭（任一方向 close 或连接断开）
	closeSent bool // 我方已发出 CHANNEL_CLOSE
	eofSent   bool // 我方已发出 CHANNEL_EOF
	started   bool // shell 已请求
	consumed  int  // 自上次 WINDOW_ADJUST 以来已消费字节

	dataSignal chan struct{} // 新数据可读
	winSignal  chan struct{} // 发送窗口恢复 / 通道关闭
}

func newChannel(c *conn, remoteID uint32, win uint32, maxPacket uint32) *Channel {
	if maxPacket == 0 || maxPacket > ourMaxPacket {
		maxPacket = ourMaxPacket
	}
	if win == 0 {
		win = ourWindow
	}
	return &Channel{
		conn:          c,
		id:            0,
		remoteID:      remoteID,
		peerMaxPacket: maxPacket,
		win:           int64(win),
		dataSignal:    make(chan struct{}, 1),
		winSignal:     make(chan struct{}, 1),
	}
}

func signalOnce(ch chan struct{}) {
	select {
	case ch <- struct{}{}:
	default:
	}
}

// Width 返回终端宽度（列）；未请求 pty 时回落 80。
func (ch *Channel) Width() int {
	if w := ch.width.Load(); w > 0 {
		return int(w)
	}
	return 80
}

// Height 返回终端高度（行）；未请求 pty 时回落 24。
func (ch *Channel) Height() int {
	if h := ch.height.Load(); h > 0 {
		return int(h)
	}
	return 24
}

// Term 返回 pty-req 请求的终端类型（可为空）。
func (ch *Channel) Term() string { return ch.term }

// ---- 收包路径（连接主循环调用） ----

// incoming 处理对端发来的 CHANNEL_DATA。
func (ch *Channel) incoming(data []byte) {
	ch.mu.Lock()
	ch.pend = append(ch.pend, data...)
	ch.mu.Unlock()
	signalOnce(ch.dataSignal)
}

// adjust 处理对端 WINDOW_ADJUST。
func (ch *Channel) adjust(n uint32) {
	ch.mu.Lock()
	ch.win += int64(n)
	ch.mu.Unlock()
	signalOnce(ch.winSignal)
}

// handleEof 处理对端 CHANNEL_EOF：已有数据仍可读取，读空后返回 EOF。
func (ch *Channel) handleEof() {
	ch.mu.Lock()
	ch.eof = true
	ch.mu.Unlock()
	signalOnce(ch.dataSignal)
}

// handleRemoteClose 处理对端 CHANNEL_CLOSE。
func (ch *Channel) handleRemoteClose() {
	ch.markClosed()
	ch.sendCloseOnce()
}

// ---- 读取（行编辑器串行调用） ----

// NextByte 读取一个字节。d <= 0 表示无限等待；
// 等待超时且无数据时返回 ErrTimeout；通道关闭且数据耗尽后返回 io.EOF。
func (ch *Channel) NextByte(d time.Duration) (byte, error) {
	for {
		ch.mu.Lock()
		if len(ch.pend) > 0 {
			b := ch.pend[0]
			ch.pend = ch.pend[1:]
			ch.consumed++
			adjust := 0
			if ch.consumed >= adjustThreshold {
				adjust = ch.consumed
				ch.consumed = 0
			}
			ch.mu.Unlock()
			if adjust > 0 {
				// 消费足够多后归还接收窗口，维持对端发送能力
				_ = ch.conn.writePacket(windowAdjustPacket(ch.remoteID, adjust))
			}
			return b, nil
		}
		if ch.eof || ch.closed {
			ch.mu.Unlock()
			return 0, io.EOF
		}
		ch.mu.Unlock()

		var timeout <-chan time.Time
		var timer *time.Timer
		if d > 0 {
			timer = time.NewTimer(d)
			timeout = timer.C
		}
		select {
		case <-ch.dataSignal:
		case <-ch.winSignal:
		case <-ch.conn.dead:
		case <-timeout:
			timer.Stop()
			return 0, ErrTimeout
		}
		if timer != nil {
			timer.Stop()
		}
	}
}

// ---- 写入（UI 渲染 goroutine 调用，线程安全） ----

// Write 向对端发送通道数据（自动分片并遵守流控窗口）。
func (ch *Channel) Write(p []byte) (int, error) {
	total := 0
	for len(p) > 0 {
		ch.mu.Lock()
		if ch.closed {
			ch.mu.Unlock()
			return total, ErrChannelClosed
		}
		take := len(p)
		if int64(take) > ch.win {
			take = int(ch.win)
		}
		if uint32(take) > ch.peerMaxPacket {
			take = int(ch.peerMaxPacket)
		}
		if take > ourMaxPacket {
			take = ourMaxPacket
		}
		if take <= 0 {
			ch.mu.Unlock()
			select {
			case <-ch.winSignal:
			case <-ch.conn.dead:
			}
			continue
		}
		ch.win -= int64(take)
		ch.mu.Unlock()

		if err := ch.conn.writePacket(channelDataPacket(ch.remoteID, p[:take])); err != nil {
			return total, err
		}
		p = p[take:]
		total += take
	}
	return total, nil
}

// ---- 关闭 ----

// Close 主动关闭通道：先发 CHANNEL_EOF 再发 CHANNEL_CLOSE（对齐 sshd
// 的收尾顺序，幂等）。
func (ch *Channel) Close() error {
	ch.markClosed()
	ch.sendEofOnce()
	ch.sendCloseOnce()
	return nil
}

// markClosed 置关闭态并唤醒所有等待者。
func (ch *Channel) markClosed() {
	ch.mu.Lock()
	ch.closed = true
	ch.mu.Unlock()
	signalOnce(ch.dataSignal)
	signalOnce(ch.winSignal)
}

// sendCloseOnce 发送 CHANNEL_CLOSE（仅一次；失败忽略——连接已断）。
func (ch *Channel) sendCloseOnce() {
	ch.mu.Lock()
	sent := ch.closeSent
	ch.closeSent = true
	ch.mu.Unlock()
	if sent {
		return
	}
	b := []byte{msgChannelClose}
	b = appendU32(b, ch.remoteID)
	_ = ch.conn.writePacket(b)
}

// sendEofOnce 发送 CHANNEL_EOF（仅一次；失败忽略——连接已断）。
func (ch *Channel) sendEofOnce() {
	ch.mu.Lock()
	sent := ch.eofSent
	ch.eofSent = true
	ch.mu.Unlock()
	if sent {
		return
	}
	b := []byte{msgChannelEof}
	b = appendU32(b, ch.remoteID)
	_ = ch.conn.writePacket(b)
}

func windowAdjustPacket(remoteID uint32, n int) []byte {
	b := []byte{msgWindowAdjust}
	b = appendU32(b, remoteID)
	b = appendU32(b, uint32(n))
	return b
}

func channelDataPacket(remoteID uint32, data []byte) []byte {
	b := []byte{msgChannelData}
	b = appendU32(b, remoteID)
	b = appendString(b, data)
	return b
}
