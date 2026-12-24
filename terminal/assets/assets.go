package assets

import (
	"crypto/sha256"
	"embed"
	"encoding/hex"
)

//go:embed all:lua all:shell all:zdot
var FS embed.FS

func ContentHash() string {
	h := sha256.New()
	for _, dir := range []string{"lua", "shell", "zdot"} {
		entries, err := FS.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, e := range entries {
			b, err := FS.ReadFile(dir + "/" + e.Name())
			if err == nil {
				h.Write([]byte(e.Name()))
				h.Write(b)
			}
		}
	}
	return hex.EncodeToString(h.Sum(nil))[:16]
}
