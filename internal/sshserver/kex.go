// kex.go：密钥交换（RFC 4253 §7-8 + RFC 8731 curve25519-sha256）。
// 支持初始交换与运行中重协商；strict kex 协商成功后
// NEWKEYS 双向序列号归零（Terrapin 攻击缓解）。
package sshserver

import (
	"crypto/ecdh"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"fmt"
	"time"
)

// kexInit 对应一条 KEXINIT 消息。
type kexInit struct {
	raw          []byte // 完整负载（参与交换哈希）
	kex, hostkey []string
	ciphersC2S   []string
	ciphersS2C   []string
	macsC2S      []string
	macsS2C      []string
	compC2S      []string
	compS2C      []string
	firstFollows bool
	strictKex    bool // 对端宣告支持 strict kex
}

// parseKexInit 解析对端 KEXINIT 负载。
func parseKexInit(payload []byte) (*kexInit, error) {
	if len(payload) == 0 || payload[0] != msgKexInit {
		return nil, fmt.Errorf("sshserver: not a kexinit message")
	}
	r := newPktReader(payload)
	ki := &kexInit{raw: payload}
	r.u8() // msg type
	if len(r.b) < 16 {
		return nil, errMalformed
	}
	r.b = r.b[16:] // cookie
	ki.kex = r.namelist()
	ki.hostkey = r.namelist()
	ki.ciphersC2S = r.namelist()
	ki.ciphersS2C = r.namelist()
	ki.macsC2S = r.namelist()
	ki.macsS2C = r.namelist()
	ki.compC2S = r.namelist()
	ki.compS2C = r.namelist()
	r.namelist() // languages c2s
	r.namelist() // languages s2c
	ki.firstFollows = r.boolv()
	r.u32() // reserved
	if !r.ok() {
		return nil, errMalformed
	}
	ki.strictKex = containsString(ki.kex, strictKexClientMarker)
	return ki, nil
}

// namelist 读取一个逗号分隔的算法名列表。
func (r *pktReader) namelist() []string {
	s := r.str()
	if r.err != nil || len(s) == 0 {
		return nil
	}
	var out []string
	start := 0
	for i := 0; i <= len(s); i++ {
		if i == len(s) || s[i] == ',' {
			if i > start {
				out = append(out, string(s[start:i]))
			}
			start = i + 1
		}
	}
	return out
}

// appendNamelist 追加一个算法名列表。
func appendNamelist(b []byte, names []string) []byte {
	var s string
	for i, n := range names {
		if i > 0 {
			s += ","
		}
		s += n
	}
	return appendGoString(b, s)
}

// buildKexInit 构造本端 KEXINIT 负载（cookie 每次随机）。
func buildKexInit() []byte {
	var cookie [16]byte
	_, _ = rand.Read(cookie[:])
	b := make([]byte, 0, 512)
	b = append(b, msgKexInit)
	b = append(b, cookie[:]...)
	b = appendNamelist(b, serverKexAlgos)
	b = appendNamelist(b, serverHostkeyAlgo)
	b = appendNamelist(b, serverCipherAlgos)
	b = appendNamelist(b, serverCipherAlgos)
	b = appendNamelist(b, serverMacAlgos)
	b = appendNamelist(b, serverMacAlgos)
	b = appendNamelist(b, []string{"none"})
	b = appendNamelist(b, []string{"none"})
	b = appendNamelist(b, nil) // languages c2s
	b = appendNamelist(b, nil) // languages s2c
	b = appendBool(b, false)   // first_kex_packet_follows
	b = appendU32(b, 0)        // reserved
	return b
}

// algoSet 一次密钥交换协商出的算法组合。
type algoSet struct {
	kex, hostkey   string
	cipherC2S      string
	cipherS2C      string
	macC2S, macS2C string
	strictKex      bool
}

// negotiate 按客户端优先级选出双方共同支持的算法。
func negotiate(theirs *kexInit) (*algoSet, error) {
	pick := func(server, client []string) string {
		for _, c := range client {
			if isKexMarker(c) {
				continue // strict-kex 标记不参与实际协商
			}
			for _, s := range server {
				if s == c {
					return c
				}
			}
		}
		return ""
	}
	set := &algoSet{
		kex:       pick(serverKexAlgos, theirs.kex),
		hostkey:   pick(serverHostkeyAlgo, theirs.hostkey),
		cipherC2S: pick(serverCipherAlgos, theirs.ciphersC2S),
		cipherS2C: pick(serverCipherAlgos, theirs.ciphersS2C),
		macC2S:    pick(serverMacAlgos, theirs.macsC2S),
		macS2C:    pick(serverMacAlgos, theirs.macsS2C),
		strictKex: theirs.strictKex,
	}
	switch {
	case set.kex == "":
		return nil, fmt.Errorf("sshserver: no common kex algorithm")
	case set.hostkey == "":
		return nil, fmt.Errorf("sshserver: no common host key algorithm")
	case set.cipherC2S == "" || set.cipherS2C == "":
		return nil, fmt.Errorf("sshserver: no common cipher")
	case set.macC2S == "" || set.macS2C == "":
		return nil, fmt.Errorf("sshserver: no common mac")
	}
	// 压缩仅支持 none
	if !containsString(theirs.compC2S, "none") || !containsString(theirs.compS2C, "none") {
		return nil, fmt.Errorf("sshserver: client requires compression")
	}
	return set, nil
}

// isKexMarker 判断是否 strict-kex 协商标记。
func isKexMarker(s string) bool {
	return s == "kex-strict-s-v00@openssh.com" || s == strictKexClientMarker
}

func containsString(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// cipherKeyLen 返回算法密钥长度。
func cipherKeyLen(name string) int {
	if name == "aes128-ctr" {
		return 16
	}
	return 32 // aes256-ctr
}

// macKeyLen 返回 MAC 密钥长度（等于哈希输出长度）。
func macKeyLen(name string) int {
	if name == "hmac-sha2-512" {
		return 64
	}
	return 32
}

// hostKeyBlob 编码 ssh-ed25519 公钥为 SSH 公钥 blob。
func hostKeyBlob(pub ed25519.PublicKey) []byte {
	b := appendGoString(nil, "ssh-ed25519")
	return appendString(b, pub)
}

// exchangeHash 计算 H = SHA256(V_C || V_S || I_C || I_S || K_S || e || f || K)，
// 各字段按 SSH string/mpint 编码（RFC 4253 §8、RFC 8731 §3.4）。
func exchangeHash(clientVer, serverVer string, clientInit, serverInit, hostKey, qc, qs, k []byte) []byte {
	h := sha256.New()
	for _, s := range [][]byte{[]byte(clientVer), []byte(serverVer), clientInit, serverInit, hostKey, qc, qs} {
		_, _ = h.Write(appendString(nil, s))
	}
	_, _ = h.Write(appendMPInt(nil, k))
	return h.Sum(nil)
}

// signExchange 用主机密钥对交换哈希签名，返回 SSH 签名 blob。
func signExchange(host ed25519.PrivateKey, h []byte) []byte {
	sig := ed25519.Sign(host, h)
	b := appendGoString(nil, "ssh-ed25519")
	return appendString(b, sig)
}

// expandKey 按 RFC 4253 §7.2 派生指定字节数的密钥材料：
// K1 = HASH(K || H || ch || sessionID)，Kn = HASH(K || H || K(n-1))。
func expandKey(k, h, sessionID []byte, ch byte, n int) []byte {
	var out, prev []byte
	for len(out) < n {
		m := sha256.New()
		_, _ = m.Write(appendMPInt(nil, k))
		m.Write(h)
		if len(out) == 0 {
			m.Write([]byte{ch})
			m.Write(sessionID)
		} else {
			m.Write(prev)
		}
		prev = m.Sum(nil)
		out = append(out, prev...)
	}
	return out[:n]
}

// deriveKeys 由共享密钥与交换哈希派生双向密钥并构造方向状态。
// 返回 (c2s, s2c)：c2s 用于解密客户端流向，s2c 用于加密服务端流向。
func deriveKeys(k, h, sessionID []byte, set *algoSet) (dirState, dirState, error) {
	mk := func(cipherName, macName string, ivCh, keyCh, macCh byte) (dirState, error) {
		iv := expandKey(k, h, sessionID, ivCh, 16)
		key := expandKey(k, h, sessionID, keyCh, cipherKeyLen(cipherName))
		macKey := expandKey(k, h, sessionID, macCh, macKeyLen(macName))
		return buildDirState(cipherName, macName, iv, key, macKey)
	}
	c2s, err := mk(set.cipherC2S, set.macC2S, 'A', 'C', 'E')
	if err != nil {
		return dirState{}, dirState{}, err
	}
	s2c, err := mk(set.cipherS2C, set.macS2C, 'B', 'D', 'F')
	if err != nil {
		return dirState{}, dirState{}, err
	}
	return c2s, s2c, nil
}

// rekeyTimeout 等待对端完成一次重协商的上限。
// 交换期间服务端独占写通道，必须对等待设界，否则会被对端挂死。
const rekeyTimeout = 30 * time.Second

// maxDeferredDuringKex 重协商期间最多暂存的杂项包数量。
// 客户端可能在收到 KEXINIT 前继续发送 channel data，这些包需暂存
// 待交换完成后处理；设上限防止对端只发数据不发 KEXINIT 导致无限堆积。
const maxDeferredDuringKex = 64

// runKex 执行一次完整的服务端侧密钥交换。
//
// clientInit 为 nil 表示由服务端主动发起（达到 rekey 阈值）：
// 先发本端 KEXINIT，再等客户端回应；非 nil 表示客户端已发来 KEXINIT
// （首次握手，或客户端主动 rekey）。
func (c *conn) runKex(clientInit *kexInit) error {
	// 全程独占写通道，封住 NEWKEYS 之后、对端切换密钥之前的空档。
	// 详见 transport.lockWrite 的说明。
	c.tr.lockWrite()
	defer c.tr.unlockWrite()

	// 首次交换前 sessionID 尚未确定，此时 serveConn 已设置握手超时，
	// 不额外干预；重协商阶段才需要自己设置等待上限。
	if rekeying := c.sessionID != nil; rekeying {
		_ = c.nc.SetReadDeadline(time.Now().Add(rekeyTimeout))
		defer func() { _ = c.nc.SetReadDeadline(time.Time{}) }()
	}

	ours := buildKexInit()
	if err := c.tr.writePacketLocked(ours); err != nil {
		return err
	}

	theirs := clientInit
	if theirs == nil {
		ki, err := c.waitKexInit()
		if err != nil {
			return err
		}
		theirs = ki
	}

	set, err := negotiate(theirs)
	if err != nil {
		return err
	}

	// 猜测包丢弃：客户端 first_kex_packet_follows 且猜测与协商结果
	// 不一致时，其后紧跟的包需按协议静默丢弃（RFC 4253 §7.1）。
	if theirs.firstFollows &&
		(len(theirs.kex) == 0 || theirs.kex[0] != set.kex ||
			len(theirs.hostkey) == 0 || theirs.hostkey[0] != set.hostkey) {
		if _, err := c.tr.readPacket(); err != nil {
			return err
		}
	}

	// 等待 ECDH_INIT（期间只容忍 ignore/debug/unimplemented/disconnect）
	var qc []byte
	for {
		payload, err := c.tr.readPacket()
		if err != nil {
			return err
		}
		switch payload[0] {
		case msgKexEcdhInit:
			r := newPktReader(payload)
			r.u8()
			qc = r.str()
			if !r.ok() || len(qc) != 32 {
				return fmt.Errorf("sshserver: bad kex_ecdh_init")
			}
		case msgIgnore, msgDebug, msgUnimplemented:
			continue
		case msgDisconnect:
			return errDisconnected
		default:
			return fmt.Errorf("sshserver: unexpected message %d during kex", payload[0])
		}
		break
	}

	priv, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		return err
	}
	peerPub, err := ecdh.X25519().NewPublicKey(qc)
	if err != nil {
		return fmt.Errorf("sshserver: bad client kex public key")
	}
	shared, err := priv.ECDH(peerPub)
	if err != nil {
		return fmt.Errorf("sshserver: kex shared secret computation failed")
	}

	qs := priv.PublicKey().Bytes()
	ks := hostKeyBlob(c.cfg.HostKey.Public().(ed25519.PublicKey))
	h := exchangeHash(c.clientVersion, serverVersion, theirs.raw, ours, ks, qc, qs, shared)
	if c.sessionID == nil {
		c.sessionID = h // 仅首次交换确定 session_id
	}

	reply := make([]byte, 0, 128)
	reply = append(reply, msgKexEcdhReply)
	reply = appendString(reply, ks)
	reply = appendString(reply, qs)
	reply = appendString(reply, signExchange(c.cfg.HostKey, h))
	if err := c.tr.writePacketLocked(reply); err != nil {
		return err
	}
	if err := c.tr.writePacketLocked([]byte{msgNewKeys}); err != nil {
		return err
	}

	c2s, s2c, err := deriveKeys(shared, h, c.sessionID, set)
	if err != nil {
		return err
	}
	// NEWKEYS 之后我方后续发包立即使用新密钥
	c.tr.swapOut(s2c, set.strictKex)

	// 等待对端 NEWKEYS（期间同样只容忍杂项消息）
	for {
		payload, err := c.tr.readPacket()
		if err != nil {
			return err
		}
		switch payload[0] {
		case msgNewKeys:
		case msgIgnore, msgDebug, msgUnimplemented:
			continue
		case msgDisconnect:
			return errDisconnected
		default:
			return fmt.Errorf("sshserver: unexpected message %d before newkeys", payload[0])
		}
		break
	}
	c.tr.setIn(c2s, set.strictKex)
	c.tr.noteKexDone()
	return nil
}

// waitKexInit 等待对端回应 KEXINIT（服务端主动发起重协商时使用）。
// 期间到达的非 KEX 包暂存到 deferred，待交换完成后由主循环继续处理。
func (c *conn) waitKexInit() (*kexInit, error) {
	for {
		payload, err := c.tr.readPacket()
		if err != nil {
			return nil, err
		}
		switch payload[0] {
		case msgKexInit:
			return parseKexInit(payload)
		case msgIgnore, msgDebug, msgUnimplemented:
			continue
		case msgDisconnect:
			return nil, errDisconnected
		default:
			if len(c.deferred) >= maxDeferredDuringKex {
				return nil, fmt.Errorf("sshserver: peer sent %d non-kex packets during rekey", len(c.deferred))
			}
			c.deferred = append(c.deferred, payload)
		}
	}
}
