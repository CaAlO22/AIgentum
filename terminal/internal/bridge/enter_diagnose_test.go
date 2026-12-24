package bridge

import "testing"

func TestEnterDiagnoseWithEmptyBodySubmitsOnce(t *testing.T) {

	s := NewInputState("？")
	s.Mode = "diagnose"
	s.Buffer = "？"
	if !s.Enter(nil) || !s.Submitted {
		t.Fatalf("bare diagnose Enter must submit diagnosis, got %+v", s)
	}
	if s.Enter(nil) {
		t.Fatal("second Enter must not submit twice")
	}

	p := &InputState{Mode: "pending", PendingMode: "diagnose", PendingPaste: true, Buffer: "？"}
	if !p.Enter(nil) || !p.Submitted {
		t.Fatalf("pending diagnose paste Enter must submit, got %+v", p)
	}

	ask := &InputState{Mode: "ask"}
	if ask.Enter(nil) || ask.Mode != "shell" {
		t.Fatalf("blank ask Enter must still return to shell without submit: %+v", ask)
	}
}
