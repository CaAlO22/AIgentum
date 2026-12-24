package bridge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

var (
	tokenRE = regexp.MustCompile(`^[A-Za-z0-9_-]{4,64}$`)
	reqIDRE = regexp.MustCompile(`^[A-Za-z0-9_-]{16,64}$`)
	paneRE  = regexp.MustCompile(`^[A-Za-z0-9_-]{1,32}$`)
)

func validToken(s string) bool  { return tokenRE.MatchString(s) }
func validPaneID(s string) bool { return paneRE.MatchString(s) }

type CaptureRequest struct {
	V          int    `json:"v"`
	RequestID  string `json:"request_id"`
	InstanceID string `json:"instance_id"`
	PaneID     string `json:"pane_id"`
	SessionID  string `json:"session_id"`
	Seq        int64  `json:"seq"`
	CreatedMS  int64  `json:"created_ms"`
}

type CaptureResponse struct {
	RequestID  string `json:"request_id"`
	InstanceID string `json:"instance_id"`
	PaneID     string `json:"pane_id"`
	SessionID  string `json:"session_id"`
	Seq        int64  `json:"seq"`
	Output     string `json:"output"`
	Capture    string `json:"capture"`
	Truncated  bool   `json:"truncated"`
}

type Bridge struct {
	Dir        string
	InstanceID string
	Timeout    time.Duration
	mu         sync.Mutex
	used       map[string]bool
}

func New(dir, instanceID string) (*Bridge, error) {
	if !tokenRE.MatchString(instanceID) {
		return nil, fmt.Errorf("实例标识无效")
	}
	if abs, err := filepath.Abs(dir); err == nil {
		dir = abs
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	if fi, err := os.Lstat(dir); err != nil || fi.Mode()&os.ModeSymlink != 0 || !fi.IsDir() {
		return nil, fmt.Errorf("桥接目录无效")
	}
	return &Bridge{Dir: dir, InstanceID: instanceID, Timeout: 1500 * time.Millisecond, used: make(map[string]bool)}, nil
}

func (b *Bridge) reqPath(id string) string { return filepath.Join(b.Dir, "req_"+id+".json") }
func (b *Bridge) resPath(id string) string { return filepath.Join(b.Dir, "res_"+id+".json") }
func (b *Bridge) lastPath(session string) string {
	return filepath.Join(b.Dir, "last_"+session+".json")
}

func writeExclusive(path string, data []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	_, werr := f.Write(data)
	cerr := f.Close()
	if werr != nil {
		os.Remove(path)
		return werr
	}
	return cerr
}

func readBounded(path string, max int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if fi.Mode()&os.ModeSymlink != 0 || !fi.Mode().IsRegular() || fi.Size() > max {
		return nil, fmt.Errorf("文件类型或大小不合法")
	}
	return io.ReadAll(io.LimitReader(f, max))
}

// WriteShellRecord is used by tests and non-shell adapters to publish the latest completed command metadata.
func (b *Bridge) WriteShellRecord(rec Record) error {
	if err := rec.ValidateShape(); err != nil {
		return err
	}
	if !validToken(rec.SessionID) {
		return fmt.Errorf("session_id 无效")
	}
	data, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	return os.WriteFile(b.lastPath(rec.SessionID), data, 0600)
}

func (b *Bridge) ReadShellRecord(sessionID string) (Record, error) {
	var rec Record
	if !validToken(sessionID) {
		return rec, fmt.Errorf("session_id 无效")
	}
	data, err := readBounded(b.lastPath(sessionID), 128<<10)
	if err != nil {
		return rec, err
	}
	if err := json.Unmarshal(data, &rec); err != nil {
		return rec, err
	}
	if err := rec.ValidateShape(); err != nil {
		return rec, err
	}
	if rec.SessionID != sessionID {
		return rec, fmt.Errorf("记录会话不匹配")
	}
	return rec, nil
}

// Submit writes a one-time request and waits for Lua's matching response.
// notify is called after the request file is on disk (typically emits SetUserVar to the pane TTY).
func (b *Bridge) Submit(ctx context.Context, base Record, notify func(reqID string) error) (Record, error) {
	b.mu.Lock()
	var id string
	for {
		id = randomToken(18)
		if !b.used[id] {
			b.used[id] = true
			break
		}
	}
	b.mu.Unlock()
	if len(b.used) > 4096 {
		b.used = map[string]bool{id: true}
	}
	paneID, sessionID, seq := base.PaneID, base.SessionID, base.Seq
	req := CaptureRequest{
		V: 1, RequestID: id, InstanceID: b.InstanceID, PaneID: paneID, SessionID: sessionID,
		Seq: seq, CreatedMS: time.Now().UnixMilli(),
	}
	if !validPaneID(paneID) || !validToken(sessionID) || seq <= 0 {
		return Record{}, errors.New("请求窗格、会话或序号无效")
	}
	data, err := json.Marshal(req)
	if err != nil {
		return Record{}, err
	}
	reqFile := b.reqPath(id)
	resFile := b.resPath(id)
	defer os.Remove(reqFile)
	defer os.Remove(resFile)
	defer os.Remove(filepath.Join(b.Dir, "claimed_"+id+".json"))
	if err := writeExclusive(reqFile, data); err != nil {
		return Record{}, err
	}
	if notify != nil {
		if err := notify(id); err != nil {
			return Record{}, err
		}
	}
	timeout := b.Timeout
	if timeout <= 0 {
		timeout = 1500 * time.Millisecond
	}
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	tick := time.NewTicker(8 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return Record{}, ctx.Err()
		case <-deadline.C:
			base.Capture = CaptureUnavailable
			base.Output = ""
			return base, errors.New("读取上一条输出超时，未获取窗格文本")
		case <-tick.C:
			respData, err := readBounded(resFile, 128<<10)
			if err != nil {
				// Windows 上宿主原子替换响应文件期间可能短暂报共享占用或读到空文件，
				// 统一在 deadline 前重试；文件类型/大小校验失败仍立即拒绝。
				var pathErr *os.PathError
				if errors.Is(err, os.ErrNotExist) || errors.As(err, &pathErr) {
					continue
				}
				return Record{}, err
			}
			var resp CaptureResponse
			if err := json.Unmarshal(respData, &resp); err != nil {
				continue
			}
			os.Remove(resFile)
			if resp.RequestID != id || resp.InstanceID != b.InstanceID || resp.PaneID != paneID || resp.SessionID != sessionID || resp.Seq != seq {
				return Record{}, errors.New("桥接响应标识不匹配，已丢弃")
			}
			switch resp.Capture {
			case CaptureComplete, CapturePartial, CaptureUnavailable:
			default:
				return Record{}, errors.New("桥接采集状态无效")
			}
			base.Output = resp.Output
			base.Capture = resp.Capture
			base.Truncated = base.Truncated || resp.Truncated
			return base, nil
		}
	}
}

// ServeSimulated handles one request file using the same claim-and-validate rules as Lua.
// Extractor is only called for valid, current, non-stale requests targeting this pane.
func (b *Bridge) ServeSimulated(reqID string, paneID, sessionID string, latestSeq int64, nowMS int64, extractor func() (string, string)) bool {
	if !reqIDRE.MatchString(reqID) {
		return false
	}
	claim := filepath.Join(b.Dir, "claimed_"+reqID+".json")
	if err := os.Rename(b.reqPath(reqID), claim); err != nil {
		return false
	}
	defer os.Remove(claim)
	data, err := readBounded(claim, 64<<10)
	if err != nil {
		return false
	}
	var req CaptureRequest
	if err := json.Unmarshal(data, &req); err != nil {
		return false
	}
	if req.V != 1 || req.RequestID != reqID || req.InstanceID != b.InstanceID || req.PaneID != paneID || req.SessionID != sessionID || req.Seq != latestSeq || latestSeq == 0 || nowMS-req.CreatedMS > 60000 || req.CreatedMS-nowMS > 10000 {
		return false
	}
	out, capState := extractor()
	resp := CaptureResponse{RequestID: reqID, InstanceID: b.InstanceID, PaneID: paneID, SessionID: sessionID, Seq: req.Seq, Output: out, Capture: capState}
	respData, _ := json.Marshal(resp)
	tmp := filepath.Join(b.Dir, "tmp_"+reqID+".json")
	if err := os.WriteFile(tmp, respData, 0600); err != nil {
		return false
	}
	if err := os.Rename(tmp, b.resPath(reqID)); err != nil {
		os.Remove(tmp)
		return false
	}
	return true
}

func ExtractSimulatedZone(lines []string, startY, endY, nextPromptY int, buggyHost bool, nextPromptText string) (string, string) {
	// Emulates pane:get_text_from_semantic_zone on buggy vs fixed hosts and clamping to the next Prompt zone.
	if len(lines) == 0 {
		return "", CaptureComplete
	}
	effectiveEnd := endY
	if buggyHost {
		effectiveEnd = endY - 1
	}
	// Clamped extended read: never crosses into the next prompt row.
	clampedEnd := effectiveEnd + 1
	if nextPromptY >= 0 && clampedEnd > nextPromptY {
		clampedEnd = nextPromptY
	}
	if clampedEnd > len(lines) {
		clampedEnd = len(lines)
	}
	if startY < 0 {
		startY = 0
	}
	if clampedEnd <= startY {
		return "", CaptureComplete
	}
	out := strings.Join(lines[startY:clampedEnd], "\n")
	if nextPromptText != "" && strings.Contains(out, nextPromptText) {
		return "", CaptureUnavailable
	}
	return out, CaptureComplete
}

func randomToken(n int) string {
	const alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789_-"
	buf := make([]byte, n)
	raw := make([]byte, n)
	fillRandom(raw)
	for i := range buf {
		buf[i] = alphabet[int(raw[i])%len(alphabet)]
	}
	return string(buf)
}
