package main

import "testing"

func TestHasWaitArg(t *testing.T) {
	if hasWaitArg(nil) || hasWaitArg([]string{"doctor"}) || hasWaitArg([]string{"--uninstall"}) {
		t.Fatal("unexpected wait match")
	}
	for _, args := range [][]string{{"--wait"}, {"x", "-wait"}, {"--wait=true"}} {
		if !hasWaitArg(args) {
			t.Fatalf("expected wait for %v", args)
		}
	}
}

func TestRunMissingSiblingAgFails(t *testing.T) {
	// go test binary lives in its own temp dir with no sibling ag binary.
	if rc := run([]string{"--help"}); rc == 0 {
		t.Fatal("expected non-zero exit when sibling ag is missing")
	}
}
