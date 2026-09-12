package browser

import (
	"strings"
	"testing"
)

func TestSwitchProfileValidation(t *testing.T) {
	m := NewManager(Options{Headless: true})

	// 未配置 user_data_dir 时禁止切 user
	if err := m.SwitchProfile(ProfileUser); err == nil || !strings.Contains(err.Error(), "user_data_dir") {
		t.Fatalf("want user_data_dir requirement error, got %v", err)
	}
	// 未知 profile
	if err := m.SwitchProfile("bogus"); err == nil {
		t.Fatal("expected error for unknown profile")
	}
	// 空串回退 temp，幂等
	if err := m.SwitchProfile(""); err != nil {
		t.Fatal(err)
	}
	if m.profile != ProfileTemp {
		t.Fatalf("profile = %q, want temp", m.profile)
	}

	// 配置后切换 user：目标 profile 生效
	m2 := NewManager(Options{Headless: true, UserDataDir: t.TempDir()})
	if err := m2.SwitchProfile(ProfileUser); err != nil {
		t.Fatal(err)
	}
	if m2.profile != ProfileUser {
		t.Fatalf("profile = %q, want user", m2.profile)
	}
	// 切回 temp
	if err := m2.SwitchProfile(ProfileTemp); err != nil {
		t.Fatal(err)
	}
	if m2.profile != ProfileTemp {
		t.Fatalf("profile = %q, want temp", m2.profile)
	}
}
