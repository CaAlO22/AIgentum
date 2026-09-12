// Package browser 以纯标准库实现最小 Chrome DevTools Protocol (CDP) 客户端：
// 拉起本机 Chrome/Edge（--remote-debugging-port），经 WebSocket 下发指令，
// 为 agent 提供网页浏览/搜索/点击/输入/求值能力（替代付费 web_search API）。
package browser

import (
	"bufio"
	"crypto/rand"
	"crypto/sha1"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"strings"
	"time"
)

// 最小 WebSocket (RFC 6455) 客户端：仅支持文本消息收发，
// 覆盖 CDP 通信所需（握手、分片重组、ping/pong、close）。

// ws 帧操作码。
const (
	opContinuation = 0x0
	opText         = 0x1
	opClose        = 0x8
	opPing         = 0x9
	opPong         = 0xA
)

// maxWSMessage 单条消息上限（防御畸形/恶意帧）。
const maxWSMessage = 32 << 20

var errWSClosed = errors.New("websocket: connection closed")

// wsConn 一条 WebSocket 连接。
type wsConn struct {
	conn net.Conn
	r    *bufio.Reader
}

// dialWS 完成 TCP 拨号与 HTTP Upgrade 握手。rawURL 形如 ws://127.0.0.1:9222/devtools/page/xxx。
func dialWS(rawURL string, timeout time.Duration) (*wsConn, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, err
	}
	if u.Scheme != "ws" {
		return nil, fmt.Errorf("websocket: unsupported scheme %q", u.Scheme)
	}
	conn, err := net.DialTimeout("tcp", u.Host, timeout)
	if err != nil {
		return nil, err
	}

	var keyBytes [16]byte
	_, _ = rand.Read(keyBytes[:])
	key := base64.StdEncoding.EncodeToString(keyBytes[:])

	path := u.RequestURI()
	if path == "" {
		path = "/"
	}
	fmt.Fprintf(conn, "GET %s HTTP/1.1\r\nHost: %s\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n"+
		"Sec-WebSocket-Key: %s\r\nSec-WebSocket-Version: 13\r\n\r\n", path, u.Host, key)

	c := &wsConn{conn: conn, r: bufio.NewReader(conn)}
	_ = conn.SetReadDeadline(time.Now().Add(timeout))
	status, headers, err := c.readHandshakeResponse()
	if err != nil {
		conn.Close()
		return nil, err
	}
	_ = conn.SetReadDeadline(time.Time{})
	if status != 101 {
		conn.Close()
		return nil, fmt.Errorf("websocket: handshake rejected with status %d", status)
	}
	// 校验 Sec-WebSocket-Accept = base64(sha1(key + magicGUID))
	sum := sha1.Sum([]byte(key + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"))
	want := base64.StdEncoding.EncodeToString(sum[:])
	if !strings.EqualFold(headers["sec-websocket-accept"], want) {
		conn.Close()
		return nil, fmt.Errorf("websocket: bad Sec-WebSocket-Accept")
	}
	return c, nil
}

// readHandshakeResponse 读取握手响应状态行与头部。
func (c *wsConn) readHandshakeResponse() (int, map[string]string, error) {
	line, err := c.r.ReadString('\n')
	if err != nil {
		return 0, nil, err
	}
	var status int
	if _, err := fmt.Sscanf(strings.TrimSpace(line), "HTTP/1.1 %d", &status); err != nil {
		return 0, nil, fmt.Errorf("websocket: bad status line %q", strings.TrimSpace(line))
	}
	headers := map[string]string{}
	for {
		line, err := c.r.ReadString('\n')
		if err != nil {
			return 0, nil, err
		}
		line = strings.TrimSpace(line)
		if line == "" {
			return status, headers, nil
		}
		if k, v, ok := strings.Cut(line, ":"); ok {
			headers[strings.ToLower(strings.TrimSpace(k))] = strings.TrimSpace(v)
		}
	}
}

// writeText 发送一条文本帧（客户端必须打掩码）。
func (c *wsConn) writeText(payload []byte) error {
	return c.writeFrame(opText, payload)
}

func (c *wsConn) writeFrame(opcode byte, payload []byte) error {
	var head [14]byte // 2 + 8(ext len) + 4(mask)
	head[0] = 0x80 | opcode
	n := 2
	switch {
	case len(payload) < 126:
		head[1] = 0x80 | byte(len(payload))
	case len(payload) <= 0xFFFF:
		head[1] = 0x80 | 126
		binary.BigEndian.PutUint16(head[2:4], uint16(len(payload)))
		n = 4
	default:
		head[1] = 0x80 | 127
		binary.BigEndian.PutUint64(head[2:10], uint64(len(payload)))
		n = 10
	}
	var mask [4]byte
	_, _ = rand.Read(mask[:])
	copy(head[n:n+4], mask[:])
	n += 4

	masked := make([]byte, len(payload))
	for i, b := range payload {
		masked[i] = b ^ mask[i%4]
	}
	if _, err := c.conn.Write(head[:n]); err != nil {
		return err
	}
	_, err := c.conn.Write(masked)
	return err
}

// readMessage 读取一条完整消息（自动重组分片、应答 ping、忽略 pong）。
func (c *wsConn) readMessage() ([]byte, error) {
	var msg []byte
	for {
		fin, opcode, payload, err := c.readFrame()
		if err != nil {
			return nil, err
		}
		switch opcode {
		case opPing:
			if err := c.writeFrame(opPong, payload); err != nil {
				return nil, err
			}
			continue
		case opPong:
			continue
		case opClose:
			return nil, errWSClosed
		}
		msg = append(msg, payload...)
		if len(msg) > maxWSMessage {
			return nil, fmt.Errorf("websocket: message exceeds %d bytes", maxWSMessage)
		}
		if fin {
			return msg, nil
		}
	}
}

// readFrame 读取单个帧（服务端帧不打掩码）。
func (c *wsConn) readFrame() (fin bool, opcode byte, payload []byte, err error) {
	var head [2]byte
	if _, err = io.ReadFull(c.r, head[:]); err != nil {
		return
	}
	fin = head[0]&0x80 != 0
	opcode = head[0] & 0x0F
	masked := head[1]&0x80 != 0
	length := uint64(head[1] & 0x7F)
	switch length {
	case 126:
		var ext [2]byte
		if _, err = io.ReadFull(c.r, ext[:]); err != nil {
			return
		}
		length = uint64(binary.BigEndian.Uint16(ext[:]))
	case 127:
		var ext [8]byte
		if _, err = io.ReadFull(c.r, ext[:]); err != nil {
			return
		}
		length = binary.BigEndian.Uint64(ext[:])
	}
	if length > maxWSMessage {
		err = fmt.Errorf("websocket: frame too large (%d bytes)", length)
		return
	}
	var mask [4]byte
	if masked {
		if _, err = io.ReadFull(c.r, mask[:]); err != nil {
			return
		}
	}
	payload = make([]byte, length)
	if _, err = io.ReadFull(c.r, payload); err != nil {
		return
	}
	if masked {
		for i := range payload {
			payload[i] ^= mask[i%4]
		}
	}
	return
}

// close 发送 close 帧并关闭底层连接。
func (c *wsConn) close() {
	_ = c.writeFrame(opClose, nil)
	_ = c.conn.Close()
}
