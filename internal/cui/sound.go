// sound.go：提示音组件。
// 两类事件音：等待用户审批（上行双音）与回合完成（下行双音）。
// 音色由纯标准库合成的内存 WAV 提供（44.1kHz 16bit 单声道）；
// 播放通道见平台实现（sound_windows.go / sound_other.go）。
package cui

import (
	"encoding/binary"
	"io"
	"math"
)

// ChimeKind 提示音类别。
type ChimeKind int

const (
	ChimeApproval ChimeKind = iota // 需要用户审批：上行双音（A5 -> C#6）
	ChimeDone                      // 回合完成：下行双音（C6 -> G5）
)

// SoundEnabled 提示音总开关（测试置 false 静音）。
var SoundEnabled = true

// Chime 播放提示音（本地前端）：Windows 经 winmm PlaySound 播放
// 合成音（异步、不阻塞渲染），其他平台向本地终端写 BEL 响铃。
func Chime(kind ChimeKind) {
	if !SoundEnabled {
		return
	}
	chime(kind)
}

// ChimeBell 以终端响铃提示（远程前端）：BEL 随输出流经 SSH 通道
// 传到客户端，由用户一侧的终端发声（审批两声、完成一声）。
func ChimeBell(w io.Writer, kind ChimeKind) {
	if !SoundEnabled {
		return
	}
	n := 2 // 审批：两声引起注意
	if kind == ChimeDone {
		n = 1
	}
	for i := 0; i < n; i++ {
		_, _ = io.WriteString(w, "\a")
	}
}

// chimeNote 单音：频率（Hz）与时长（秒）。
type chimeNote struct {
	freq float64
	dur  float64
}

const (
	sampleRate = 44100 // WAV 采样率
	noteGap    = 0.01  // 音符间隔（秒）
)

// 事件音定义：上行示意"需要你"，下行示意"已完成"。
var (
	approvalWav = synthWav([]chimeNote{{880.00, .10}, {1108.73, .18}})
	doneWav     = synthWav([]chimeNote{{1046.50, .09}, {783.99, .22}})
)

// synthWav 合成一段双音提示音并封装为 WAV 字节：基频叠加两次
// 谐波（更接近铃音），4ms 线性起音 + 指数衰减包络（避免爆音）。
func synthWav(notes []chimeNote) []byte {
	total := 0
	for i, n := range notes {
		total += int(n.dur * sampleRate)
		if i < len(notes)-1 {
			total += int(noteGap * sampleRate)
		}
	}
	buf := make([]byte, 44+total*2) // 44 字节 WAV 头 + 16bit 样本
	copy(buf[0:], "RIFF")
	binary.LittleEndian.PutUint32(buf[4:], uint32(36+total*2))
	copy(buf[8:], "WAVE")
	copy(buf[12:], "fmt ")
	binary.LittleEndian.PutUint32(buf[16:], 16) // fmt 块长度
	binary.LittleEndian.PutUint16(buf[20:], 1)  // PCM
	binary.LittleEndian.PutUint16(buf[22:], 1)  // 单声道
	binary.LittleEndian.PutUint32(buf[24:], sampleRate)
	binary.LittleEndian.PutUint32(buf[28:], sampleRate*2) // 字节率
	binary.LittleEndian.PutUint16(buf[32:], 2)            // 块对齐
	binary.LittleEndian.PutUint16(buf[34:], 16)           // 位深
	copy(buf[36:], "data")
	binary.LittleEndian.PutUint32(buf[40:], uint32(total*2))

	pos := 44
	for i, n := range notes {
		cnt := int(n.dur * sampleRate)
		tau := n.dur / 4 // 衰减时间常数
		for j := 0; j < cnt; j++ {
			t := float64(j) / sampleRate
			env := math.Exp(-t / tau)
			if t < 0.004 {
				env *= t / 0.004
			}
			s := 0.5*math.Sin(2*math.Pi*n.freq*t) +
				0.2*math.Sin(4*math.Pi*n.freq*t) +
				0.08*math.Sin(6*math.Pi*n.freq*t)
			binary.LittleEndian.PutUint16(buf[pos:], uint16(int16(env*s*32767)))
			pos += 2
		}
		if i < len(notes)-1 {
			pos += int(noteGap*sampleRate) * 2 // 间隔区保持静音
		}
	}
	return buf
}
