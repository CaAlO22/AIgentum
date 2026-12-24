package config

import (
	"bytes"
	"image"
	"image/jpeg"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestBackgroundUpdate(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "config.json")
	initial := []byte("{\"version\":1,\"appearance\":{\"scheme\":\"light\",\"custom\":true},\"provider\":{\"model\":\"test\",\"url\":\"http://127.0.0.1:9000\"}}")
	if err := os.WriteFile(target, initial, 0600); err != nil {
		t.Fatal(err)
	}
	im := image.NewRGBA(image.Rect(0, 0, 4, 2))
	for _, format := range []string{"jpeg", "png"} {
		name := "图片 空格." + format
		var buf bytes.Buffer
		if format == "png" {
			_ = png.Encode(&buf, im)
		} else {
			_ = jpeg.Encode(&buf, im, nil)
		}
		if err := os.WriteFile(filepath.Join(dir, name), buf.Bytes(), 0600); err != nil {
			t.Fatal(err)
		}
		got, err := UpdateBackground(target, dir, "\""+name+"\"")
		if err != nil || got.Config.Appearance.BackgroundImage != filepath.ToSlash(filepath.Join(dir, name)) {
			t.Fatalf("%+v %v", got, err)
		}
	}
	old, _ := os.ReadFile(target)
	for _, bad := range []string{"missing", "config.json", ".", ""} {
		if _, err := UpdateBackground(target, dir, bad); err == nil {
			t.Fatal("accepted", bad)
		}
		after, _ := os.ReadFile(target)
		if !bytes.Equal(old, after) {
			t.Fatal("bad image changed config")
		}
	}
	r, err := UpdateBackground(target, dir, "clear")
	raw, _ := os.ReadFile(target)
	if err != nil || r.Config.Appearance.BackgroundImage != "" || r.Config.Appearance.Scheme != "light" || r.Config.Provider.Model != "test" || !strings.Contains(string(raw), "custom") {
		t.Fatalf("clear lost settings: %s, %v", raw, err)
	}
	for _, broken := range []string{"{}{}", "{\"version\":2}", "{\"appearance\":false}"} {
		if err := os.WriteFile(target, []byte(broken), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := UpdateBackground(target, dir, "clear"); err == nil {
			t.Fatal("overwrote invalid config")
		}
	}
}
