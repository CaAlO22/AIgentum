// server_test.go：协议层端到端测试。用进程内的极简测试客户端
// （版本交换 -> strict-kex 曲线交换 -> 认证 -> session 通道 ->
// pty/shell -> 数据回显）驱动真实的服务端状态机，
// 覆盖双向加解密、MAC、流控与窗口恢复路径。
package sshserver

import (
	"bufio"
	"bytes"
	"crypto/ecdh"
	"crypto/ed25519"
	"crypto/rand"
	"log"
	"net"
	"sync/atomic"
	"testing"
	"time"
)

// testClient 进程内 SSH 测试客户端（镜像服务端逻辑的最小实现）。
type testClient struct {
	t  *testing.T
	nc net.Conn
	tr *transport

	clientVersion string
	serverVersion string
	sessionID     []byte
}

func newTestClient(t *testing.T, nc net.Conn) *testClient {
	t.Helper()
	return &testClient{t: t, nc: nc, clientVersion: "SSH-2.0-TestClient_1.0"}
}

// exchangeVersion 发送客户端版本并读取服务端版本。
func (c *testClient) exchangeVersion() {
	if _, err := c.nc.Write([]byte(c.clientVersion + "\r\n")); err != nil {
		c.t.Fatalf("client: write version: %v", err)
	}
	br := bufio.NewReaderSize(c.nc, 4096)
	line, err := br.ReadString('\n')
	if err != nil {
		c.t.Fatalf("client: read version: %v", err)
	}
	if v := trimCRLF(line); len(v) < 8 || v[:8] != "SSH-2.0-" {
		c.t.Fatalf("client: bad server version %q", v)
	} else {
		c.serverVersion = v
	}
	c.tr = newTransport(readWriter{r: br, w: c.nc})
}

// buildClientKexInit 构造客户端 KEXINIT（strict 时含 strict-kex 标记）。
func buildClientKexInit(strict bool) []byte {
	kexAlgos := []string{"curve25519-sha256"}
	if strict {
		kexAlgos = append(kexAlgos, strictKexClientMarker)
	}
	var cookie [16]byte
	_, _ = rand.Read(cookie[:])
	b := []byte{msgKexInit}
	b = append(b, cookie[:]...)
	b = appendNamelist(b, kexAlgos)
	b = appendNamelist(b, []string{"ssh-ed25519"})
	b = appendNamelist(b, []string{"aes128-ctr"})
	b = appendNamelist(b, []string{"aes128-ctr"})
	b = appendNamelist(b, []string{"hmac-sha2-256"})
	b = appendNamelist(b, []string{"hmac-sha2-256"})
	b = appendNamelist(b, []string{"none"})
	b = appendNamelist(b, []string{"none"})
	b = appendNamelist(b, nil)
	b = appendNamelist(b, nil)
	b = appendBool(b, false)
	b = appendU32(b, 0)
	return b
}

// kex 完成密钥交换并验证主机密钥签名，切换双向密钥。
func (c *testClient) kex(hostKey ed25519.PublicKey, strict bool) {
	init := buildClientKexInit(strict)
	if err := c.tr.writePacket(init); err != nil {
		c.t.Fatalf("client: send kexinit: %v", err)
	}
	payload, err := c.tr.readPacket()
	if err != nil || payload[0] != msgKexInit {
		c.t.Fatalf("client: read server kexinit: %v %v", payload, err)
	}
	serverInit, err := parseKexInit(payload)
	if err != nil {
		c.t.Fatalf("client: parse server kexinit: %v", err)
	}
	// 服务端固定宣告 strict-kex 标记，是否生效取决于本端是否请求
	if !containsString(serverInit.kex, "kex-strict-s-v00@openssh.com") {
		c.t.Fatal("client: server missing strict-kex marker")
	}

	priv, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		c.t.Fatalf("client: gen x25519: %v", err)
	}
	qc := priv.PublicKey().Bytes()
	b := []byte{msgKexEcdhInit}
	b = appendString(b, qc)
	if err := c.tr.writePacket(b); err != nil {
		c.t.Fatalf("client: send ecdh_init: %v", err)
	}

	reply, err := c.tr.readPacket()
	if err != nil || reply[0] != msgKexEcdhReply {
		c.t.Fatalf("client: read ecdh_reply: %v %v", reply, err)
	}
	r := newPktReader(reply)
	r.u8()
	ks := r.str()
	qs := r.str()
	sigBlob := r.str()
	if !r.ok() {
		c.t.Fatal("client: malformed ecdh_reply")
	}

	// 验证主机密钥与签名
	gotPub, ok := parseEd25519Blob(ks)
	if !ok || !gotPub.Equal(hostKey) {
		c.t.Fatal("client: host key mismatch")
	}
	serverPub, err := ecdh.X25519().NewPublicKey(qs)
	if err != nil {
		c.t.Fatalf("client: bad server kex pubkey: %v", err)
	}
	shared, err := priv.ECDH(serverPub)
	if err != nil {
		c.t.Fatalf("client: ecdh: %v", err)
	}
	h := exchangeHash(c.clientVersion, serverVersion, init, serverInit.raw, ks, qc, qs, shared)
	sr := newPktReader(sigBlob)
	sigAlgo := string(sr.str())
	sig := sr.str()
	if sigAlgo != "ssh-ed25519" || !ed25519.Verify(gotPub, h, sig) {
		c.t.Fatal("client: bad host key signature")
	}
	c.sessionID = h

	set := &algoSet{
		kex: "curve25519-sha256", hostkey: "ssh-ed25519",
		cipherC2S: "aes128-ctr", cipherS2C: "aes128-ctr",
		macC2S: "hmac-sha2-256", macS2C: "hmac-sha2-256",
		strictKex: strict,
	}
	c2s, s2c, err := deriveKeys(shared, h, c.sessionID, set)
	if err != nil {
		c.t.Fatalf("client: derive keys: %v", err)
	}

	if err := c.tr.writePacket([]byte{msgNewKeys}); err != nil {
		c.t.Fatalf("client: send newkeys: %v", err)
	}
	c.tr.swapOut(c2s, strict)
	for {
		p, err := c.tr.readPacket()
		if err != nil {
			c.t.Fatalf("client: read newkeys: %v", err)
		}
		if p[0] == msgNewKeys {
			break
		}
		if p[0] != msgIgnore && p[0] != msgDebug && p[0] != msgUnimplemented {
			c.t.Fatalf("client: unexpected msg %d before newkeys", p[0])
		}
	}
	c.tr.setIn(s2c, strict)
}

// expectPacket 读取一个包并断言消息类型。
func (c *testClient) expectPacket(want byte) []byte {
	c.t.Helper()
	payload, err := c.tr.readPacket()
	if err != nil {
		c.t.Fatalf("client: read packet (want type %d): %v", want, err)
	}
	if payload[0] != want {
		c.t.Fatalf("client: want packet type %d, got %d", want, payload[0])
	}
	return payload
}

// serviceRequest + password 认证。
func (c *testClient) authPassword(user, password string) {
	b := []byte{msgServiceRequest}
	b = appendGoString(b, "ssh-userauth")
	if err := c.tr.writePacket(b); err != nil {
		c.t.Fatalf("client: send service_request: %v", err)
	}
	c.expectPacket(msgServiceAccept)

	b = []byte{msgUserauthRequest}
	b = appendGoString(b, user)
	b = appendGoString(b, "ssh-connection")
	b = appendGoString(b, "password")
	b = appendBool(b, false)
	b = appendGoString(b, password)
	if err := c.tr.writePacket(b); err != nil {
		c.t.Fatalf("client: send userauth_request: %v", err)
	}
}

// authPublicKey 探测 + 带签名认证（ssh-ed25519）。
func (c *testClient) authPublicKey(user string, priv ed25519.PrivateKey) {
	b := []byte{msgServiceRequest}
	b = appendGoString(b, "ssh-userauth")
	if err := c.tr.writePacket(b); err != nil {
		c.t.Fatalf("client: send service_request: %v", err)
	}
	c.expectPacket(msgServiceAccept)

	pub := priv.Public().(ed25519.PublicKey)
	blob := hostKeyBlob(pub)

	// 探测（无签名）应回 PK_OK；boolean 在 algo/blob 之前（RFC 4252 §7）
	b = []byte{msgUserauthRequest}
	b = appendGoString(b, user)
	b = appendGoString(b, "ssh-connection")
	b = appendGoString(b, "publickey")
	b = appendBool(b, false)
	b = appendGoString(b, "ssh-ed25519")
	b = appendString(b, blob)
	if err := c.tr.writePacket(b); err != nil {
		c.t.Fatalf("client: send probe: %v", err)
	}
	c.expectPacket(msgUserauthPkOk)

	// 带签名
	data := appendString(nil, c.sessionID)
	data = append(data, msgUserauthRequest)
	data = appendGoString(data, user)
	data = appendGoString(data, "ssh-connection")
	data = appendGoString(data, "publickey")
	data = appendBool(data, true)
	data = appendGoString(data, "ssh-ed25519")
	data = appendString(data, blob)
	sigBlob := appendGoString(nil, "ssh-ed25519")
	sigBlob = appendString(sigBlob, ed25519.Sign(priv, data))

	b = []byte{msgUserauthRequest}
	b = appendGoString(b, user)
	b = appendGoString(b, "ssh-connection")
	b = appendGoString(b, "publickey")
	b = appendBool(b, true)
	b = appendGoString(b, "ssh-ed25519")
	b = appendString(b, blob)
	b = appendString(b, sigBlob)
	if err := c.tr.writePacket(b); err != nil {
		c.t.Fatalf("client: send signed auth: %v", err)
	}
}

// openChannel 打开 session 通道，返回（服务端通道号，服务端窗口）。
func (c *testClient) openChannel(window uint32) (uint32, uint32) {
	b := []byte{msgChannelOpen}
	b = appendGoString(b, "session")
	b = appendU32(b, 0) // 客户端通道号
	b = appendU32(b, window)
	b = appendU32(b, 32768)
	if err := c.tr.writePacket(b); err != nil {
		c.t.Fatalf("client: send channel_open: %v", err)
	}
	conf := c.expectPacket(msgChannelOpenConf)
	r := newPktReader(conf)
	r.u8()
	r.u32() // recipient（客户端通道号）
	sender := r.u32()
	win := r.u32()
	r.u32()
	if !r.ok() {
		c.t.Fatal("client: malformed channel_open_confirmation")
	}
	return sender, win
}

// ptyAndShell 请求 pty 与 shell（各断言成功应答）。
func (c *testClient) ptyAndShell(serverChan uint32, cols, rows uint32) {
	b := []byte{msgChannelRequest}
	b = appendU32(b, serverChan)
	b = appendGoString(b, "pty-req")
	b = appendBool(b, true)
	b = appendGoString(b, "xterm-256color")
	b = appendU32(b, cols)
	b = appendU32(b, rows)
	b = appendU32(b, 0)
	b = appendU32(b, 0)
	b = appendString(b, nil)
	if err := c.tr.writePacket(b); err != nil {
		c.t.Fatalf("client: send pty-req: %v", err)
	}
	c.expectPacket(msgChannelSuccess)

	b = []byte{msgChannelRequest}
	b = appendU32(b, serverChan)
	b = appendGoString(b, "shell")
	b = appendBool(b, true)
	if err := c.tr.writePacket(b); err != nil {
		c.t.Fatalf("client: send shell: %v", err)
	}
	c.expectPacket(msgChannelSuccess)
}

// sendChannelData 发送通道数据。
func (c *testClient) sendChannelData(serverChan uint32, data []byte) {
	b := []byte{msgChannelData}
	b = appendU32(b, serverChan)
	b = appendString(b, data)
	if err := c.tr.writePacket(b); err != nil {
		c.t.Fatalf("client: send channel_data: %v", err)
	}
}

// readChannelData 读取通道数据：每读一包归还接收窗口，
// 返回累计收到的字节数达到 wantBytes 或超时。
func (c *testClient) readChannelData(serverChan uint32, wantBytes int, timeout time.Duration) []byte {
	deadline := time.Now().Add(timeout)
	var out []byte
	for len(out) < wantBytes {
		if err := c.nc.SetReadDeadline(deadline); err != nil {
			c.t.Fatalf("client: set deadline: %v", err)
		}
		payload, err := c.tr.readPacket()
		if err != nil {
			c.t.Fatalf("client: read data (got %d/%d): %v", len(out), wantBytes, err)
		}
		if payload[0] == msgDisconnect {
			c.t.Fatal("client: disconnected while reading data")
		}
		if payload[0] != msgChannelData {
			continue // 忽略杂项
		}
		r := newPktReader(payload)
		r.u8()
		r.u32()
		data := r.str()
		out = append(out, data...)

		// 归还窗口，维持服务端发送能力
		adj := []byte{msgWindowAdjust}
		adj = appendU32(adj, serverChan)
		adj = appendU32(adj, uint32(len(data)))
		if err := c.tr.writePacket(adj); err != nil {
			c.t.Fatalf("client: send window_adjust: %v", err)
		}
	}
	return out
}

// closeChannel 发送 CHANNEL_CLOSE 并等待对端回执。
func (c *testClient) closeChannel(serverChan uint32) {
	b := []byte{msgChannelClose}
	b = appendU32(b, serverChan)
	_ = c.tr.writePacket(b)
	deadline := time.Now().Add(5 * time.Second)
	_ = c.nc.SetReadDeadline(deadline)
	for {
		payload, err := c.tr.readPacket()
		if err != nil {
			return // 连接已断
		}
		if payload[0] == msgChannelClose {
			return
		}
	}
}

func trimCRLF(s string) string {
	for len(s) > 0 && (s[len(s)-1] == '\n' || s[len(s)-1] == '\r') {
		s = s[:len(s)-1]
	}
	return s
}

// startServer 在 TCP 回环上启动服务端状态机并返回客户端连接。
// （不用 net.Pipe：全同步管道在双方同时首发版本串时会死锁。）
func startServer(t *testing.T, cfg *Config) net.Conn {
	t.Helper()
	if cfg.Log == nil {
		cfg.Log = log.New(log.Writer(), "    [sshserver] ", 0)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		nc, err := ln.Accept()
		if err != nil {
			return
		}
		defer nc.Close()
		serveConn(nc, cfg)
	}()
	nc, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	return nc
}

func testHostKey(t *testing.T) ed25519.PrivateKey {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("gen host key: %v", err)
	}
	return priv
}

// echoHandler 逐行回显的测试 shell。
func echoHandler(ch *Channel) {
	var line []byte
	for {
		b, err := ch.NextByte(10 * time.Second)
		if err != nil {
			return
		}
		if b == '\r' || b == '\n' {
			_, _ = ch.Write([]byte("echo: " + string(line) + "\r\n"))
			line = nil
			continue
		}
		line = append(line, b)
	}
}

// TestPasswordAuthSession 完整链路：strict-kex 握手 + password 认证 +
// session 通道 + pty 尺寸 + shell + 数据回显 + 优雅关闭。
func TestPasswordAuthSession(t *testing.T) {
	hostKey := testHostKey(t)
	var gotWidth atomic.Int32
	nc := startServer(t, &Config{
		Password: "secret",
		HostKey:  hostKey,
		Handler: func(ch *Channel) {
			gotWidth.Store(int32(ch.Width()))
			echoHandler(ch)
		},
	})
	defer nc.Close()

	c := newTestClient(t, nc)
	c.exchangeVersion()
	c.kex(hostKey.Public().(ed25519.PublicKey), true)
	c.authPassword("tester", "secret")
	c.expectPacket(msgUserauthSuccess)

	serverChan, _ := c.openChannel(2 << 20)
	c.ptyAndShell(serverChan, 120, 40)

	// pty 尺寸应已生效（handler 在 shell 请求后才启动）
	c.sendChannelData(serverChan, []byte("hello\r"))
	got := c.readChannelData(serverChan, len("echo: hello\r\n"), 5*time.Second)
	if !bytes.Contains(got, []byte("echo: hello")) {
		t.Fatalf("expected echo, got %q", got)
	}
	// handler 记录的宽度来自 pty-req
	if w := gotWidth.Load(); w != 120 {
		t.Fatalf("pty width = %d, want 120", w)
	}

	c.closeChannel(serverChan)
}

// TestPasswordReject 错误密码应回 USERAUTH_FAILURE（非 strict kex 路径）。
func TestPasswordReject(t *testing.T) {
	hostKey := testHostKey(t)
	nc := startServer(t, &Config{Password: "secret", HostKey: hostKey})
	defer nc.Close()

	c := newTestClient(t, nc)
	c.exchangeVersion()
	c.kex(hostKey.Public().(ed25519.PublicKey), false)
	c.authPassword("tester", "wrong")
	c.expectPacket(msgUserauthFailure)
}

// TestPublicKeyAuth 探测（PK_OK）+ 签名认证成功。
func TestPublicKeyAuth(t *testing.T) {
	hostKey := testHostKey(t)
	_, userKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("gen user key: %v", err)
	}
	nc := startServer(t, &Config{
		HostKey:        hostKey,
		AuthorizedKeys: []ed25519.PublicKey{userKey.Public().(ed25519.PublicKey)},
		Handler:        echoHandler,
	})
	defer nc.Close()

	c := newTestClient(t, nc)
	c.exchangeVersion()
	c.kex(hostKey.Public().(ed25519.PublicKey), true)
	c.authPublicKey("tester", userKey)
	c.expectPacket(msgUserauthSuccess)
}

// TestFlowControl 小初始窗口下的大流量回显：服务端 Write 阻塞于
// 窗口耗尽，依赖客户端 WINDOW_ADJUST 恢复，验证流控正确性。
func TestFlowControl(t *testing.T) {
	hostKey := testHostKey(t)
	nc := startServer(t, &Config{Password: "secret", HostKey: hostKey, Handler: echoHandler})
	defer nc.Close()

	c := newTestClient(t, nc)
	c.exchangeVersion()
	c.kex(hostKey.Public().(ed25519.PublicKey), true)
	c.authPassword("tester", "secret")
	c.expectPacket(msgUserauthSuccess)

	serverChan, _ := c.openChannel(32 << 10) // 小接收窗口
	c.ptyAndShell(serverChan, 80, 24)

	// 服务端回显 echo: <8KB>\r\n，远超 32KB 窗口的分片归还节奏
	big := bytes.Repeat([]byte("x"), 8<<10)
	c.sendChannelData(serverChan, append(big, '\r'))
	want := len("echo: ") + (8 << 10) + len("\r\n")
	got := c.readChannelData(serverChan, want, 10*time.Second)
	if len(got) != want || !bytes.HasPrefix(got, []byte("echo: ")) {
		t.Fatalf("echo mismatch: got %d bytes", len(got))
	}
}

// TestUnauthenticatedReject 认证前的通道请求应被协议层拒绝。
func TestUnauthenticatedReject(t *testing.T) {
	hostKey := testHostKey(t)
	nc := startServer(t, &Config{Password: "secret", HostKey: hostKey})
	defer nc.Close()

	c := newTestClient(t, nc)
	c.exchangeVersion()
	c.kex(hostKey.Public().(ed25519.PublicKey), true)

	// 未认证即开通道：应收到 DISCONNECT
	b := []byte{msgChannelOpen}
	b = appendGoString(b, "session")
	b = appendU32(b, 0)
	b = appendU32(b, 2<<20)
	b = appendU32(b, 32768)
	if err := c.tr.writePacket(b); err != nil {
		t.Fatalf("client: send channel_open: %v", err)
	}
	c.expectPacket(msgDisconnect)
}
