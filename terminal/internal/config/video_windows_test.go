package config

import (
	"os/exec"
	"path/filepath"
	"testing"
)

func TestWindowsVideoWithoutFFmpeg(t *testing.T) {
	ffmpeg, err := FindFFmpeg()
	if err != nil {
		t.Skip("fixture generator unavailable")
	}
	dir := t.TempDir()
	src := filepath.Join(dir, "视频 ' & $ 01.mp4")
	cmd := exec.Command(ffmpeg, "-nostdin", "-loglevel", "error", "-f", "lavfi", "-i", "testsrc2=size=320x180:rate=12:duration=1", "-c:v", "libx264", "-pix_fmt", "yuv420p", src)
	if data, err := cmd.CombinedOutput(); err != nil {
		t.Skipf("H.264 fixture unavailable: %v %s", err, data)
	}
	t.Setenv("PATH", "")
	res, err := UpdateBackground(filepath.Join(dir, "config.json"), dir, src)
	if err != nil {
		t.Fatal(err)
	}
	if res.Config.Appearance.BackgroundVideo != filepath.ToSlash(src) || res.Config.Appearance.BackgroundImage != "" {
		t.Fatalf("expected original video path: %+v", res.Config.Appearance)
	}
}
