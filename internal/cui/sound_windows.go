//go:build windows

// sound_windows.go：提示音的 Windows 实现：winmm PlaySound 播放
// 内存 WAV（SND_MEMORY|SND_ASYNC）。异步播放期间缓冲必须保持
// 有效，事件音为包级变量，地址稳定。
package cui

import (
	"syscall"
	"unsafe"
)

// PlaySound 播放标志。
const (
	sndAsync  = 0x0001
	sndMemory = 0x0004
)

var (
	winmm         = syscall.NewLazyDLL("winmm.dll")
	procPlaySound = winmm.NewProc("PlaySoundW")
)

// chime 按类别播放合成音（无音频设备时静默失败，不阻塞）。
func chime(kind ChimeKind) {
	wav := doneWav
	if kind == ChimeApproval {
		wav = approvalWav
	}
	procPlaySound.Call(uintptr(unsafe.Pointer(&wav[0])), 0, sndAsync|sndMemory)
}
