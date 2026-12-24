//go:build windows

package host

import (
	"os/exec"
	"testing"
)

func TestApplyNoWindowSysProcSetsCreateNoWindow(t *testing.T) {
	cmd := exec.Command("wezterm.exe", "--version")
	applyNoWindowSysProc(cmd)
	if cmd.SysProcAttr == nil {
		t.Fatal("SysProcAttr must be set")
	}
	const createNoWindow = 0x08000000
	if cmd.SysProcAttr.CreationFlags&createNoWindow == 0 {
		t.Fatalf("expected CREATE_NO_WINDOW flag, got %#x", cmd.SysProcAttr.CreationFlags)
	}
	if !cmd.SysProcAttr.HideWindow {
		t.Fatal("expected HideWindow=true")
	}
}
