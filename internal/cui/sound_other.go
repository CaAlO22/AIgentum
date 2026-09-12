//go:build !windows

// sound_other.go：非 Windows 平台的提示音回落：向本地终端写
// BEL 响铃（能否发声取决于终端配置）。
package cui

import "os"

func chime(kind ChimeKind) {
	ChimeBell(os.Stdout, kind)
}
