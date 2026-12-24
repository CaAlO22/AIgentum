package config

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/png"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestVideoBackground(t *testing.T) {
	ffmpeg, err := FindFFmpeg()
	if err != nil {
		t.Skip(err)
	}
	dir := t.TempDir()
	target := filepath.Join(dir, "config.json")
	name := "视频 test & 1.MP4"
	src := filepath.Join(dir, name)
	cmd := exec.Command(ffmpeg, "-nostdin", "-loglevel", "error", "-f", "lavfi", "-i", "testsrc2=size=320x180:rate=12:duration=6", "-c:v", "mpeg4", src)
	if data, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("creating fixture: %v %s", err, data)
	}
	picture := filepath.Join(dir, "photo.png")
	var imageData bytes.Buffer
	if err := png.Encode(&imageData, image.NewRGBA(image.Rect(0, 0, 2, 2))); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(picture, imageData.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := UpdateBackground(target, dir, picture); err != nil {
		t.Fatal(err)
	}
	res, err := UpdateBackground(target, dir, "\""+name+"\"")
	if err != nil {
		t.Fatal(err)
	}
	if res.Config.Appearance.BackgroundVideo != filepath.ToSlash(src) || res.Config.Appearance.BackgroundImage != "" {
		t.Fatalf("expected original file: %+v", res.Config.Appearance)
	}
	saved, _ := os.ReadFile(target)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if _, err := UpdateBackgroundContext(ctx, target, dir, name, cancel); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "broken.mp4"), []byte("not video"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := UpdateBackground(target, dir, "broken.mp4"); err == nil {
		t.Fatal("accepted invalid video")
	}
	current, _ := os.ReadFile(target)
	_, cacheErr := os.Stat(filepath.Join(dir, "backgrounds"))
	if !bytes.Equal(saved, current) || !os.IsNotExist(cacheErr) {
		t.Fatal("failed probes changed background or wrote a cache")
	}
	if cleared, err := UpdateBackground(target, dir, "clear"); err != nil || cleared.Config.Appearance.BackgroundVideo != "" {
		t.Fatalf("clear: %v %v", cleared, err)
	}
	if _, err := UpdateBackground(target, dir, name); err != nil {
		t.Fatal(err)
	}
	if reverted, err := UpdateBackground(target, dir, picture); err != nil || reverted.Config.Appearance.BackgroundVideo != "" || reverted.Config.Appearance.BackgroundImage != filepath.ToSlash(picture) {
		t.Fatalf("image should replace the video: %v %v", reverted, err)
	}
	if _, err := os.Stat(src); err != nil {
		t.Fatal("original video removed")
	}
}
