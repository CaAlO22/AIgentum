package install

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

func desktopQuote(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		switch r {
		case '\\', '"', '`', '$':
			b.WriteByte('\\')
			b.WriteRune(r)
		case '\n', '\r':
			// Never allow line breaks inside desktop entry values.
			b.WriteByte(' ')
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte('"')
	return b.String()
}

func desktopValueEscape(s string) string {
	s = strings.ReplaceAll(s, "\r", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	s = strings.ReplaceAll(s, "\\", "\\\\")
	return s
}

// buildDesktopEntry renders a freedesktop .desktop file for AIgentum Terminal.
func buildDesktopEntry(agPath, iconPath string) string {
	var b strings.Builder
	b.WriteString("[Desktop Entry]\n")
	b.WriteString("Type=Application\n")
	b.WriteString("Version=1.0\n")
	b.WriteString("Name=" + ProductName + "\n")
	b.WriteString("GenericName=Terminal\n")
	b.WriteString("Comment=AIgentum desktop terminal with inline assistant\n")
	b.WriteString("Exec=" + desktopQuote(agPath) + "\n")
	b.WriteString("Icon=" + desktopValueEscape(iconPath) + "\n")
	b.WriteString("Terminal=false\n")
	b.WriteString("Categories=Utility;TerminalEmulator;\n")
	b.WriteString("Keywords=AIgentum;Terminal;Agent;\n")
	return b.String()
}

func writeDesktopFile(path, agPath, iconPath string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	content := []byte(buildDesktopEntry(agPath, iconPath))
	if err := writeFileAtomic(path, content, 0o644); err != nil {
		return fmt.Errorf("写入桌面入口 %s 失败: %w", path, err)
	}
	return nil
}
