package sshserver

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ed25519"
	"testing"
	"time"
)

// shouldRekey 的阈值判定：首次交换完成前不应触发，
// 数据量或时间达到阈值后触发，记账重置后不再触发。
func TestShouldRekeyThresholds(t *testing.T) {
	tr := newTransport(nil)
	if tr.shouldRekey() {
		t.Fatal("must not rekey before the first exchange completes")
	}

	// 造一个非 nil 的 cipher 表示"已完成首次交换"
	block, err := aes.NewCipher(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	tr.in.cipher = cipher.NewCTR(block, make([]byte, 16))

	if tr.shouldRekey() {
		t.Fatal("freshly keyed transport should not rekey")
	}

	// 数据量维度
	oldBytes := rekeyAfterBytes
	rekeyAfterBytes = 1000
	t.Cleanup(func() { rekeyAfterBytes = oldBytes })

	tr.inBytes = 999
	if tr.shouldRekey() {
		t.Fatal("below threshold")
	}
	tr.inBytes = 1000
	if !tr.shouldRekey() {
		t.Fatal("at/above threshold must trigger")
	}

	// 记账重置后应回到未触发状态
	rekeyAfterBytes = oldBytes
	tr.noteKexDone()
	if tr.inBytes != 0 {
		t.Fatalf("noteKexDone should reset inBytes, got %d", tr.inBytes)
	}
	if tr.shouldRekey() {
		t.Fatal("rekey accounting was not reset")
	}

	// 时间维度
	oldTime := rekeyAfterTime
	rekeyAfterTime = time.Hour
	t.Cleanup(func() { rekeyAfterTime = oldTime })
	tr.lastKex = time.Now().Add(-2 * time.Hour)
	if !tr.shouldRekey() {
		t.Fatal("elapsed time past the threshold must trigger")
	}
}

// 服务端在收发数据量达到阈值后主动发起重协商，且重协商之后会话仍然可用。
//
// handler 只读取、不回写：把服务端的写入量控制在 kex 包大小内，
// 使阈值只触发一次重协商，测试流程可预期。
func TestServerInitiatedRekey(t *testing.T) {
	const trigger = 4096
	oldBytes := rekeyAfterBytes
	rekeyAfterBytes = trigger
	t.Cleanup(func() { rekeyAfterBytes = oldBytes })

	hostKey := testHostKey(t)
	nc := startServer(t, &Config{
		Password: "secret",
		HostKey:  hostKey,
		Handler: func(ch *Channel) {
			for {
				if _, err := ch.NextByte(5 * time.Second); err != nil {
					return
				}
			}
		},
	})
	defer nc.Close()

	c := newTestClient(t, nc)
	c.exchangeVersion()
	c.kex(hostKey.Public().(ed25519.PublicKey), true)
	c.authPassword("tester", "secret")
	c.expectPacket(msgUserauthSuccess)

	serverChan, _ := c.openChannel(2 << 20)

	// 发送超过阈值的数据，触发服务端主动重协商
	c.sendChannelData(serverChan, bytes.Repeat([]byte("A"), trigger*2))
	// 给服务端时间先发出自己的 KEXINIT（覆盖服务端主动发起的分支）
	time.Sleep(200 * time.Millisecond)

	// 客户端完成一次新的密钥交换
	c.kex(hostKey.Public().(ed25519.PublicKey), true)

	// 重协商之后会话必须仍然可用：数据能继续送达服务端
	c.sendChannelData(serverChan, []byte("still alive"))
	time.Sleep(100 * time.Millisecond)
	c.closeChannel(serverChan)
}
