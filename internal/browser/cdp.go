package browser

import (
	"encoding/json"
	"fmt"
	"sync"
	"sync/atomic"
	"time"
)

// cdpCallTimeout 单条 CDP 指令的默认超时。
const cdpCallTimeout = 30 * time.Second

// cdpClient 面向单个 page target 的 CDP 会话。
type cdpClient struct {
	ws      *wsConn
	writeMu sync.Mutex

	pendingMu sync.Mutex
	pending   map[int64]chan cdpResult
	seq       int64

	readDone chan struct{}
	readErr  atomic.Value // 读循环终结错误（连接断开等）
}

type cdpResult struct {
	result json.RawMessage
	err    error
}

// cdpError CDP 协议层错误。
type cdpError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (e *cdpError) Error() string { return fmt.Sprintf("cdp error %d: %s", e.Code, e.Message) }

// dialCDP 连接指定 page target 的 WebSocket 调试地址。
func dialCDP(wsURL string) (*cdpClient, error) {
	ws, err := dialWS(wsURL, 10*time.Second)
	if err != nil {
		return nil, err
	}
	c := &cdpClient{
		ws:       ws,
		pending:  map[int64]chan cdpResult{},
		readDone: make(chan struct{}),
	}
	go c.readPump()
	return c, nil
}

// readPump 后台读循环：按 id 分发响应；事件帧（无 id）忽略。
func (c *cdpClient) readPump() {
	defer close(c.readDone)
	for {
		raw, err := c.ws.readMessage()
		if err != nil {
			c.readErr.Store(err)
			c.pendingMu.Lock()
			for id, ch := range c.pending {
				ch <- cdpResult{err: err}
				delete(c.pending, id)
			}
			c.pendingMu.Unlock()
			return
		}
		var frame struct {
			ID     int64           `json:"id"`
			Result json.RawMessage `json:"result"`
			Error  *cdpError       `json:"error"`
		}
		if err := json.Unmarshal(raw, &frame); err != nil || frame.ID == 0 {
			continue // 事件帧或畸形帧
		}
		c.pendingMu.Lock()
		ch, ok := c.pending[frame.ID]
		delete(c.pending, frame.ID)
		c.pendingMu.Unlock()
		if !ok {
			continue
		}
		if frame.Error != nil {
			ch <- cdpResult{err: frame.Error}
		} else {
			ch <- cdpResult{result: frame.Result}
		}
	}
}

// call 下发一条 CDP 指令并等待响应（带超时）。
func (c *cdpClient) call(method string, params any) (json.RawMessage, error) {
	id := atomic.AddInt64(&c.seq, 1)
	ch := make(chan cdpResult, 1)
	c.pendingMu.Lock()
	c.pending[id] = ch
	c.pendingMu.Unlock()

	msg := map[string]any{"id": id, "method": method}
	if params != nil {
		msg["params"] = params
	}
	data, err := json.Marshal(msg)
	if err != nil {
		return nil, err
	}
	c.writeMu.Lock()
	err = c.ws.writeText(data)
	c.writeMu.Unlock()
	if err != nil {
		c.dropPending(id)
		return nil, err
	}

	select {
	case res := <-ch:
		return res.result, res.err
	case <-time.After(cdpCallTimeout):
		c.dropPending(id)
		return nil, fmt.Errorf("cdp: %s timed out after %s", method, cdpCallTimeout)
	}
}

func (c *cdpClient) dropPending(id int64) {
	c.pendingMu.Lock()
	delete(c.pending, id)
	c.pendingMu.Unlock()
}

// close 关闭连接。
func (c *cdpClient) close() {
	c.ws.close()
	<-c.readDone
}
