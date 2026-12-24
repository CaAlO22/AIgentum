//go:build windows

package install

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os/exec"
	"syscall"
	"time"
	"unicode/utf16"
)

// createHostShortcut writes a native Windows shortcut via WScript.Shell COM
// (one PowerShell process per call, UTF-16LE EncodedCommand avoids any quoting
// or codepage issues with Chinese paths), falling back to the pure-Go writer.
func createHostShortcut(path string, info ShortcutInfo) error {
	type payload struct {
		Path             string `json:"path"`
		TargetPath       string `json:"target"`
		Arguments        string `json:"args"`
		WorkingDirectory string `json:"workdir"`
		WindowStyle      uint32 `json:"style"`
		IconLocation     string `json:"icon"`
	}
	icon := info.IconLocation
	// WScript.Shell appends ,index itself; strip explicit ,0 if supplied.
	if len(icon) > 2 && icon[len(icon)-2:] == ",0" {
		icon = icon[:len(icon)-2]
	}
	p := payload{
		Path:             path,
		TargetPath:       info.TargetPath,
		Arguments:        info.Arguments,
		WorkingDirectory: info.WorkingDirectory,
		WindowStyle:      info.WindowStyle,
		IconLocation:     icon,
	}
	jb, err := json.Marshal(p)
	if err != nil {
		return err
	}
	b64JSON := base64.StdEncoding.EncodeToString(jb)

	script := fmt.Sprintf(`$ErrorActionPreference = 'Stop'
$json = [System.Text.Encoding]::UTF8.GetString([Convert]::FromBase64String('%s'))
$d = $json | ConvertFrom-Json
if (-not (Test-Path -LiteralPath (Split-Path -Parent $d.path))) {
    New-Item -ItemType Directory -Force -Path (Split-Path -Parent $d.path) | Out-Null
}
$ws = New-Object -ComObject WScript.Shell
$s = $ws.CreateShortcut($d.path)
$s.TargetPath = $d.target
$s.Arguments = $d.args
$s.WorkingDirectory = $d.workdir
$s.WindowStyle = [int]$d.style
if ($d.icon) { $s.IconLocation = $d.icon }
$s.Save()
`, b64JSON)

	u := utf16.Encode([]rune(script))
	raw := make([]byte, len(u)*2)
	for i, v := range u {
		raw[i*2] = byte(v)
		raw[i*2+1] = byte(v >> 8)
	}
	enc := base64.StdEncoding.EncodeToString(raw)

	psPath, err := exec.LookPath("powershell.exe")
	if err != nil {
		psPath = "powershell"
	}
	cmd := exec.Command(psPath, "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-EncodedCommand", enc)
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: 0x08000000, HideWindow: true}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	cmd.Stdout = &stderr

	done := make(chan error, 1)
	if err := cmd.Start(); err == nil {
		go func() { done <- cmd.Wait() }()
		select {
		case err = <-done:
			if err == nil {
				if info.AppUserModelID != "" {
					if aerr := SetShortcutAppUserModelID(path, info.AppUserModelID); aerr != nil {
						return fmt.Errorf("写入快捷方式应用标识失败: %w", aerr)
					}
				}
				return nil
			}
		case <-time.After(30 * time.Second):
			_ = cmd.Process.Kill()
			return fmt.Errorf("创建快捷方式超时")
		}
	} else {
		return fmt.Errorf("启动 PowerShell 失败: %w", err)
	}
	// COM failed: fall back to pure-Go writer so installation can continue.
	if fbErr := WriteShortcut(path, info); fbErr == nil {
		return nil
	}
	return fmt.Errorf("PowerShell COM 创建快捷方式失败: %v (%s)", err, stderr.String())
}
