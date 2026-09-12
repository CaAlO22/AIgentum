// Package sshserver 实现一个极简的 SSH-2 服务端（仅依赖标准库），
// 为 ag-remote 提供远端接入能力：
//
//   - 传输层：二进制包协议（RFC 4253 §6），aes128/256-ctr 加密 + hmac-sha2-256/512
//   - 密钥交换：curve25519-sha256（RFC 8731），主机密钥 ssh-ed25519，
//     支持 strict kex（Terrapin 缓解）与密钥重协商
//   - 用户认证：password 与 publickey（ed25519，authorized_keys）
//   - 连接协议（RFC 4254）：session 通道 + pty-req / shell / window-change
//
// 刻意不支持的特性：端口转发、x11、sftp/subsystem、exec、压缩——
// 本服务的唯一目的是把一个交互式 aigentum 会话暴露给 ssh 客户端。
package sshserver

import (
	"encoding/binary"
	"errors"
)

// SSH 消息类型（RFC 4251 §11 / RFC 4252 / RFC 4254）。
const (
	msgDisconnect     = 1
	msgIgnore         = 2
	msgUnimplemented  = 3
	msgDebug          = 4
	msgServiceRequest = 5
	msgServiceAccept  = 6
	msgExtInfo        = 7

	msgKexInit      = 20
	msgNewKeys      = 21
	msgKexEcdhInit  = 30
	msgKexEcdhReply = 31

	msgUserauthRequest = 50
	msgUserauthFailure = 51
	msgUserauthSuccess = 52
	msgUserauthBanner  = 53
	msgUserauthPkOk    = 60

	msgGlobalRequest   = 80
	msgRequestSuccess  = 81
	msgRequestFailure  = 82
	msgChannelOpen     = 90
	msgChannelOpenConf = 91
	msgChannelOpenFail = 92
	msgWindowAdjust    = 93
	msgChannelData     = 94
	msgChannelExtData  = 95
	msgChannelEof      = 96
	msgChannelClose    = 97
	msgChannelRequest  = 98
	msgChannelSuccess  = 99
	msgChannelFailure  = 100
)

// 通道打开失败原因码（RFC 4254 §5.1）。
const (
	openFailAdministrativelyProhibited = 1
	openFailUnknownChannelType         = 3
	openFailResourceShortage           = 4
)

// 断连原因码（RFC 4253 §11.1）。
const (
	discProtocolError           = 2
	discKeyExchangeFailed       = 3
	discMacError                = 5
	discServiceNotAvailable     = 7
	discNoMoreAuthMethods       = 14
	discIllegalUserName         = 15
	discTooManyAuthFailuresText = "Too many authentication failures"
)

// 本端支持的算法（按优先级排列）。
// kex 列表末尾的 kex-strict-s-v00@openssh.com 是 Terrapin 缓解的
// 协商标记（OpenSSH 9.6+），不会作为实际算法被选中。
var (
	serverKexAlgos    = []string{"curve25519-sha256", "curve25519-sha256@libssh.org", "kex-strict-s-v00@openssh.com"}
	serverHostkeyAlgo = []string{"ssh-ed25519"}
	serverCipherAlgos = []string{"aes256-ctr", "aes128-ctr"}
	serverMacAlgos    = []string{"hmac-sha2-256", "hmac-sha2-512"}
)

// strictKexClientMarker 客户端宣告支持 strict kex 的标记。
const strictKexClientMarker = "kex-strict-c-v00@openssh.com"

// 协议版本串（不含 CRLF；交换哈希使用该形式）。
const (
	serverVersion   = "SSH-2.0-AIgentumRemote_1.0"
	clientVersionLo = "SSH-2.0-"
)

// errMalformed 表示包内字段缺失或长度非法。
var errMalformed = errors.New("sshserver: malformed packet")

// errDisconnected 表示对端主动断连（DISCONNECT 消息）。
var errDisconnected = errors.New("sshserver: peer disconnected")

// ---- 包负载编解码 ----

// pktReader 顺序读取 SSH 包负载中的字段。
// 任何字段越界都会置 err，后续读取返回零值。
type pktReader struct {
	b   []byte
	err error
}

func newPktReader(payload []byte) *pktReader { return &pktReader{b: payload} }

func (r *pktReader) ok() bool { return r.err == nil }

func (r *pktReader) fail() {
	if r.err == nil {
		r.err = errMalformed
	}
}

// u8 读取一个字节。
func (r *pktReader) u8() byte {
	if len(r.b) == 0 {
		r.fail()
		return 0
	}
	v := r.b[0]
	r.b = r.b[1:]
	return v
}

// u32 读取一个大端 uint32。
func (r *pktReader) u32() uint32 {
	if len(r.b) < 4 {
		r.fail()
		return 0
	}
	v := binary.BigEndian.Uint32(r.b)
	r.b = r.b[4:]
	return v
}

// boolv 读取一个 SSH boolean。
func (r *pktReader) boolv() bool { return r.u8() != 0 }

// str 读取一个 SSH string（返回底层数组切片，不拷贝）。
func (r *pktReader) str() []byte {
	n := r.u32()
	if r.err != nil || uint64(n) > uint64(len(r.b)) {
		r.fail()
		return nil
	}
	s := r.b[:n]
	r.b = r.b[n:]
	return s
}

// appendString 追加一个 SSH string。
func appendString(b, s []byte) []byte {
	b = binary.BigEndian.AppendUint32(b, uint32(len(s)))
	return append(b, s...)
}

// appendString 追加一个 SSH string（字符串形式）。
func appendGoString(b []byte, s string) []byte {
	b = binary.BigEndian.AppendUint32(b, uint32(len(s)))
	return append(b, s...)
}

// appendU32 追加一个大端 uint32。
func appendU32(b []byte, v uint32) []byte {
	return binary.BigEndian.AppendUint32(b, v)
}

// appendBool 追加一个 SSH boolean。
func appendBool(b []byte, v bool) []byte {
	if v {
		return append(b, 1)
	}
	return append(b, 0)
}

// appendMPInt 以 SSH mpint 形式追加一个大整数（此处用于 X25519 共享密钥）。
// 规则（RFC 4251 §5）：去掉前导零字节；最高位为 1 时补 0x00 前缀；
// 零值编码为空串。
func appendMPInt(b, k []byte) []byte {
	i := 0
	for i < len(k)-1 && k[i] == 0 {
		i++
	}
	k = k[i:]
	if len(k) > 0 && k[0]&0x80 != 0 {
		padded := make([]byte, 0, len(k)+1)
		padded = append(padded, 0)
		padded = append(padded, k...)
		return appendString(b, padded)
	}
	return appendString(b, k)
}
