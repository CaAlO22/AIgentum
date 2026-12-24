package host

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

func TestPruneStaleInstances(t *testing.T) {
	parent := t.TempDir()
	now := time.Now()
	old := now.Add(-48 * time.Hour).Add(-time.Minute)

	mkInst := func(name string, mod time.Time, bridgeFileTime *time.Time) string {
		d := filepath.Join(parent, name)
		if err := os.MkdirAll(filepath.Join(d, "bridge"), 0700); err != nil {
			t.Fatal(err)
		}
		if bridgeFileTime != nil {
			f := filepath.Join(d, "bridge", "last_sess.json")
			if err := os.WriteFile(f, []byte("{}"), 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.Chtimes(f, *bridgeFileTime, *bridgeFileTime); err != nil {
				t.Fatal(err)
			}
		}
		for _, sub := range []string{"bridge", ""} {
			p := filepath.Join(d, sub)
			if err := os.Chtimes(p, mod, mod); err != nil {
				t.Fatal(err)
			}
		}
		return d
	}

	staleDir := mkInst("instold", old, nil)
	keepDir := mkInst("instkeep", old, nil)
	freshDir := mkInst("instfresh", now, nil)
	// Old directory mtime but recently written bridge record: still active.
	bridgeFresh := now.Add(-time.Minute)
	busyDir := mkInst("instbusy", old, &bridgeFresh)
	otherDir := filepath.Join(parent, "other")
	if err := os.MkdirAll(otherDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(otherDir, old, old); err != nil {
		t.Fatal(err)
	}

	pruneStaleInstances(parent, keepDir)

	for _, gone := range []string{staleDir} {
		if _, err := os.Stat(gone); !os.IsNotExist(err) {
			t.Fatalf("stale instance should be removed: %s (%v)", gone, err)
		}
	}
	for _, kept := range []string{keepDir, freshDir, busyDir, otherDir} {
		if _, err := os.Stat(kept); err != nil {
			t.Fatalf("directory should be kept: %s (%v)", kept, err)
		}
	}
}

func TestSameDirPathAndDirActiveAfterMissing(t *testing.T) {
	if runtime.GOOS == "windows" {
		if !sameDirPath(`C:\Foo\Bar\`, `c:\foo\bar`) {
			t.Fatal("windows paths should compare case-insensitively after Clean")
		}
	} else if sameDirPath("/Foo/Bar", "/foo/bar") {
		t.Fatal("unix paths should be case-sensitive")
	}
	// Missing directory conservatively counts as active so callers never delete it.
	if !dirActiveAfter(filepath.Join(t.TempDir(), "missing"), time.Now().Add(-time.Hour)) {
		t.Fatal("missing directory must be treated as active (never removed)")
	}
}
