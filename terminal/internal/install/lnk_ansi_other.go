//go:build !windows

package install

func ansiEncode(s string) []byte {
	return append([]byte(s), 0)
}

func ansiDecode(b []byte) string {
	for len(b) > 0 && b[len(b)-1] == 0 {
		b = b[:len(b)-1]
	}
	return string(b)
}
