package bridge

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"aigentum/terminal/internal/redact"
)

type Action struct {
	V         int    `json:"v"`
	Kind      string `json:"kind"` // cancel, done, fill
	Text      string `json:"text,omitempty"`
	PaneID    string `json:"pane_id"`
	SessionID string `json:"session_id"`
	Nonce     string `json:"nonce"`
}

// WriteAction writes a line-oriented format safe for bash/zsh builtin parsing (no JSON parser or eval needed).
func WriteAction(path string, a Action) error {
	if a.Kind != "cancel" && a.Kind != "done" && a.Kind != "fill" {
		return errors.New("动作类型无效")
	}
	if a.Kind == "fill" {
		if err := redact.CheckCommand(a.Text, 8192); err != nil {
			return fmt.Errorf("回填命令被拒绝: %w", err)
		}
	}
	if !validPaneID(a.PaneID) || !validToken(a.SessionID) || !validToken(a.Nonce) {
		return errors.New("动作绑定标识无效")
	}
	if a.Kind != "fill" && strings.ContainsAny(a.Text, "\r\n") {
		return errors.New("动作文本含换行")
	}
	content := fmt.Sprintf("kind=%s\npane=%s\nsession=%s\nnonce=%s\ntext=%s\n", a.Kind, a.PaneID, a.SessionID, a.Nonce, strings.ReplaceAll(a.Text, "\n", "\n+"))
	if len(content) > 32<<10 {
		return errors.New("动作内容过大")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, []byte(content), 0600); err != nil {
		return err
	}
	os.Remove(path)
	return os.Rename(tmp, path)
}

func ReadAction(path, paneID, sessionID, nonce string) (Action, error) {
	a := Action{V: 1}
	data, err := readBounded(path, 32<<10)
	if err != nil {
		return a, err
	}
	os.Remove(path)
	if !utf8Clean(data) {
		return a, errors.New("动作文件包含非法字节")
	}
	sc := bufio.NewScanner(bytes.NewReader(data))
	var body strings.Builder
	for sc.Scan() {
		line := sc.Text()
		switch {
		case strings.HasPrefix(line, "kind="):
			a.Kind = strings.TrimPrefix(line, "kind=")
		case strings.HasPrefix(line, "pane="):
			a.PaneID = strings.TrimPrefix(line, "pane=")
		case strings.HasPrefix(line, "session="):
			a.SessionID = strings.TrimPrefix(line, "session=")
		case strings.HasPrefix(line, "nonce="):
			a.Nonce = strings.TrimPrefix(line, "nonce=")
		case strings.HasPrefix(line, "text="):
			body.WriteString(strings.TrimPrefix(line, "text="))
		case strings.HasPrefix(line, "+"):
			body.WriteByte('\n')
			body.WriteString(line[1:])
		}
	}
	if a.Kind != "cancel" && a.Kind != "done" && a.Kind != "fill" {
		return Action{Kind: "cancel"}, errors.New("动作类型无效")
	}
	a.Text = body.String()
	if a.PaneID != paneID || a.SessionID != sessionID || a.Nonce != nonce {
		return Action{Kind: "cancel"}, errors.New("动作所属窗格、会话或请求已变化，拒绝回填")
	}
	if a.Kind == "fill" {
		if err := redact.CheckCommand(a.Text, 8192); err != nil {
			return Action{Kind: "cancel"}, fmt.Errorf("回填内容不合法: %w", err)
		}
	}
	return a, nil
}

func utf8Clean(b []byte) bool {
	return bytes.IndexByte(b, 0) < 0 && utf8.Valid(b)
}
