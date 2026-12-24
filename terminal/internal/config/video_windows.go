package config

import (
	"context"
	_ "embed"
	"errors"
	"os/exec"
	"path/filepath"
	"syscall"

	"golang.org/x/sys/windows"
)

//go:embed frames_windows.ps1
var probeScript string

// Windows Media Foundation is available on standard Windows installations.
// Use the system WinRT bridge with fixed source. The video path is data only.
func probeNativeVideo(ctx context.Context, path string, missing error) error {
	system, err := windows.GetSystemDirectory()
	if err != nil {
		return missing
	}
	ps := filepath.Join(system, "WindowsPowerShell", "v1.0", "powershell.exe")
	cmd := exec.CommandContext(ctx, ps, "-NoLogo", "-NoProfile", "-NonInteractive", "-Command", probeScript)
	cmd.Dir = system
	cmd.Env = append(videoEnv(), "AG_VIDEO="+path)
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_NO_WINDOW, HideWindow: true}
	if err := cmd.Run(); err != nil {
		return errors.New("Windows 无法打开此视频，请检查媒体组件、编码格式或安装 FFmpeg")
	}
	return nil
}
