package ui

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/mattn/go-runewidth"

	"aigentum/terminal/internal/config"
	"aigentum/terminal/internal/skills"
)

func TestRunModelConfigInline(t *testing.T) {
	t.Setenv("AIGENTUM_TERMINAL_HOME", t.TempDir())
	p := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(p, []byte(`{"version":1,"provider":{"url":"http://127.0.0.1:1/v1/chat/completions","model":"old"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	cr := config.Load(p)
	var buf bytes.Buffer
	r := newRenderer(&buf, "", 80)
	ui := &sessionUI{out: &buf, r: r, cr: cr, cfg: cr.Config, ix: skills.NewIndex(cr.Config.Skills.Roots)}

	if !ui.runModelConfig("http://127.0.0.1:9999/v1/chat/completions local-m none") {
		t.Fatalf("inline model config should succeed: %s", buf.String())
	}
	got := config.Load(p)
	if got.Config.Provider.URL != "http://127.0.0.1:9999/v1/chat/completions" || got.Config.Provider.Model != "local-m" || got.Config.Provider.APIKeyEnv != "" {
		t.Fatalf("saved provider unexpected: %+v", got.Config.Provider)
	}

	buf.Reset()
	if ui.runModelConfig("only-one-arg") {
		t.Fatal("invalid inline arg count should not succeed")
	}
	if !strings.Contains(buf.String(), "用法") {
		t.Fatalf("expected usage hint on bad args: %s", buf.String())
	}

	buf.Reset()
	if !ui.runModelConfig("clear") {
		t.Fatalf("clear should succeed: %s", buf.String())
	}
	if config.Load(p).Enabled() {
		t.Fatal("model should be disabled after clear")
	}
}

func TestRunModelConfigInlineEnvVarSyntax(t *testing.T) {
	t.Setenv("AIGENTUM_TERMINAL_HOME", t.TempDir())
	p := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(p, []byte(`{"version":1,"provider":{"url":"http://127.0.0.1:1/v1/chat/completions","model":"old"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	cr := config.Load(p)
	var buf bytes.Buffer
	ui := &sessionUI{out: &buf, r: newRenderer(&buf, "", 100), cr: cr, cfg: cr.Config, ix: skills.NewIndex(cr.Config.Skills.Roots)}

	if !ui.runModelConfig("http://127.0.0.1:9999/v1/chat/completions local-m $AG_INLINE_ENV_KEY") {
		t.Fatalf("inline with $ENV failed: %s", buf.String())
	}
	if got := config.Load(p).Config.Provider.APIKeyEnv; got != "AG_INLINE_ENV_KEY" {
		t.Fatalf("expected normalized env name, got %q", got)
	}

	buf.Reset()
	if !ui.runModelConfig("http://127.0.0.1:9999/v1/chat/completions local-m %AG_PCT_KEY%") {
		t.Fatalf("inline with %%ENV%% failed: %s", buf.String())
	}
	if got := config.Load(p).Config.Provider.APIKeyEnv; got != "AG_PCT_KEY" {
		t.Fatalf("expected %%NAME%% normalized env name, got %q", got)
	}

	buf.Reset()
	if ui.runModelConfig("http://127.0.0.1:9999/v1/chat/completions local-m 9bad-name") {
		t.Fatal("invalid env var name inline should fail")
	}
	if got := config.Load(p).Config.Provider.APIKeyEnv; got != "AG_PCT_KEY" {
		t.Fatalf("invalid input must not modify saved config, got %q", got)
	}
}

func TestReadModelEnvKeyFieldInteractive(t *testing.T) {
	// Set a synthetic process env var with KEY suffix so it deterministically enters candidates.
	t.Setenv("AG_UI_TEST_LIVE_ENV_KEY", "dummy-test-value-not-printed")

	newPipeUI := func() (*sessionUI, *os.File, func()) {
		pr, pw, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		rd := NewReader(pr)
		var buf bytes.Buffer
		cr := config.Load(filepath.Join(t.TempDir(), "missing.json"))
		ui := &sessionUI{
			ctx: context.Background(),
			out: &buf, r: newRenderer(&buf, "", 100),
			cr: cr, cfg: cr.Config,
			rd: rd,
		}
		cleanup := func() {
			_ = pw.Close()
			_ = pr.Close()
		}
		return ui, pw, cleanup
	}

	t.Run("Ctrl+U clears default then Tab completes candidate", func(t *testing.T) {
		ui, pw, cleanup := newPipeUI()
		defer cleanup()
		// Clear initial prefill, type unique prefix, Tab to complete, Enter to confirm.
		_, _ = pw.Write([]byte("\x15AG_UI_TEST_LIVE\t\r"))
		got, ok := ui.readModelEnvKeyField("3/4 密钥环境变量名", "AIGENTUM_TERMINAL_KEY")
		if !ok || got != "AG_UI_TEST_LIVE_ENV_KEY" {
			t.Fatalf("expected completed env name, got ok=%v name=%q", ok, got)
		}
	})

	t.Run("invalid Enter keeps editing until fixed", func(t *testing.T) {
		ui, pw, cleanup := newPipeUI()
		defer cleanup()
		// Type invalid name, Enter (should not return), then Ctrl+U, $name and Enter.
		_, _ = pw.Write([]byte("\x159bad-name\r\x15$AG_UI_TEST_LIVE_ENV_KEY\r"))
		got, ok := ui.readModelEnvKeyField("3/4 密钥环境变量名", "AIGENTUM_TERMINAL_KEY")
		if !ok || got != "AG_UI_TEST_LIVE_ENV_KEY" {
			t.Fatalf("expected valid env name after correction, got ok=%v name=%q", ok, got)
		}
	})

	t.Run("none becomes empty free-auth", func(t *testing.T) {
		ui, pw, cleanup := newPipeUI()
		defer cleanup()
		_, _ = pw.Write([]byte("\x15none\r"))
		got, ok := ui.readModelEnvKeyField("3/4 密钥环境变量名", "AIGENTUM_TERMINAL_KEY")
		if !ok || got != "" {
			t.Fatalf("expected empty for none, got ok=%v name=%q", ok, got)
		}
	})
}

func TestSplitModelArgsQuoted(t *testing.T) {
	f, err := splitModelArgs(`http://127.0.0.1:8000/v1/chat/completions "my model" none`)
	if err != nil || len(f) != 3 || f[1] != "my model" {
		t.Fatalf("splitModelArgs = %#v err=%v", f, err)
	}
}

// vtScreen 最小 VT 屏幕模型：跟踪光标行列、行宽折行、底部滚屏和 CSI A/B/G/K，用于抓重绘漂移。
type vtScreen struct {
	rows, cols  int
	cells       [][]rune
	row, col    int
	wrapPending bool
	state       int
	params      []byte
}

func newVTScreen(rows, cols int) *vtScreen {
	v := &vtScreen{rows: rows, cols: cols}
	v.resetRows()
	return v
}

func (v *vtScreen) blankRow() []rune {
	r := make([]rune, v.cols)
	for i := range r {
		r[i] = ' '
	}
	return r
}

func (v *vtScreen) resetRows() {
	v.cells = make([][]rune, v.rows)
	for i := range v.cells {
		v.cells[i] = v.blankRow()
	}
}

func (v *vtScreen) newline() {
	v.row++
	if v.row >= v.rows {
		copy(v.cells[0:], v.cells[1:])
		v.cells[v.rows-1] = v.blankRow()
		v.row = v.rows - 1
	}
}

func (v *vtScreen) writeRune(r rune) {
	if v.wrapPending {
		v.col = 0
		v.newline()
		v.wrapPending = false
	}
	w := runewidth.RuneWidth(r)
	if w <= 0 {
		w = 1
	}
	if v.col+w > v.cols {
		v.col = 0
		v.newline()
	}
	v.cells[v.row][v.col] = r
	if w == 2 && v.col+1 < v.cols {
		v.cells[v.row][v.col+1] = 0
	}
	v.col += w
	if v.col >= v.cols {
		v.col = v.cols - 1
		v.wrapPending = true
	}
}

func (v *vtScreen) csi(final byte) {
	p := string(v.params)
	n := 1
	if p != "" {
		if x, err := strconv.Atoi(p); err == nil && x > 0 {
			n = x
		}
	}
	switch final {
	case 'A':
		v.row -= n
		if v.row < 0 {
			v.row = 0
		}
		v.wrapPending = false
	case 'B':
		v.row += n
		if v.row >= v.rows {
			v.row = v.rows - 1
		}
		v.wrapPending = false
	case 'G':
		v.col = n - 1
		if v.col < 0 {
			v.col = 0
		}
		if v.col >= v.cols {
			v.col = v.cols - 1
		}
		v.wrapPending = false
	case 'K':
		for x := v.col; x < v.cols; x++ {
			v.cells[v.row][x] = ' '
		}
	}
}

func (v *vtScreen) Write(p []byte) (int, error) {
	for i := 0; i < len(p); i++ {
		b := p[i]
		switch v.state {
		case 0:
			switch {
			case b == 0x1b:
				v.state = 1
			case b == '\r':
				v.col = 0
				v.wrapPending = false
			case b == '\n':
				v.newline()
			case b >= 0x20:
				r, sz := utf8.DecodeRune(p[i:])
				v.writeRune(r)
				i += sz - 1
			}
		case 1:
			if b == '[' {
				v.state = 2
				v.params = v.params[:0]
			} else {
				v.state = 0
			}
		case 2:
			if b >= 0x40 && b <= 0x7e {
				v.csi(b)
				v.state = 0
			} else {
				v.params = append(v.params, b)
			}
		}
	}
	return len(p), nil
}

func (v *vtScreen) lineStrings() []string {
	out := make([]string, v.rows)
	for r := 0; r < v.rows; r++ {
		var sb strings.Builder
		for c := 0; c < v.cols; c++ {
			if v.cells[r][c] != 0 {
				sb.WriteRune(v.cells[r][c])
			}
		}
		out[r] = strings.TrimRight(sb.String(), " ")
	}
	return out
}

func TestReadModelEnvKeyFieldScreenLayout(t *testing.T) {
	t.Setenv("AG_LAYOUT_TEST_ENV_KEY", "layout-secret-not-printed")
	cases := []struct {
		name  string
		cols  int
		input string
		want  string
	}{
		{name: "cols80 type and backspace", cols: 80, input: "\x15MIMX\x7fO_API_KEY\r", want: "MIMO_API_KEY"},
		{name: "cols80 exact env", cols: 80, input: "\x15MIMO_API_KEY\r", want: "MIMO_API_KEY"},
		{name: "narrow cols50", cols: 50, input: "\x15AG_LAYOUT_TEST_ENV_KEY\r", want: "AG_LAYOUT_TEST_ENV_KEY"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			pr, pw, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}
			defer pr.Close()
			defer pw.Close()
			vt := newVTScreen(24, tc.cols)
			cr := config.Load(filepath.Join(t.TempDir(), "missing.json"))
			ui := &sessionUI{
				ctx: context.Background(),
				out: vt, r: newRenderer(vt, "", tc.cols),
				cr: cr, cfg: cr.Config,
				rd: NewReader(pr),
			}
			if _, err := pw.Write([]byte(tc.input)); err != nil {
				t.Fatal(err)
			}
			got, ok := ui.readModelEnvKeyField("3/4 密钥环境变量名", "AIGENTUM_TERMINAL_KEY")
			if !ok || got != tc.want {
				t.Fatalf("got ok=%v val=%q want %q", ok, got, tc.want)
			}
			lines := vt.lineStrings()
			inputRow := -1
			inputCount := 0
			for i, ln := range lines {
				if strings.HasPrefix(ln, "3/4 密钥环境变量名:") {
					inputCount++
					inputRow = i
				}
			}
			if inputCount != 1 {
				t.Fatalf("expected exactly 1 input line on screen, got %d; lines=%q", inputCount, lines)
			}
			wantInputLine := "3/4 密钥环境变量名: " + tc.want
			if lines[inputRow] != wantInputLine {
				t.Fatalf("input line = %q want %q", lines[inputRow], wantInputLine)
			}
			if inputRow+7 >= len(lines) {
				t.Fatalf("inputRow %d too low for 8-row block: %v", inputRow, lines)
			}
			if !strings.HasPrefix(lines[inputRow+1], "状态：") || !strings.HasPrefix(lines[inputRow+2], "操作：") ||
				!strings.HasPrefix(lines[inputRow+3], "系统/用户环境变量候选") {
				t.Fatalf("rows below input line not aligned as 8-row block: %q", lines[inputRow:inputRow+8])
			}
			candFound := false
			for r := inputRow + 4; r <= inputRow+7; r++ {
				if strings.Contains(lines[r], tc.want+"（") {
					candFound = true
				}
			}
			if !candFound {
				t.Fatalf("candidate row for %s missing in 4 candidate rows: %q", tc.want, lines[inputRow+4:inputRow+8])
			}
			// exitBelow 后光标应在整块（8 行）正下方一行
			if vt.row != inputRow+8 {
				t.Fatalf("cursor row after exitBelow = %d, want %d (inputRow=%d)", vt.row, inputRow+8, inputRow)
			}
		})
	}
}

func TestRunModelConfigInlineBaseURLNormalization(t *testing.T) {
	t.Setenv("AIGENTUM_TERMINAL_HOME", t.TempDir())
	p := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(p, []byte(`{"version":1,"provider":{"url":"http://127.0.0.1:1/v1/chat/completions","model":"old"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	cr := config.Load(p)
	var buf bytes.Buffer
	ui := &sessionUI{out: &buf, r: newRenderer(&buf, "", 100), cr: cr, cfg: cr.Config, ix: skills.NewIndex(cr.Config.Skills.Roots)}
	if !ui.runModelConfig("http://127.0.0.1:9999/v1 local-m none") {
		t.Fatalf("base /v1 url should save cleanly: %s", buf.String())
	}
	if got := config.Load(p).Config.Provider.URL; got != "http://127.0.0.1:9999/v1/chat/completions" {
		t.Fatalf("saved URL = %q, want full chat/completions path", got)
	}
}
