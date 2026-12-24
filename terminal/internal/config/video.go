package config

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// Force a container demuxer. Do not auto-detect playlists or interpret a
// renamed text file as a list of other files/URLs to open.
func videoFormat(path string) string {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".mp4", ".m4v", ".mov", ".3gp":
		return "mov"
	case ".mkv", ".webm":
		return "matroska"
	case ".avi":
		return "avi"
	case ".wmv":
		return "asf"
	case ".mpeg", ".mpg":
		return "mpeg"
	case ".ts", ".m2ts":
		return "mpegts"
	case ".flv":
		return "flv"
	case ".ogv":
		return "ogg"
	}
	return ""
}

func FindFFmpeg() (string, error) {
	name := "ffmpeg"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	if exe, err := os.Executable(); err == nil {
		local := filepath.Join(filepath.Dir(exe), "runtime", name)
		if p, err := exec.LookPath(local); err == nil {
			return p, nil
		}
	}
	if path, err := exec.LookPath(name); err == nil && filepath.IsAbs(path) {
		return path, nil
	}
	return "", errors.New("视频背景需要 FFmpeg，请将其安装到 PATH 或放在 ag 的 runtime 目录")
}

// Validate a video stream before replacing the last known-good background. Actual
// playback belongs to the GUI and uses the original path, never a GIF.
func checkVideo(ctx context.Context, path, format string) error {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	ffmpeg, err := FindFFmpeg()
	if err != nil {
		err = probeNativeVideo(ctx, path, err)
	} else {
		cmd := exec.CommandContext(ctx, ffmpeg, "-nostdin", "-hide_banner", "-loglevel", "error", "-xerror", "-abort_on", "empty_output",
			"-hwaccel", "auto", "-protocol_whitelist", "file", "-f", format, "-i", path,
			"-map", "0:V:0", "-an", "-sn", "-dn", "-frames:v", "1", "-f", "null", "-")
		cmd.Env = videoEnv()
		if cmd.Run() != nil {
			err = errors.New("无法读取视频首帧，请检查文件及编码格式")
		}
	}
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return errors.New("读取视频超时，保留原背景")
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return err
}

func videoEnv() []string {
	env := []string{}
	for _, key := range []string{"SystemRoot", "TEMP", "TMP", "TMPDIR", "LANG", "USERPROFILE", "LOCALAPPDATA", "APPDATA"} {
		if v, ok := os.LookupEnv(key); ok {
			env = append(env, key+"="+v)
		}
	}
	return env
}
