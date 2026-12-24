// Package redact 提供终端不可信文本的 ANSI 清理、凭据脱敏与命令安全检查。
package redact

import (
	"errors"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"
)

const redactedPlaceholder = "[已脱敏]"

const (
	defaultCommandMaxBytes = 8192
	defaultModelMaxBytes   = 16384
	truncateMarker         = "\n...[中间已截断]...\n"
)

var (
	rePrivateKeyClosed = regexp.MustCompile(`-----BEGIN [A-Z ]*PRIVATE KEY-----[\s\S]*?-----END [A-Z ]*PRIVATE KEY-----`)
	rePrivateKeyOpen   = regexp.MustCompile(`-----BEGIN [A-Z ]*PRIVATE KEY-----[\s\S]*`)
	reKeyValue         = regexp.MustCompile(`(?i)(api[_-]?key|password|passwd|token|secret)(\s*[:=]\s*)["']?[^\s"']{8,}`)
	reSK               = regexp.MustCompile(`sk-[A-Za-z0-9_-]{16,}`)
	reGHP              = regexp.MustCompile(`ghp_[A-Za-z0-9]{20,}`)
	reGitHubPAT        = regexp.MustCompile(`github_pat_[A-Za-z0-9_]{20,}`)
	reAKIA             = regexp.MustCompile(`AKIA[0-9A-Z]{16}`)
	reBearer           = regexp.MustCompile(`Bearer\s+[A-Za-z0-9._~-]{16,}`)
)

func isBidiControl(r rune) bool {
	switch {
	case r >= 0x202A && r <= 0x202E:
		return true
	case r >= 0x2066 && r <= 0x2069:
		return true
	case r == 0x200E || r == 0x200F || r == 0x061C:
		return true
	}
	return false
}

// decodeValidRunes 解码 UTF-8，跳过非法字节（绝不按字节剥离 0x80-0x9F）。
func decodeValidRunes(s string) []rune {
	runes := make([]rune, 0, len(s)/2+1)
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		if r == utf8.RuneError && size == 1 {
			i++
			continue
		}
		runes = append(runes, r)
		i += size
	}
	return runes
}

// StripANSI 去除 ANSI 转义序列、C0/C1/DEL 控制符和双向控制符，保留 \n、\t，并模拟 \r 行内覆盖。
func StripANSI(s string) string {
	runes := decodeValidRunes(s)
	n := len(runes)
	out := make([]rune, 0, n)
	lineStart := 0
	col := 0

	putRune := func(r rune) {
		if col < len(out)-lineStart {
			out[lineStart+col] = r
		} else {
			out = append(out, r)
		}
		col++
	}

	for i := 0; i < n; {
		r := runes[i]
		switch {
		// CSI: ESC [ ... final(0x40-0x7E) 或 C1 CSI (U+009B)
		case (r == 0x1B && i+1 < n && runes[i+1] == '[') || r == 0x009B:
			if r == 0x1B {
				i += 2
			} else {
				i++
			}
			for i < n {
				c := runes[i]
				if c >= 0x40 && c <= 0x7E {
					i++
					break
				}
				// 参数/中间字节及 C0 控制字符可跳过；换行或高位文本不被未闭合序列吞掉
				if c < 0x40 && c != '\n' {
					i++
					continue
				}
				break
			}
			continue

		// OSC: ESC ] ... (BEL | ST | U+009C) 或 C1 OSC (U+009D)
		case (r == 0x1B && i+1 < n && runes[i+1] == ']') || r == 0x009D:
			if r == 0x1B {
				i += 2
			} else {
				i++
			}
			for i < n {
				c := runes[i]
				if c == 0x07 || c == 0x009C {
					i++
					break
				}
				if c == 0x1B && i+1 < n && runes[i+1] == '\\' {
					i += 2
					break
				}
				if c == '\n' {
					// 未闭合 OSC 在换行处终止，避免吞掉后续整屏正文
					break
				}
				i++
			}
			continue

		// DCS / SOS / PM / APC: ESC P/X/^/_ ... ST
		case (r == 0x1B && i+1 < n && (runes[i+1] == 'P' || runes[i+1] == 'X' || runes[i+1] == '^' || runes[i+1] == '_')) ||
			r == 0x0090 || r == 0x0098 || r == 0x009E || r == 0x009F:
			if r == 0x1B {
				i += 2
			} else {
				i++
			}
			for i < n {
				c := runes[i]
				if c == 0x009C {
					i++
					break
				}
				if c == 0x1B && i+1 < n && runes[i+1] == '\\' {
					i += 2
					break
				}
				if c == '\n' {
					break
				}
				i++
			}
			continue

		// 其他 ESC 序列（如 ESC ( B、ESC M、ESC 7）：消费中间字节后至多一个 final 字节
		case r == 0x1B:
			i++
			for i < n && runes[i] >= 0x20 && runes[i] <= 0x2F {
				i++
			}
			if i < n && runes[i] >= 0x30 && runes[i] <= 0x7E {
				i++
			}
			continue

		case r == '\n':
			out = append(out, '\n')
			lineStart = len(out)
			col = 0
			i++
			continue

		case r == '\r':
			col = 0
			i++
			continue

		case r == '\t':
			putRune(r)
			i++
			continue

		case r < 0x20 || (r >= 0x7F && r <= 0x9F):
			// 其余 C0、DEL、C1 控制字符一律剔除
			i++
			continue

		case isBidiControl(r):
			i++
			continue

		default:
			putRune(r)
			i++
			continue
		}
	}
	return string(out)
}

// Secrets 将常见凭据替换为 [已脱敏]，返回脱敏后的字符串与是否发生脱敏。
func Secrets(s string, extraSecrets ...string) (string, bool) {
	orig := s

	s = rePrivateKeyClosed.ReplaceAllString(s, redactedPlaceholder)
	s = rePrivateKeyOpen.ReplaceAllString(s, redactedPlaceholder)
	s = reKeyValue.ReplaceAllString(s, "${1}${2}"+redactedPlaceholder)
	s = reSK.ReplaceAllString(s, redactedPlaceholder)
	s = reGHP.ReplaceAllString(s, redactedPlaceholder)
	s = reGitHubPAT.ReplaceAllString(s, redactedPlaceholder)
	s = reAKIA.ReplaceAllString(s, redactedPlaceholder)
	s = reBearer.ReplaceAllString(s, redactedPlaceholder)

	var extras []string
	for _, e := range extraSecrets {
		if len(e) >= 4 {
			extras = append(extras, e)
		}
	}
	if len(extras) > 0 {
		// 先替换较长的精确串，避免短串先替换破坏长串
		sort.SliceStable(extras, func(i, j int) bool { return len(extras[i]) > len(extras[j]) })
		for _, e := range extras {
			s = strings.ReplaceAll(s, e, redactedPlaceholder)
		}
	}

	return s, s != orig
}

// CheckSingleLineCommand 校验用户确认的 Shell 命令必须是合法单行文本。
func CheckSingleLineCommand(cmd string, maxBytes int) error {
	if strings.Contains(cmd, "\n") {
		return errors.New("命令必须是单行，不能包含换行符")
	}
	return CheckCommand(cmd, maxBytes)
}

// CheckCommand allows LF in a script. CR, terminal escapes and bidi controls remain forbidden.
func CheckCommand(cmd string, maxBytes int) error {
	if maxBytes <= 0 {
		maxBytes = defaultCommandMaxBytes
	}
	if !utf8.ValidString(cmd) {
		return errors.New("命令包含非法 UTF-8 编码")
	}
	if strings.TrimSpace(cmd) == "" {
		return errors.New("命令不能为空")
	}
	if len(cmd) > maxBytes {
		return errors.New("命令长度超过限制")
	}
	for _, r := range cmd {
		switch {
		case r == '\n':
			continue
		case r == '\r' || r == 0x2028 || r == 0x2029:
			return errors.New("命令仅支持 LF 换行")
		case r == 0:
			return errors.New("命令不能包含 NUL 字节")
		case r < 0x20 || (r >= 0x7F && r <= 0x9F):
			// 包含 tab、ESC、DEL 及其他 C0/C1 控制字符，错误信息不回显原字符
			return errors.New("命令不能包含控制字符")
		case isBidiControl(r):
			return errors.New("命令不能包含双向控制字符")
		}
	}
	return nil
}

// prefixAtUTF8 返回 s 中不超过 budget 字节的最长合法 UTF-8 前缀。
func prefixAtUTF8(s string, budget int) string {
	if budget <= 0 {
		return ""
	}
	if len(s) <= budget {
		return s
	}
	h := s[:budget]
	for len(h) > 0 {
		r, size := utf8.DecodeLastRuneInString(h)
		if r == utf8.RuneError && size <= 1 {
			h = h[:len(h)-1]
			continue
		}
		break
	}
	return h
}

// suffixAtUTF8 返回 s 中不超过 budget 字节的最长合法 UTF-8 后缀。
func suffixAtUTF8(s string, budget int) string {
	if budget <= 0 {
		return ""
	}
	if len(s) <= budget {
		return s
	}
	start := len(s) - budget
	for start < len(s) && !utf8.RuneStart(s[start]) {
		start++
	}
	return s[start:]
}

// truncateHeadTail 在 maxBytes 预算内保留首尾，标记本身计入预算。
func truncateHeadTail(s string, maxBytes int, defaultMax int) (string, bool) {
	if maxBytes <= 0 {
		maxBytes = defaultMax
	}
	if len(s) <= maxBytes {
		return s, false
	}
	markerLen := len(truncateMarker)
	if maxBytes <= markerLen {
		return prefixAtUTF8(s, maxBytes), true
	}
	avail := maxBytes - markerLen
	headBudget := avail / 2
	tailBudget := avail - headBudget
	head := prefixAtUTF8(s, headBudget)
	tail := suffixAtUTF8(s, tailBudget)
	return head + truncateMarker + tail, true
}

// SanitizeForModel 清理控制码、脱敏凭据并按 UTF-8 边界保留首尾截断。
func SanitizeForModel(s string, maxBytes int) (string, bool) {
	clean := StripANSI(s)
	clean, _ = Secrets(clean)
	return truncateHeadTail(clean, maxBytes, defaultModelMaxBytes)
}

// SanitizeOutput 供非凭据纯显示清理：去控制码并按首尾截断。
func SanitizeOutput(s string, maxBytes int) (string, bool) {
	clean := StripANSI(s)
	return truncateHeadTail(clean, maxBytes, defaultModelMaxBytes)
}
