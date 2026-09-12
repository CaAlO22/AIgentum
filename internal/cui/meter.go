// meter.go：基于滑动窗口的输出速率计量器。
// token 数按字节/4 估算（与 engine 包的估算口径一致），
// 速率取最近 window 时间内的吞吐，比全程平均更能反映"当前"速度。
package cui

import "time"

// bytesPerToken token 估算口径：字节 / 4。
const bytesPerToken = 4

type meterSample struct {
	at    time.Time
	total int // 该时刻的累计字节数
}

// Meter 滑动窗口速率计。非并发安全，由上层串行调用。
type Meter struct {
	window  time.Duration
	start   time.Time
	total   int
	samples []meterSample
}

// NewMeter 创建窗口期为 window 的速率计。
func NewMeter(window time.Duration) *Meter {
	return &Meter{window: window}
}

// Reset 清零计数（下一次 Add 重新起算）。
func (m *Meter) Reset() {
	m.start = time.Time{}
	m.total = 0
	m.samples = nil
}

// Add 记录一次增量。
func (m *Meter) Add(n int) { m.AddAt(n, time.Now()) }

// AddAt 记录一次增量（指定时间，便于测试）。
func (m *Meter) AddAt(n int, t time.Time) {
	if m.start.IsZero() {
		m.start = t
	}
	if n <= 0 {
		return
	}
	m.total += n
	m.samples = append(m.samples, meterSample{at: t, total: m.total})
	m.prune(t)
}

// prune 丢弃窗口之外且不再作为速率基线的样本（保留临界前最后一个）。
func (m *Meter) prune(now time.Time) {
	cutoff := now.Add(-2 * m.window)
	keep := 0
	for i, s := range m.samples {
		if s.at.Before(cutoff) {
			keep = i
		} else {
			break
		}
	}
	if keep > 0 {
		m.samples = m.samples[keep:]
	}
}

// Rate 返回当前速率（token/s，按滑动窗口估算）。
func (m *Meter) Rate() float64 { return m.rateAt(time.Now()) }

func (m *Meter) rateAt(now time.Time) float64 {
	if m.start.IsZero() {
		return 0
	}
	elapsed := now.Sub(m.start)
	if elapsed <= 0 {
		return 0
	}
	span := m.window
	if elapsed < span {
		span = elapsed
	}
	if span < 200*time.Millisecond {
		return 0 // 起步阶段，避免抖动
	}
	cutoff := now.Add(-span)
	base := 0
	for _, s := range m.samples {
		if s.at.Before(cutoff) {
			base = s.total
		} else {
			break
		}
	}
	return float64(m.total-base) / float64(bytesPerToken) / span.Seconds()
}

// Elapsed 返回计时以来的耗时。
func (m *Meter) Elapsed() time.Duration {
	if m.start.IsZero() {
		return 0
	}
	return time.Since(m.start)
}

// Bytes 返回累计字节数。
func (m *Meter) Bytes() int { return m.total }
