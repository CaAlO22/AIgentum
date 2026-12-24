package bridge

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"unicode/utf8"

	"aigentum/terminal/internal/redact"
)

type Record struct {
	V         int    `json:"v"`
	SessionID string `json:"session_id"`
	PaneID    string `json:"pane_id"`
	Seq       int64  `json:"seq"`
	Shell     string `json:"shell"`
	CWD       string `json:"cwd"`
	Command   string `json:"command"`
	ExitCode  *int   `json:"exit_code"`
	Output    string `json:"output"`
	Capture   string `json:"capture"`
	Truncated bool   `json:"truncated"`
}

const (
	CaptureComplete    = "complete"
	CapturePartial     = "partial"
	CaptureUnavailable = "unavailable"
)

func (r Record) ValidateShape() error {
	if r.V != 1 {
		return fmt.Errorf("记录版本无效")
	}
	if !validToken(r.SessionID) || !validPaneID(r.PaneID) {
		return fmt.Errorf("会话或窗格标识无效")
	}
	if r.Seq < 0 {
		return fmt.Errorf("序号无效")
	}
	switch r.Capture {
	case CaptureComplete, CapturePartial, CaptureUnavailable:
	default:
		return fmt.Errorf("采集状态无效")
	}
	if !utf8.ValidString(r.Command) || !utf8.ValidString(r.Output) {
		return fmt.Errorf("记录不是有效 UTF-8")
	}
	return nil
}

func SanitizeRecord(r Record, maxBytes int, extraSecrets ...string) (Record, bool) {
	if maxBytes <= 0 {
		maxBytes = 16384
	}
	r.Command = redact.StripANSI(r.Command)
	var redactedOut, redactedCmd bool
	r.Output, redactedOut = redact.Secrets(redact.StripANSI(r.Output), extraSecrets...)
	r.Command, redactedCmd = redact.Secrets(r.Command, extraSecrets...)
	var truncated bool
	r.Output, truncated = truncateUTF8(r.Output, maxBytes)
	r.Truncated = r.Truncated || truncated
	if r.Capture == CaptureComplete && r.Truncated {
		r.Capture = CapturePartial
	}
	return r, redactedOut || redactedCmd
}

func truncateUTF8(s string, max int) (string, bool) {
	if len(s) <= max {
		return s, false
	}
	if max < 64 {
		for max > 0 && !utf8.RuneStart(s[max]) {
			max--
		}
		if max < 0 {
			max = 0
		}
		return strings.ToValidUTF8(s[:max], ""), true
	}
	head := max / 2
	tail := max - head
	for head > 0 && !utf8.RuneStart(s[head]) {
		head--
	}
	startTail := len(s) - tail
	for startTail < len(s) && !utf8.RuneStart(s[startTail]) {
		startTail++
	}
	marker := "\n...[已截断]...\n"
	return s[:head] + marker + s[startTail:], true
}

func sameDirectory(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	if runtime.GOOS == "windows" {
		a = filepath.ToSlash(a)
		b = filepath.ToSlash(b)
	}
	ca, cb := filepath.Clean(a), filepath.Clean(b)
	if runtime.GOOS == "windows" {
		return strings.EqualFold(ca, cb) || sameFileStat(a, b)
	}
	return ca == cb || sameFileStat(a, b)
}

func sameFileStat(a, b string) bool {
	fa, ea := os.Stat(a)
	fb, eb := os.Stat(b)
	return ea == nil && eb == nil && os.SameFile(fa, fb)
}

func FormatContext(r Record, currentCWD string, maxBytes int) string {
	exit := "unknown"
	if r.ExitCode != nil {
		exit = fmt.Sprintf("%d", *r.ExitCode)
	}
	cwdInfo := r.CWD
	if currentCWD != "" && !sameDirectory(currentCWD, r.CWD) {
		cwdInfo = r.CWD + "（当前目录已变为 " + currentCWD + "）"
	}
	s := fmt.Sprintf("Shell: %s\n执行目录: %s\n命令: %s\n退出状态: %s\n输出采集状态: %s（truncated=%t）\n合并输出:\n%s",
		r.Shell, cwdInfo, r.Command, exit, r.Capture, r.Truncated, r.Output)
	out, _ := truncateUTF8(s, maxBytes)
	return out
}

func (r Record) Marshal() ([]byte, error) { return json.Marshal(r) }
