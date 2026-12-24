//go:build windows

package main

import (
	"fmt"
	"os/exec"
	"strings"
)

func cleanupGUITree(pid int) {
	if pid <= 0 {
		return
	}
	_ = exec.Command("taskkill", "/PID", fmt.Sprint(pid), "/T", "/F").Run()
}

func processAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	out, err := exec.Command("tasklist", "/FI", fmt.Sprintf("PID eq %d", pid), "/FO", "CSV", "/NH").CombinedOutput()
	if err != nil {
		return false
	}
	return strings.Contains(string(out), fmt.Sprintf(",\"%d\",", pid))
}

func unsupportedShellPath() string {
	return `C:\Windows\System32\cmd.exe`
}
