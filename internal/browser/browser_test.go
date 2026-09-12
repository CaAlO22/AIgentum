package browser

import (
	"bufio"
	"crypto/sha1"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net"
	"strings"
	"testing"
	"time"
)

// fakeCDPServer 起一个最小 CDP WebSocket 服务端：完成握手后，
// 读取一条请求帧并回 {"id":N,"result":<result>}。
func fakeCDPServer(t *testing.T, result json.RawMessage) (wsURL string, stop func()) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		r := bufio.NewReader(conn)
		// 读取握手请求头
		var key string
		for {
			line, err := r.ReadString('\n')
			if err != nil {
				return
			}
			line = strings.TrimSpace(line)
			if line == "" {
				break
			}
			if k, v, ok := strings.Cut(line, ":"); ok && strings.EqualFold(strings.TrimSpace(k), "sec-websocket-key") {
				key = strings.TrimSpace(v)
			}
		}
		sum := sha1.Sum([]byte(key + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"))
		fmt.Fprintf(conn, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: %s\r\n\r\n",
			base64.StdEncoding.EncodeToString(sum[:]))

		// 读一帧（客户端打掩码），回一帧（服务端不打掩码）
		conn2 := &wsConn{conn: conn, r: r}
		req, err := conn2.readMessage()
		if err != nil {
			return
		}
		var frame struct {
			ID int64 `json:"id"`
		}
		if err := json.Unmarshal(req, &frame); err != nil {
			return
		}
		resp, _ := json.Marshal(map[string]any{"id": frame.ID, "result": result})
		_ = conn2.writeFrame(opText, resp)
	}()
	wsURL = fmt.Sprintf("ws://%s/devtools/page/test", ln.Addr().String())
	return wsURL, func() { ln.Close(); <-done }
}

func TestCDPCallRoundtrip(t *testing.T) {
	result, _ := json.Marshal(map[string]any{
		"result": map[string]any{"type": "string", "value": "pong"},
	})
	wsURL, stop := fakeCDPServer(t, result)
	defer stop()

	client, err := dialCDP(wsURL)
	if err != nil {
		t.Fatal(err)
	}
	defer client.close()

	res, err := client.call("Runtime.evaluate", map[string]any{"expression": "1+1", "returnByValue": true})
	if err != nil {
		t.Fatal(err)
	}
	var out struct {
		Result struct {
			Value string `json:"value"`
		} `json:"result"`
	}
	if err := json.Unmarshal(res, &out); err != nil {
		t.Fatal(err)
	}
	if out.Result.Value != "pong" {
		t.Fatalf("want pong, got %q", out.Result.Value)
	}
}

func TestDialWSBadHandshake(t *testing.T) {
	// 起 TCP 服务但回非 101 响应
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		r := bufio.NewReader(conn)
		for {
			line, err := r.ReadString('\n')
			if err != nil || strings.TrimSpace(line) == "" {
				break
			}
		}
		fmt.Fprint(conn, "HTTP/1.1 403 Forbidden\r\nContent-Length: 0\r\n\r\n")
	}()
	_, err = dialWS(fmt.Sprintf("ws://%s/x", ln.Addr().String()), 3*time.Second)
	if err == nil || !strings.Contains(err.Error(), "403") {
		t.Fatalf("expected 403 rejection, got %v", err)
	}
}

// TestBrowserIntegration 需要本机装有 Chrome/Edge；用 data: URL 避免外网依赖。
func TestBrowserIntegration(t *testing.T) {
	if _, err := findExecutable(""); err != nil {
		t.Skip("no Chrome/Edge found, skip integration test")
	}
	m := NewManager(Options{Headless: true})
	defer m.Close()

	html := "<html><title>t</title><body><h1>aigentum-browser-ok</h1><a href=\"https://example.com\">ex</a></body></html>"
	out, err := m.Navigate("data:text/html," + html)
	if err != nil {
		t.Fatalf("navigate: %v", err)
	}
	if !strings.Contains(out, "aigentum-browser-ok") {
		t.Fatalf("page text missing marker:\n%s", out)
	}
	if !strings.Contains(out, "https://example.com") {
		t.Fatalf("links missing:\n%s", out)
	}

	eval, err := m.Eval("1+1")
	if err != nil {
		t.Fatalf("eval: %v", err)
	}
	if strings.TrimSpace(eval) != "2" {
		t.Fatalf("eval want 2, got %q", eval)
	}
}
