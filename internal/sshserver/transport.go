// transport.go：SSH 二进制包协议传输层（RFC 4253 §6）。
// 包结构：uint32 包长 + byte 填充长 + payload + 随机填充，
// 加密后整体密文之后追加 MAC（seq || 明文包）。
// NEWKEYS 之后按方向切换加密/MAC 状态；序列号独立计数。
package sshserver

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/binary"
	"fmt"
	"hash"
	"io"
	"sync"
	"time"
)

const (
	// maxPacketLen 接收包长度上限（协议推荐 32768 + 头部余量）。
	maxPacketLen = 32768 + 1024
	// minPadding 最小填充字节数（RFC 4253 §6）。
	minPadding = 4
)

// 重协商（rekey）阈值：达到任一条件即由服务端主动发起新的密钥交换。
// 对齐 OpenSSH 的 RekeyLimit 思路（默认 1 小时 / 约 1GB）。
//
// 不 rekey 的后果：整段会话长期复用同一个 X25519 临时密钥，
// 一旦进程内存泄露，全部历史流量可被解密（失去前向保密）。
// 声明为变量以便测试覆盖默认值（生产取值见下方初始化）。
var (
	rekeyAfterBytes uint64 = 1 << 30       // 1 GiB（收发合计）
	rekeyAfterTime         = 1 * time.Hour // 或自上次交换起满 1 小时
)

// dirState 单一方向的加密/MAC/序列号状态。
type dirState struct {
	cipher    cipher.Stream    // nil = 明文阶段
	hash      func() hash.Hash // MAC 哈希构造器（nil = 无 MAC）
	macKey    []byte
	macSize   int
	blockSize int // 明文 8，AES-CTR/GCM 16
	seq       uint32
}

// transport 在一个字节流上读写 SSH 包。写侧有锁（多 goroutine 共写），
// 读侧假定单 goroutine（连接主循环）串行读取。
type transport struct {
	rw  io.ReadWriter
	wmu sync.Mutex
	in  dirState // 客户端 -> 服务端
	out dirState // 服务端 -> 客户端

	// 重协商记账：outBytes 由写锁保护，inBytes 与 lastKex 由读侧串行访问。
	inBytes  uint64
	outBytes uint64
	lastKex  time.Time
}

func newTransport(rw io.ReadWriter) *transport {
	return &transport{
		rw:      rw,
		in:      dirState{blockSize: 8},
		out:     dirState{blockSize: 8},
		lastKex: time.Now(),
	}
}

// shouldRekey 是否已触发重协商条件（由连接主循环在读取下一个包前调用）。
func (t *transport) shouldRekey() bool {
	if t.in.cipher == nil {
		return false // 首次交换尚未完成
	}
	t.wmu.Lock()
	sent := t.outBytes
	since := time.Since(t.lastKex)
	t.wmu.Unlock()
	return sent+t.inBytes >= rekeyAfterBytes || since >= rekeyAfterTime
}

// noteKexDone 记录一次密钥交换完成，重置数据量与时间记账。
// 调用方必须已持有写锁（runKex 在整个交换期间独占写通道）；
// 若在此加锁会与 runKex 持有的锁形成死锁。
func (t *transport) noteKexDone() {
	t.outBytes = 0
	t.lastKex = time.Now()
	t.inBytes = 0
}

// lockWrite / unlockWrite 供密钥交换期间独占写通道。
//
// 为什么需要：服务端发出 NEWKEYS 后会立即切换到新密钥，而客户端要收到
// NEWKEYS 才切换。这段空档里若其它 goroutine（channel data）用新密钥发包，
// 对端将按旧密钥解析而失败。独占写锁可以封住这个窗口。
func (t *transport) lockWrite()   { t.wmu.Lock() }
func (t *transport) unlockWrite() { t.wmu.Unlock() }

// readPacket 读取并（若已加密）解密/校验一个包，返回 payload。
func (t *transport) readPacket() ([]byte, error) {
	if t.in.cipher == nil {
		return t.readPlainPacket()
	}
	bs := t.in.blockSize
	first := make([]byte, bs)
	if _, err := io.ReadFull(t.rw, first); err != nil {
		return nil, err
	}
	t.in.cipher.XORKeyStream(first, first)

	pktLen := binary.BigEndian.Uint32(first[:4])
	total := 4 + int(pktLen)
	if pktLen < 5 || total < bs || total%bs != 0 || total > maxPacketLen {
		return nil, fmt.Errorf("sshserver: bad encrypted packet length %d", pktLen)
	}
	rest := make([]byte, total-bs+t.in.macSize)
	if _, err := io.ReadFull(t.rw, rest); err != nil {
		return nil, err
	}
	// 线上格式：密文在前，MAC 附后（RFC 4253 §6）
	ct, mac := rest[:total-bs], rest[total-bs:]
	t.in.cipher.XORKeyStream(ct, ct)
	full := append(first, ct...)

	if t.in.macSize > 0 {
		if !t.verifyMac(t.in, full, mac) {
			return nil, fmt.Errorf("sshserver: MAC mismatch")
		}
	}
	t.inBytes += uint64(len(first) + len(rest))
	t.in.seq++
	return splitPacket(full)
}

// readPlainPacket 读取 NEWKEYS 之前的明文包。
func (t *transport) readPlainPacket() ([]byte, error) {
	var hdr [4]byte
	if _, err := io.ReadFull(t.rw, hdr[:]); err != nil {
		return nil, err
	}
	pktLen := binary.BigEndian.Uint32(hdr[:])
	total := 4 + int(pktLen)
	if pktLen < 5 || total < 16 || total%8 != 0 || total > maxPacketLen {
		return nil, fmt.Errorf("sshserver: bad plain packet length %d", pktLen)
	}
	rest := make([]byte, pktLen)
	if _, err := io.ReadFull(t.rw, rest); err != nil {
		return nil, err
	}
	t.inBytes += uint64(len(hdr) + len(rest))
	t.in.seq++
	return splitPacket(append(hdr[:], rest...))
}

// splitPacket 从完整包（含 4 字节长度头）中取出 payload 并校验填充。
func splitPacket(full []byte) ([]byte, error) {
	if len(full) < 5 {
		return nil, errMalformed
	}
	padLen := int(full[4])
	if padLen < minPadding || 5+padLen > len(full) {
		return nil, fmt.Errorf("sshserver: bad padding length %d", padLen)
	}
	payload := full[5 : len(full)-padLen]
	if len(payload) == 0 {
		return nil, errMalformed
	}
	return payload, nil
}

// verifyMac 校验 seq || full 的 HMAC。
func (t *transport) verifyMac(d dirState, full, mac []byte) bool {
	m := hmac.New(d.hash, d.macKey)
	m.Write(u32be(d.seq))
	m.Write(full)
	return hmac.Equal(m.Sum(nil), mac)
}

func u32be(v uint32) []byte {
	var b [4]byte
	binary.BigEndian.PutUint32(b[:], v)
	return b[:]
}

// writePacket 组包并写出（加密/MAC 按当前 out 状态）。
func (t *transport) writePacket(payload []byte) error {
	t.wmu.Lock()
	defer t.wmu.Unlock()
	return t.writePacketLocked(payload)
}

// writePacketLocked 组包写出，调用方必须已持有写锁。
// 密钥交换过程用它，以便全程独占写通道（见 lockWrite）。
func (t *transport) writePacketLocked(payload []byte) error {
	if len(payload) == 0 || len(payload) > maxPacketLen-32 {
		return fmt.Errorf("sshserver: payload size %d out of range", len(payload))
	}

	bs := t.out.blockSize
	pad := bs - (5+len(payload))%bs
	if pad < minPadding {
		pad += bs
	}
	pktLen := 1 + len(payload) + pad
	buf := make([]byte, 0, 4+pktLen+t.out.macSize)
	buf = appendU32(buf, uint32(pktLen))
	buf = append(buf, byte(pad))
	buf = append(buf, payload...)
	// 随机填充
	padStart := len(buf)
	buf = buf[:4+pktLen]
	if _, err := rand.Read(buf[padStart:]); err != nil {
		return err
	}
	// MAC 计算于明文包之上、附于密文之后（RFC 4253 §6）。
	var mac []byte
	if t.out.macSize > 0 {
		m := hmac.New(t.out.hash, t.out.macKey)
		m.Write(u32be(t.out.seq))
		m.Write(buf)
		mac = m.Sum(nil)
	}
	if t.out.cipher != nil {
		t.out.cipher.XORKeyStream(buf, buf)
	}
	if mac != nil {
		buf = append(buf, mac...)
	}
	if _, err := t.rw.Write(buf); err != nil {
		return err
	}
	t.outBytes += uint64(len(buf))
	t.out.seq++
	return nil
}

// swapOut 在发出 NEWKEYS 之后切换发送方向密钥。
// strict 为 true 时序列号归零（Terrapin 缓解）。
// 调用方必须持有写锁（密钥交换期间由 runKex 独占）。
func (t *transport) swapOut(d dirState, strict bool) {
	if strict {
		d.seq = 0
	} else {
		d.seq = t.out.seq
	}
	t.out = d
}

// setIn 在收到对端 NEWKEYS 之后切换接收方向密钥（读循环串行调用）。
func (t *transport) setIn(d dirState, strict bool) {
	if strict {
		d.seq = 0
	} else {
		d.seq = t.in.seq
	}
	t.in = d
}

// buildDirState 依据算法名与派生密钥构造方向状态。
func buildDirState(cipherName, macName string, iv, key, macKey []byte) (dirState, error) {
	d := dirState{macKey: macKey, blockSize: 16}
	switch cipherName {
	case "aes256-ctr", "aes128-ctr":
		block, err := aes.NewCipher(key)
		if err != nil {
			return d, err
		}
		d.cipher = cipher.NewCTR(block, iv)
	default:
		return d, fmt.Errorf("sshserver: unsupported cipher %q", cipherName)
	}
	switch macName {
	case "hmac-sha2-256":
		d.hash, d.macSize = sha256.New, sha256.Size
	case "hmac-sha2-512":
		d.hash, d.macSize = sha512.New, sha512.Size
	default:
		return d, fmt.Errorf("sshserver: unsupported mac %q", macName)
	}
	return d, nil
}
