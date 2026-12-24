package redact

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestStripANSI(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{"color csi", "\x1b[31m红\x1b[0m字", "红字"},
		{"csi private", "\x1b[?25l隐藏\x1b[?25h显示", "隐藏显示"},
		{"osc bel", "\x1b]0;窗口标题\x07正文", "正文"},
		{"osc st", "\x1b]8;;https://example.com\x1b\\链接\x1b]8;;\x1b\\", "链接"},
		{"osc unclosed newline", "\x1b]0;未闭合标题\n第二行正常", "\n第二行正常"},
		{"c1 osc", "\u009d0;title\u009c中文正文", "中文正文"},
		{"dcs", "\x1bP1;2|payload data\x1b\\后文", "后文"},
		{"apc", "\x1b_payload\x1b\\可见", "可见"},
		{"charset esc", "\x1b(Babc\x1bM", "abc"},
		{"c1 controls and del", "a\u0085b\u009cc\x7fd", "abcd"},
		{"c0 keep newline tab", "a\x00b\x07c\nd\te", "abc\nd\te"},
		{"c0 no extra space", "a\x00b\x07c", "abc"},
		{"bidi removed", "a\u202eb\u2066c\u200ed\u061ce", "abcde"},
		{"keep zwj emoji chinese", "中文👩\u200d💻e\u0301", "中文👩\u200d💻e\u0301"},
		{"cr overwrite", "进度 10%\r进度 50%", "进度 50%"},
		{"cr partial overwrite", "abcdef\rXY", "XYcdef"},
		{"cr newline", "abc\rdef\nnext\r\n", "def\nnext\n"},
		{"unclosed csi before chinese", "\x1b[31;中文正常", "中文正常"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := StripANSI(tc.in)
			if got != tc.want {
				t.Fatalf("StripANSI(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}

	// 中文与 emoji 的 UTF-8 编码包含 0x80-0x9F 字节，绝不能按字节剥离
	utf8Sample := "汉字🚀测试"
	if out := StripANSI(utf8Sample); out != utf8Sample {
		t.Fatalf("UTF-8 corrupted: %q", out)
	}
	// 非法 UTF-8 字节被剔除且结果合法
	bad := StripANSI("ok\xff\xfeend")
	if !utf8.ValidString(bad) || bad != "okend" {
		t.Fatalf("invalid utf8 handling: %q", bad)
	}
}

func TestSecrets(t *testing.T) {
	cases := []struct {
		in     string
		secret string
	}{
		{"key is sk-abcdefghijklmnopqrstuv1234 ok", "sk-abcdefghijklmnopqrstuv1234"},
		{"ghp_12345678901234567890abcd", "ghp_12345678901234567890abcd"},
		{"github_pat_11ABCDEFGHIJ0123456789_abcdef", "github_pat_11ABCDEFGHIJ0123456789_abcdef"},
		{"AKIAIOSFODNN7EXAMPLE", "AKIAIOSFODNN7EXAMPLE"},
		{"Authorization: Bearer abcdefghijklmnopqrstuvwxyz", "Bearer abcdefghijklmnopqrstuvwxyz"},
		{"-----BEGIN OPENSSH PRIVATE KEY-----\nabc123\n-----END OPENSSH PRIVATE KEY-----", "abc123"},
	}
	for _, tc := range cases {
		got, ok := Secrets(tc.in)
		if !ok || strings.Contains(got, tc.secret) || !strings.Contains(got, "[已脱敏]") {
			t.Fatalf("Secrets(%q) = %q, %v", tc.in, got, ok)
		}
	}

	got, ok := Secrets(`api_key = "supersecretvalue123"`)
	if !ok || !strings.Contains(got, "api_key") || !strings.Contains(got, "[已脱敏]") || strings.Contains(got, "supersecretvalue123") {
		t.Fatalf("api_key kv failed: %q %v", got, ok)
	}
	got, ok = Secrets(`password: 'myPassword12345'`)
	if !ok || !strings.Contains(got, "password:") || strings.Contains(got, "myPassword12345") {
		t.Fatalf("password kv failed: %q %v", got, ok)
	}
	got, ok = Secrets(`TOKEN=abcdefgh12345678`)
	if !ok || !strings.Contains(got, "TOKEN=") || strings.Contains(got, "abcdefgh12345678") {
		t.Fatalf("TOKEN kv failed: %q %v", got, ok)
	}

	// extraSecrets
	got, ok = Secrets("密码是 自定义密钥XYZ 与 abc", "自定义密钥XYZ", "abc")
	// len("abc") == 3 < 4，不替换
	if !ok || strings.Contains(got, "自定义密钥XYZ") || !strings.Contains(got, "与 abc") {
		t.Fatalf("extraSecrets failed: %q %v", got, ok)
	}

	// 普通中文文本不误脱敏
	plain := "今天检查了构建结果：一切正常，耗时 30 秒。"
	if out, changed := Secrets(plain); changed || out != plain {
		t.Fatalf("unexpected redaction on plain text: %q %v", out, changed)
	}
	// 短密码不匹配 {8,}，行为符合正则契约
	if _, changed := Secrets("token=short"); changed {
		t.Fatalf("unexpected match on short token")
	}
}

func TestCheckSingleLineCommand(t *testing.T) {
	valid := []string{
		`ls -la; echo "a;b" | grep a`,
		`cd "中文 目录" && printf '%s' "a'b"`,
		`echo "分号;管道|&&都可"`,
	}
	for _, c := range valid {
		if err := CheckSingleLineCommand(c, 8192); err != nil {
			t.Fatalf("expected valid %q, got %v", c, err)
		}
	}

	invalid := map[string]string{
		"empty":    "",
		"spaces":   "   \t  ",
		"newline":  "echo a\necho b",
		"cr":       "echo a\rb",
		"nul":      "a;b\x00",
		"esc":      "echo \x1b[31m",
		"tab":      "echo\ta",
		"del":      "echo\x7fa",
		"c1":       "echo\u0085a",
		"ls sep":   "echo\u2028b",
		"para sep": "echo\u2029b",
		"bidi":     "echo\u202eb",
		"bidi2":    "echo\u2066b\u200fc\u061c",
		"bad utf8": string([]byte{'a', 0xff, 'b'}),
	}
	for name, c := range invalid {
		err := CheckSingleLineCommand(c, 8192)
		if err == nil {
			t.Fatalf("%s: expected error, got nil", name)
		}
		if strings.ContainsAny(err.Error(), "\x00\x1b\r\n\t\u202e") {
			t.Fatalf("%s: error echoes dangerous char: %q", name, err.Error())
		}
	}
	if err := CheckSingleLineCommand(strings.Repeat("a", 100), 50); err == nil {
		t.Fatal("expected maxBytes error")
	}
	if err := CheckSingleLineCommand("echo 1", 0); err != nil {
		t.Fatalf("default maxBytes should work: %v", err)
	}
}

func TestSanitizeForModelAndOutput(t *testing.T) {
	in := "\x1b[32m开头\x1b[0m token=abcdefghij1234567890 " + strings.Repeat("中间中文🚀", 300) + " 结尾标记"
	out, trunc := SanitizeForModel(in, 512)
	if !trunc {
		t.Fatal("expected truncation")
	}
	if len(out) > 512 || !utf8.ValidString(out) {
		t.Fatalf("bad len or utf8: len=%d", len(out))
	}
	if strings.Contains(out, "\x1b") || strings.Contains(out, "abcdefghij1234567890") {
		t.Fatalf("ansi or secret leaked: %q", out)
	}
	if !strings.HasPrefix(out, "开头") || !strings.HasSuffix(out, " 结尾标记") || !strings.Contains(out, "截断") {
		t.Fatalf("head/tail not preserved: %q", out)
	}

	// 小预算也不超限且合法 UTF-8
	for _, budget := range []int{1, 5, 24, 25, 26, 64} {
		s, tr := SanitizeForModel(strings.Repeat("甲🚀乙", 100), budget)
		if !tr || len(s) > budget || !utf8.ValidString(s) {
			t.Fatalf("budget %d failed: len=%d tr=%v", budget, len(s), tr)
		}
	}

	if s, tr := SanitizeForModel("短文本", 0); tr || s != "短文本" {
		t.Fatalf("default maxBytes unexpected: %q %v", s, tr)
	}

	disp, tr := SanitizeOutput("\x1b[31m红\x1b[0m"+strings.Repeat("字", 1000), 128)
	if !tr || len(disp) > 128 || strings.Contains(disp, "\x1b") || !strings.HasPrefix(disp, "红") {
		t.Fatalf("SanitizeOutput failed: len=%d tr=%v", len(disp), tr)
	}
}
