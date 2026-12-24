package config

import (
	"context"
	"errors"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"os"
	"path/filepath"
	"strings"
)

// UpdateBackground references the original local image or video. No input path is expanded by a shell or sent to a model.
func UpdateBackground(configPath, cwd, input string) (*Result, error) {
	return UpdateBackgroundContext(context.Background(), configPath, cwd, input, nil)
}

func UpdateBackgroundContext(ctx context.Context, configPath, cwd, input string, checking func()) (*Result, error) {
	target, _ := ResolvePath(configPath)
	input = strings.TrimSpace(input)
	if strings.EqualFold(input, "clear") {
		return updateSection(target, "appearance", map[string]any{"background_image": nil, "background_video": nil})
	}
	if len(input) >= 2 && (input[0] == '"' || input[0] == '\'') && input[0] == input[len(input)-1] {
		input = input[1 : len(input)-1]
	}
	if !cleanText(input, 4096) || input == "" {
		return nil, errors.New("请输入本地图片或视频路径")
	}
	home, _ := os.UserHomeDir()
	path, err := filepath.Abs(expandPath(input, cwd, home))
	if err != nil {
		return nil, err
	}
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("请选择普通图片或视频文件")
	}
	if format := videoFormat(path); format != "" {
		if checking != nil {
			checking()
		}
		if err := checkVideo(ctx, path, format); err != nil {
			return nil, err
		}
		return updateSection(target, "appearance", map[string]any{"background_image": nil, "background_video": filepath.ToSlash(path)})
	}
	if info.Size() > 32<<20 {
		return nil, errors.New("请使用不超过 32 MiB 的普通图片文件")
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	cfg, format, err := image.DecodeConfig(f)
	if err != nil || (format != "png" && format != "jpeg" && format != "gif") {
		return nil, errors.New("无法识别文件，请选择 PNG、JPEG、GIF 或 MP4 等视频")
	}
	if cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width > 8192 || cfg.Height > 8192 || cfg.Width*cfg.Height > 24_000_000 {
		return nil, errors.New("图片尺寸超限，请缩小至每边 8192 像素以内且不超过 2400 万像素")
	}
	if _, err := f.Seek(0, 0); err != nil {
		return nil, err
	}
	if _, _, err := image.Decode(f); err != nil {
		return nil, errors.New("图片数据损坏，未更换背景")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return updateSection(target, "appearance", map[string]any{"background_image": filepath.ToSlash(path), "background_video": nil})
}
