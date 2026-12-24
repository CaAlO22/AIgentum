package install

import (
	"bytes"
	"testing"
)

func TestShortcutAUMIDRoundTrip(t *testing.T) {
	info := ShortcutInfo{
		TargetPath:       `C:\Users\Test\AppData\Local\Programs\AIgentum\bin\agw.exe`,
		WorkingDirectory: `C:\Users\Test`,
		IconLocation:     `C:\Users\Test\AppData\Local\Programs\AIgentum\aigentum.ico`,
		WindowStyle:      1,
		AppUserModelID:   AppUserModelID,
	}
	base := BuildShortcut(info)
	if got := parseAUMIDFromExtraData(base, mustExtraStart(t, base)); got != "" {
		t.Fatalf("未写入 AUMID 的快捷方式不应解析出 %q", got)
	}
	withID, err := setLnkAUMIDBytes(base, AppUserModelID)
	if err != nil {
		t.Fatalf("写入 AUMID 失败: %v", err)
	}
	if len(withID) <= len(base) {
		t.Fatalf("写入 AUMID 后 .lnk 应变长：before=%d after=%d", len(base), len(withID))
	}
	sc, err := ParseShortcut(withID)
	if err != nil {
		t.Fatalf("解析写入后的快捷方式失败: %v", err)
	}
	if sc.AppUserModelID != AppUserModelID {
		t.Fatalf("AppUserModelID=%q want %q", sc.AppUserModelID, AppUserModelID)
	}
	if sc.TargetPath != info.TargetPath || sc.WorkingDirectory != info.WorkingDirectory || sc.IconLocation != info.IconLocation || sc.WindowStyle != 1 {
		t.Fatalf("写入 AUMID 破坏了其他字段: %+v", sc)
	}

	// 替换已有值：不得重复追加属性，也不得改变其它内容。
	replaced, err := setLnkAUMIDBytes(withID, "Other.App")
	if err != nil {
		t.Fatalf("替换 AUMID 失败: %v", err)
	}
	sc2, err := ParseShortcut(replaced)
	if err != nil {
		t.Fatalf("解析替换后的快捷方式失败: %v", err)
	}
	if sc2.AppUserModelID != "Other.App" {
		t.Fatalf("替换后 AppUserModelID=%q", sc2.AppUserModelID)
	}
	if !bytes.Equal(replaced[:mustExtraStart(t, replaced)], withID[:mustExtraStart(t, withID)]) {
		t.Fatal("写入/替换 AUMID 不应改动 Shell Link 主体（IDList/LinkInfo/StringData）")
	}
	again, err := setLnkAUMIDBytes(replaced, "Other.App")
	if err != nil {
		t.Fatalf("重复写入 AUMID 失败: %v", err)
	}
	if !bytes.Equal(again, replaced) {
		t.Fatal("重复写入相同 AUMID 应保持字节完全不变（幂等）")
	}
}

func mustExtraStart(t *testing.T, b []byte) int {
	t.Helper()
	off, err := lnkExtraDataStart(b)
	if err != nil {
		t.Fatalf("定位 ExtraData 失败: %v", err)
	}
	return off
}
