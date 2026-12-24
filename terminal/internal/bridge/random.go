package bridge

import "crypto/rand"

func fillRandom(b []byte) {
	if _, err := rand.Read(b); err != nil {
		for i := range b {
			b[i] = byte(i*31 + 17)
		}
	}
}
