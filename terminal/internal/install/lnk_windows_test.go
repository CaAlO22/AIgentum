//go:build windows

package install

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"os/exec"
	"path/filepath"
	"testing"
	"unicode/utf16"
)

// TestNativeCOMReadsShortcut verifies Windows WScript.Shell COM (the same
// mechanism Explorer / Start Menu uses) resolves our installed shortcut.
func TestNativeCOMReadsShortcut(t *testing.T) {
	ctx := t.Context()
	base := filepath.Join(t.TempDir(), "中文 COM 目录")
	simRoot := filepath.Join(base, "sim")
	binDir := filepath.Join(base, "命令 bin")
	appDir := filepath.Join(base, "开始 菜单")

	o := baseOptions(buildZipBytes(t, testPayloadFiles(".exe"), false, ""), simRoot, EditionTerminal, "0.3.0", "windows")
	o.BinDir = binDir
	o.AppDir = appDir
	res, err := Install(ctx, o)
	if err != nil || !res.OK {
		t.Fatalf("install: %v %+v", err, res)
	}

	// Build PowerShell script via JSON args passed in base64 UTF-16LE EncodedCommand.
	argsJSON, _ := json.Marshal(map[string]string{"lnk": res.AppEntry, "ag": filepath.Join(binDir, "ag.exe")})
	ps := `$ErrorActionPreference='Stop'
[Console]::OutputEncoding = [System.Text.Encoding]::UTF8
$d = [System.Text.Encoding]::UTF8.GetString([Convert]::FromBase64String('` + base64.StdEncoding.EncodeToString(argsJSON) + `')) | ConvertFrom-Json
$ws = New-Object -ComObject WScript.Shell
$s = $ws.CreateShortcut($d.lnk)
$folder = (New-Object -ComObject Shell.Application).Namespace((Split-Path -Parent $d.lnk))
$item = $folder.ParseName((Split-Path -Leaf $d.lnk))
$aumid = $item.ExtendedProperty('System.AppUserModel.ID')
@{ target = $s.TargetPath; args = $s.Arguments; style = [int]$s.WindowStyle; aumid = $aumid } | ConvertTo-Json -Compress
`
	u := utf16.Encode([]rune(ps))
	raw := make([]byte, len(u)*2)
	for i, v := range u {
		raw[i*2] = byte(v)
		raw[i*2+1] = byte(v >> 8)
	}
	enc := base64.StdEncoding.EncodeToString(raw)
	cmd := exec.Command("powershell.exe", "-NoProfile", "-NonInteractive", "-EncodedCommand", enc)
	var out, errBuf bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errBuf
	if err := cmd.Run(); err != nil {
		t.Fatalf("powershell COM read failed: %v %s", err, errBuf.String())
	}
	var got struct {
		Target string `json:"target"`
		Args   string `json:"args"`
		Style  int    `json:"style"`
		Aumid  string `json:"aumid"`
	}
	if err := json.Unmarshal(bytes.TrimSpace(out.Bytes()), &got); err != nil {
		t.Fatalf("parse COM output %q: %v", out.String(), err)
	}
	agPath := filepath.Join(binDir, "ag.exe")
	assertSameFile(t, got.Target, agPath)
	if got.Args != "" {
		t.Fatalf("COM Arguments should be empty for plain ag shortcut, got %q", got.Args)
	}
	if got.Style != 1 {
		t.Fatalf("COM WindowStyle=%d", got.Style)
	}
	if got.Aumid != AppUserModelID {
		t.Fatalf("Shell ExtendedProperty(System.AppUserModel.ID)=%q want %q", got.Aumid, AppUserModelID)
	}
}
