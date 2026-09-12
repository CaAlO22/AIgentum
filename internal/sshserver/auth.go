// auth.go：SSH 用户认证（RFC 4252）。支持 password 与 publickey
// （仅 ssh-ed25519，密钥来自 authorized_keys 文件）。
// 密码比较使用常量时间；失败响应带固定延迟以拖慢暴力尝试。
package sshserver

import (
	"crypto/ed25519"
	"crypto/subtle"
	"fmt"
	"time"
)

// 认证参数。
const (
	maxAuthTries  = 6                      // 超过则断连（对齐 OpenSSH MaxAuthTries）
	authFailDelay = 500 * time.Millisecond // 密码失败延迟
)

// handleUserauth 处理一条 USERAUTH_REQUEST。
func (c *conn) handleUserauth(payload []byte) error {
	r := newPktReader(payload)
	r.u8() // msg type
	user := string(r.str())
	service := string(r.str())
	method := string(r.str())
	if !r.ok() {
		return errMalformed
	}
	if service != "ssh-connection" {
		return c.userauthFailure()
	}

	switch method {
	case "none":
		return c.userauthFailure()

	case "password":
		change := r.boolv()
		password := string(r.str())
		if !r.ok() || change {
			return c.userauthFailure()
		}
		if c.cfg.Password != "" &&
			subtle.ConstantTimeCompare([]byte(password), []byte(c.cfg.Password)) == 1 {
			c.user = user
			return c.userauthSuccess()
		}
		return c.authFailBump()

	case "publickey":
		// RFC 4252 §7：boolean has_signature 在 algo/blob 之前；
		// 签名请求（hasSig=TRUE）时 blob 之后紧跟 string 签名。
		hasSig := r.boolv()
		algo := string(r.str())
		blob := r.str()
		if !r.ok() || algo != "ssh-ed25519" {
			return c.userauthFailure()
		}
		pub, ok := parseEd25519Blob(blob)
		if !ok || !c.keyAuthorized(pub) {
			return c.userauthFailure()
		}
		if !hasSig {
			// 探测请求：密钥在白名单内，回 PK_OK，等待带签名重试
			reply := []byte{msgUserauthPkOk}
			reply = appendGoString(reply, algo)
			reply = appendString(reply, blob)
			return c.tr.writePacket(reply)
		}
		sigBlob := r.str()
		if !r.ok() || !verifyUserSig(c.sessionID, user, service, algo, blob, sigBlob, pub) {
			return c.userauthFailure()
		}
		c.user = user
		return c.userauthSuccess()

	default:
		return c.userauthFailure()
	}
}

// keyAuthorized 判断公钥是否在 authorized_keys 白名单中。
func (c *conn) keyAuthorized(pub ed25519.PublicKey) bool {
	for _, k := range c.cfg.AuthorizedKeys {
		if k.Equal(pub) {
			return true
		}
	}
	return false
}

// authMethods 返回当前可用的认证方法列表。
func (c *conn) authMethods() string {
	methods := ""
	if len(c.cfg.AuthorizedKeys) > 0 {
		methods = "publickey"
	}
	if c.cfg.Password != "" {
		if methods != "" {
			methods += ","
		}
		methods += "password"
	}
	if methods == "" {
		methods = "none" // 无可用方法：让客户端死心
	}
	return methods
}

// userauthFailure 回一条认证失败。
func (c *conn) userauthFailure() error {
	reply := []byte{msgUserauthFailure}
	reply = appendGoString(reply, c.authMethods())
	reply = appendBool(reply, false)
	return c.tr.writePacket(reply)
}

// authFailBump 认证失败计数 + 延迟；超限断连。
func (c *conn) authFailBump() error {
	c.authTries++
	if c.authTries >= maxAuthTries {
		c.sendDisconnect(discNoMoreAuthMethods, discTooManyAuthFailuresText)
		return fmt.Errorf("sshserver: too many authentication failures")
	}
	time.Sleep(authFailDelay)
	return c.userauthFailure()
}

// userauthSuccess 回认证成功。
func (c *conn) userauthSuccess() error {
	c.authed = true
	if c.cfg.Log != nil {
		c.cfg.Log.Printf("conn %s: user %q authenticated", c.remoteAddr, c.user)
	}
	_ = c.nc.SetDeadline(time.Time{})
	return c.tr.writePacket([]byte{msgUserauthSuccess})
}

// verifyUserSig 校验 publickey 认证签名（RFC 4252 §7）。
// 签名数据 = string(sessionID) || USERAUTH_REQUEST(user, service,
// "publickey", TRUE, algo, blob)；签名 blob = string 算法 + string 签名。
func verifyUserSig(sessionID []byte, user, service, algo string, blob, sigBlob []byte, pub ed25519.PublicKey) bool {
	r := newPktReader(sigBlob)
	sigAlgo := string(r.str())
	sig := r.str()
	if !r.ok() || sigAlgo != "ssh-ed25519" || len(sig) != ed25519.SignatureSize {
		return false
	}
	data := appendString(nil, sessionID)
	data = append(data, msgUserauthRequest)
	data = appendGoString(data, user)
	data = appendGoString(data, service)
	data = appendGoString(data, "publickey")
	data = appendBool(data, true)
	data = appendGoString(data, algo)
	data = appendString(data, blob)
	return ed25519.Verify(pub, data, sig)
}
