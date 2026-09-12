// server.go：连接状态机——版本交换、KEX（含重协商）、用户认证、
// 连接协议分发（全局请求 / 通道生命周期）。每个 TCP 连接一个
// serveConn goroutine；shell 会话由 Config.Handler 在独立 goroutine 运行。
package sshserver

import (
	"bufio"
	"crypto/ed25519"
	"fmt"
	"io"
	"log"
	"net"
	"strings"
	"sync"
	"time"
)

// Config SSH 服务端配置。
type Config struct {
	// Password 密码认证口令；空串表示禁用密码认证。
	Password string
	// HostKey ssh-ed25519 主机密钥（必填）。
	HostKey ed25519.PrivateKey
	// AuthorizedKeys publickey 认证白名单（可为空）。
	AuthorizedKeys []ed25519.PublicKey
	// Handler shell 请求回调：在此阻塞运行整个远端会话，
	// 返回后通道被关闭。每个连接最多触发一次。
	Handler func(ch *Channel)
	// Log 可选日志（连接生命周期/认证事件）。
	Log *log.Logger
	// HandshakeTimeout 版本交换+KEX+认证的总超时（默认 30s）。
	HandshakeTimeout time.Duration
}

// Serve 在 listener 上循环接受连接；每个连接一个 goroutine。
// 阻塞直至 Accept 出错（监听器关闭）。
func Serve(ln net.Listener, cfg *Config) error {
	for {
		nc, err := ln.Accept()
		if err != nil {
			return err
		}
		go func() {
			defer nc.Close()
			if tc, ok := nc.(*net.TCPConn); ok {
				_ = tc.SetNoDelay(true)
			}
			serveConn(nc, cfg)
		}()
	}
}

// readWriter 组合独立的读写端（bufio.Reader + net.Conn 写侧）。
type readWriter struct {
	r io.Reader
	w io.Writer
}

func (rw readWriter) Read(p []byte) (int, error)  { return rw.r.Read(p) }
func (rw readWriter) Write(p []byte) (int, error) { return rw.w.Write(p) }

// conn 一条 SSH 连接的完整状态。
type conn struct {
	cfg        *Config
	nc         net.Conn
	br         *bufio.Reader
	tr         *transport
	remoteAddr string

	clientVersion    string
	sessionID        []byte // 首次 KEX 的交换哈希，之后不变
	kexDone          bool
	serviceRequested bool
	authed           bool
	user             string
	authTries        int

	sessionCh *Channel
	deferred  [][]byte // 重协商期间暂存的非 KEX 包

	dead     chan struct{}
	deadOnce sync.Once
}

// writePacket 发送一个包（transport 内部有写锁，可多 goroutine 调用）。
func (c *conn) writePacket(payload []byte) error { return c.tr.writePacket(payload) }

func (c *conn) logf(format string, args ...any) {
	if c.cfg.Log != nil {
		c.cfg.Log.Printf("conn %s: "+format, append([]any{c.remoteAddr}, args...)...)
	}
}

// serveConn 处理一条完整连接。
func serveConn(nc net.Conn, cfg *Config) {
	c := &conn{
		cfg:        cfg,
		nc:         nc,
		br:         bufio.NewReaderSize(nc, 4096),
		remoteAddr: nc.RemoteAddr().String(),
		dead:       make(chan struct{}),
	}
	c.tr = newTransport(readWriter{r: c.br, w: nc})
	defer c.teardown()

	timeout := cfg.HandshakeTimeout
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	_ = nc.SetDeadline(time.Now().Add(timeout))

	if err := c.exchangeVersion(); err != nil {
		c.logf("version exchange failed: %v", err)
		return
	}
	if err := c.loop(); err != nil && err != errDisconnected {
		c.logf("connection ended: %v", err)
	}
}

// teardown 关闭连接并唤醒所有等待者（通道读写/行编辑器）。
func (c *conn) teardown() {
	c.deadOnce.Do(func() { close(c.dead) })
	if c.sessionCh != nil {
		c.sessionCh.markClosed()
	}
	_ = c.nc.Close()
}

// exchangeVersion 发送本端版本串并读取对端版本（RFC 4253 §4）。
// 容忍对端前置的非 SSH 行（最多 8KB）。
func (c *conn) exchangeVersion() error {
	if _, err := io.WriteString(c.nc, serverVersion+"\r\n"); err != nil {
		return err
	}
	total := 0
	for i := 0; i < 64; i++ {
		line, err := c.br.ReadString('\n')
		total += len(line)
		if total > 8192 {
			return fmt.Errorf("sshserver: version banner too long")
		}
		v := strings.TrimRight(line, "\r\n")
		if strings.HasPrefix(v, "SSH-") {
			if !strings.HasPrefix(v, "SSH-2.0-") && !strings.HasPrefix(v, "SSH-1.99-") {
				return fmt.Errorf("sshserver: unsupported protocol version %q", truncate(v, 16))
			}
			c.clientVersion = v
			return nil
		}
		if err != nil {
			return err
		}
	}
	return fmt.Errorf("sshserver: no version string received")
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}

// loop 主分发循环。
func (c *conn) loop() error {
	for {
		// 重协商（RFC 4253 §9）：收发数据量或会话时长达到阈值后，
		// 由服务端主动发起一次新的密钥交换。
		// 仅在认证后进行——认证前由握手超时兜底。
		if c.authed && c.tr.shouldRekey() {
			if err := c.runKex(nil); err != nil {
				return err
			}
		}
		payload, err := c.nextPacket()
		if err != nil {
			return err
		}
		if err := c.dispatch(payload); err != nil {
			return err
		}
	}
}

// nextPacket 优先消费重协商期间暂存的包。
func (c *conn) nextPacket() ([]byte, error) {
	if len(c.deferred) > 0 {
		p := c.deferred[0]
		c.deferred = c.deferred[1:]
		return p, nil
	}
	return c.tr.readPacket()
}

// dispatch 处理一条消息。
func (c *conn) dispatch(payload []byte) error {
	msg := payload[0]

	if !c.authed {
		switch msg {
		case msgKexInit, msgIgnore, msgDebug, msgUnimplemented, msgDisconnect, msgExtInfo:
			// 认证前允许
		case msgServiceRequest, msgUserauthRequest:
			if !c.kexDone {
				c.sendDisconnect(discProtocolError, "key exchange must complete first")
				return fmt.Errorf("sshserver: auth message before kex")
			}
		default:
			c.sendDisconnect(discProtocolError, "authentication required")
			return fmt.Errorf("sshserver: message %d before authentication", msg)
		}
	} else {
		switch msg {
		case msgServiceRequest, msgUserauthRequest:
			c.sendDisconnect(discProtocolError, "already authenticated")
			return fmt.Errorf("sshserver: auth message after authentication")
		}
	}

	switch msg {
	case msgKexInit:
		ki, err := parseKexInit(payload)
		if err != nil {
			return err
		}
		if err := c.runKex(ki); err != nil {
			return err
		}
		c.kexDone = true
		return nil

	case msgServiceRequest:
		return c.handleServiceRequest(payload)

	case msgUserauthRequest:
		return c.handleUserauth(payload)

	case msgGlobalRequest:
		return c.handleGlobalRequest(payload)

	case msgChannelOpen:
		return c.handleChannelOpen(payload)

	case msgChannelRequest:
		return c.handleChannelRequest(payload)

	case msgChannelData:
		return c.handleChannelData(payload)

	case msgWindowAdjust:
		return c.handleWindowAdjust(payload)

	case msgChannelEof:
		return c.handleChannelEof(payload)

	case msgChannelClose:
		return c.handleChannelClose(payload)

	case msgDisconnect:
		return errDisconnected

	case msgIgnore, msgDebug, msgUnimplemented, msgExtInfo:
		return nil

	case msgNewKeys:
		return fmt.Errorf("sshserver: unexpected NEWKEYS")

	default:
		// 未知消息按 RFC 4253 §11.4 回 UNIMPLEMENTED（seq 为最近接收包）
		b := []byte{msgUnimplemented}
		b = appendU32(b, c.tr.in.seq-1)
		return c.writePacket(b)
	}
}

// handleServiceRequest 处理 SERVICE_REQUEST（仅接受 ssh-userauth）。
func (c *conn) handleServiceRequest(payload []byte) error {
	r := newPktReader(payload)
	r.u8()
	svc := string(r.str())
	if !r.ok() || svc != "ssh-userauth" || c.serviceRequested {
		c.sendDisconnect(discProtocolError, "bad service request")
		return fmt.Errorf("sshserver: bad service request")
	}
	c.serviceRequested = true
	return c.writePacket(appendGoString([]byte{msgServiceAccept}, "ssh-userauth"))
}

// handleGlobalRequest 处理全局请求：一律拒绝（不提供端口转发等能力），
// keepalive 类请求由此获得应答从而保活。
func (c *conn) handleGlobalRequest(payload []byte) error {
	r := newPktReader(payload)
	r.u8()
	_ = r.str() // name
	wantReply := r.boolv()
	if wantReply {
		return c.writePacket([]byte{msgRequestFailure})
	}
	return nil
}

// handleChannelOpen 处理 CHANNEL_OPEN：仅支持一条 session 通道。
func (c *conn) handleChannelOpen(payload []byte) error {
	r := newPktReader(payload)
	r.u8()
	ctype := string(r.str())
	sender := r.u32()
	win := r.u32()
	maxPacket := r.u32()
	if !r.ok() {
		return errMalformed
	}
	if ctype == "session" {
		if c.sessionCh != nil {
			return c.channelOpenFailure(sender, openFailResourceShortage, "session channel already open")
		}
		ch := newChannel(c, sender, win, maxPacket)
		c.sessionCh = ch
		reply := []byte{msgChannelOpenConf}
		reply = appendU32(reply, sender)
		reply = appendU32(reply, ch.id)
		reply = appendU32(reply, ourWindow)
		reply = appendU32(reply, ourMaxPacket)
		return c.writePacket(reply)
	}
	return c.channelOpenFailure(sender, openFailUnknownChannelType, "unsupported channel type "+ctype)
}

func (c *conn) channelOpenFailure(recipient, reason uint32, desc string) error {
	b := []byte{msgChannelOpenFail}
	b = appendU32(b, recipient)
	b = appendU32(b, reason)
	b = appendGoString(b, desc)
	b = appendGoString(b, "")
	return c.writePacket(b)
}

// sessionChannel 从包中取 recipient 并返回当前 session 通道。
func (c *conn) sessionChannel(payload []byte, skipStr int) (*Channel, error) {
	r := newPktReader(payload)
	r.u8()
	for i := 0; i < skipStr; i++ {
		r.str()
	}
	recipient := r.u32()
	if !r.ok() {
		return nil, errMalformed
	}
	ch := c.sessionCh
	if ch == nil || recipient != ch.id {
		return nil, errMalformed
	}
	return ch, nil
}

// handleChannelData 处理对端输入数据。
func (c *conn) handleChannelData(payload []byte) error {
	r := newPktReader(payload)
	r.u8()
	recipient := r.u32()
	data := r.str()
	if !r.ok() {
		return errMalformed
	}
	ch := c.sessionCh
	if ch == nil || recipient != ch.id {
		return errMalformed
	}
	ch.incoming(data)
	return nil
}

// handleWindowAdjust 处理对端窗口恢复。
func (c *conn) handleWindowAdjust(payload []byte) error {
	ch, err := c.sessionChannel(payload, 0)
	if err != nil {
		return err
	}
	r := newPktReader(payload)
	r.u8()
	r.u32()
	n := r.u32()
	if !r.ok() {
		return errMalformed
	}
	ch.adjust(n)
	return nil
}

// handleChannelEof 处理对端 EOF。
func (c *conn) handleChannelEof(payload []byte) error {
	ch, err := c.sessionChannel(payload, 0)
	if err != nil {
		return err
	}
	ch.handleEof()
	return nil
}

// handleChannelClose 处理对端通道关闭。
func (c *conn) handleChannelClose(payload []byte) error {
	ch, err := c.sessionChannel(payload, 0)
	if err != nil {
		return err
	}
	ch.handleRemoteClose()
	c.sessionCh = nil
	return nil
}

// handleChannelRequest 处理通道请求（pty-req/shell/window-change 等）。
func (c *conn) handleChannelRequest(payload []byte) error {
	r := newPktReader(payload)
	r.u8()
	recipient := r.u32()
	rtype := string(r.str())
	wantReply := r.boolv()
	ch := c.sessionCh
	if ch == nil || recipient != ch.id {
		return errMalformed
	}

	reply := func(ok bool) error {
		if !wantReply {
			return nil
		}
		m := byte(msgChannelFailure)
		if ok {
			m = msgChannelSuccess
		}
		b := []byte{m}
		b = appendU32(b, ch.remoteID)
		return c.writePacket(b)
	}

	switch rtype {
	case "pty-req":
		term := string(r.str())
		w := r.u32()
		h := r.u32()
		r.u32() // 宽像素
		r.u32() // 高像素
		r.str() // tty modes（忽略）
		if !r.ok() {
			return errMalformed
		}
		ch.mu.Lock()
		ch.term = term
		ch.mu.Unlock()
		ch.width.Store(int32(w))
		ch.height.Store(int32(h))
		return reply(true)

	case "window-change":
		w := r.u32()
		h := r.u32()
		r.u32()
		r.u32()
		if !r.ok() {
			return errMalformed
		}
		ch.width.Store(int32(w))
		ch.height.Store(int32(h))
		return nil // 惯例无回复

	case "shell":
		if c.cfg.Handler == nil {
			return reply(false)
		}
		if err := reply(true); err != nil {
			return err
		}
		ch.mu.Lock()
		started := ch.started
		ch.started = true
		ch.mu.Unlock()
		if !started {
			go c.cfg.Handler(ch)
		}
		return nil

	case "signal":
		r.str()
		return nil

	case "env":
		r.str()
		r.str()
		return reply(false)

	default: // exec / subsystem / x11-req / 未知：拒绝
		return reply(false)
	}
}

// sendDisconnect 尽力发送 DISCONNECT 后由调用方结束连接。
func (c *conn) sendDisconnect(reason uint32, msg string) {
	b := []byte{msgDisconnect}
	b = appendU32(b, reason)
	b = appendGoString(b, msg)
	b = appendGoString(b, "")
	_ = c.writePacket(b)
}
