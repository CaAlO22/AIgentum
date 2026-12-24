package bridge

import (
	"io"
	"os"
	"path/filepath"
	"testing"
)

func copyFixtureSkills(t *testing.T, dst string) {
	t.Helper()
	src := filepath.Join("..", "..", "..", "docs", "terminal", "examples", "skills")
	for _, name := range []string{"brief-output", "log-digest"} {
		mustCopyDir(t, filepath.Join(src, name), filepath.Join(dst, name))
	}
}

func mustCopyDir(t *testing.T, src, dst string) {
	t.Helper()
	if err := os.MkdirAll(dst, 0755); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(src)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		s := filepath.Join(src, e.Name())
		d := filepath.Join(dst, e.Name())
		if e.IsDir() {
			mustCopyDir(t, s, d)
		} else {
			in, err := os.Open(s)
			if err != nil {
				t.Fatal(err)
			}
			out, err := os.Create(d)
			if err != nil {
				in.Close()
				t.Fatal(err)
			}
			_, err = io.Copy(out, in)
			in.Close()
			out.Close()
			if err != nil {
				t.Fatal(err)
			}
		}
	}
}
