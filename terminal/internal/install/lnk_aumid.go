package install

import (
	"bytes"
	"encoding/binary"
	"errors"
	"os"
	"unicode/utf16"
)

// Windows 任务栏分组、固定和通知使用 AppUserModelID（AUMID）识别应用。
// 随包 wezterm-gui.exe 已改为设置 AIgentum.Terminal，这里同步写入开始菜单
// 快捷方式的 System.AppUserModel.ID，保证固定项与运行窗口归为同一个应用，
// 不与用户另装的 WezTerm（org.wezfurlong.wezterm）混在一起。
const (
	lnkBlockSignaturePropertyStore = 0xA0000009
	pkeyAppUserModelID             = 5
	vtLPWStr                       = 0x001F
)

// FMTID {9F4C2855-9F79-4B39-A8D0-E1D42DE1D5F3} 的字节序（对应 System.AppUserModel.*）。
var fmtidAppUserModel = []byte{
	0x55, 0x28, 0x4c, 0x9f, 0x79, 0x9f, 0x39, 0x4b,
	0xa8, 0xd0, 0xe1, 0xd4, 0x2d, 0xe1, 0xd5, 0xf3,
}

// lnkExtraDataStart 返回 Shell Link 中 ExtraData 块序列的起始偏移。
func lnkExtraDataStart(b []byte) (int, error) {
	if len(b) < 76 || binary.LittleEndian.Uint32(b[0:4]) != 76 {
		return 0, errors.New("不是有效的 .lnk 文件（头部长度无效）")
	}
	flags := binary.LittleEndian.Uint32(b[20:24])
	pos := 76
	if flags&lnkFlagHasLinkTargetIDList != 0 {
		if pos+2 > len(b) {
			return 0, errors.New(".lnk IDList 越界")
		}
		sz := int(binary.LittleEndian.Uint16(b[pos : pos+2]))
		pos += 2 + sz
	}
	if flags&lnkFlagHasLinkInfo != 0 {
		if pos+4 > len(b) {
			return 0, errors.New(".lnk LinkInfo 越界")
		}
		sz := int(binary.LittleEndian.Uint32(b[pos : pos+4]))
		if sz < 28 {
			return 0, errors.New(".lnk LinkInfo 长度无效")
		}
		pos += sz
	}
	unicodeStrings := flags&lnkFlagIsUnicode != 0
	skipString := func() error {
		if pos+2 > len(b) {
			return errors.New(".lnk StringData 越界")
		}
		count := int(binary.LittleEndian.Uint16(b[pos : pos+2]))
		byteLen := count
		if unicodeStrings {
			byteLen = count * 2
		}
		pos += 2 + byteLen
		if pos > len(b) {
			return errors.New(".lnk StringData 长度越界")
		}
		return nil
	}
	for _, bit := range []uint32{
		lnkFlagHasName,
		lnkFlagHasRelativePath,
		lnkFlagHasWorkingDir,
		lnkFlagHasArguments,
		lnkFlagHasIconLocation,
	} {
		if flags&bit != 0 {
			if err := skipString(); err != nil {
				return 0, err
			}
		}
	}
	return pos, nil
}

// encodeAUMIDPropertyValue 按 MS-PROPSTORE 的 Serialized Property Value 结构
// 编码 PKEY_AppUserModel_ID（VT_LPWSTR）。
func encodeAUMIDPropertyValue(aumid string) []byte {
	u := utf16.Encode([]rune(aumid))
	byteLen := (len(u) + 1) * 2
	size := 17 + byteLen
	buf := make([]byte, 0, size)
	var tmp [4]byte
	binary.LittleEndian.PutUint32(tmp[:], uint32(size))
	buf = append(buf, tmp[:]...)
	binary.LittleEndian.PutUint32(tmp[:], pkeyAppUserModelID)
	buf = append(buf, tmp[:]...)
	buf = append(buf, 0)                // Reserved
	buf = append(buf, vtLPWStr&0xff, 0) // VT_LPWSTR
	buf = append(buf, 0, 0)             // padding
	binary.LittleEndian.PutUint32(tmp[:], uint32(len(u)+1))
	buf = append(buf, tmp[:]...)
	for _, v := range u {
		binary.LittleEndian.PutUint16(tmp[:2], v)
		buf = append(buf, tmp[:2]...)
	}
	buf = append(buf, 0, 0)
	return buf
}

func buildAUMIDStorage(aumid string) []byte {
	header := make([]byte, 24)
	binary.LittleEndian.PutUint32(header[4:8], 0x53505331) // "1SPS"
	copy(header[8:24], fmtidAppUserModel)
	var body bytes.Buffer
	body.Write(header)
	body.Write(encodeAUMIDPropertyValue(aumid))
	body.Write([]byte{0, 0, 0, 0})
	out := body.Bytes()
	binary.LittleEndian.PutUint32(out[0:4], uint32(len(out)))
	return out
}

// rewriteAUMIDStorage 保留存储内其它属性，只替换 Id=5 的 AppUserModelID。
func rewriteAUMIDStorage(storage []byte, aumid string) ([]byte, error) {
	if len(storage) < 28 {
		return nil, errors.New("快捷方式属性存储过短")
	}
	pos := 24
	var props bytes.Buffer
	for {
		if pos+4 > len(storage) {
			return nil, errors.New("快捷方式属性存储缺少终止块")
		}
		vsz := int(binary.LittleEndian.Uint32(storage[pos : pos+4]))
		if vsz == 0 {
			break
		}
		if vsz < 13 || pos+vsz > len(storage) {
			return nil, errors.New("快捷方式属性值长度无效")
		}
		id := binary.LittleEndian.Uint32(storage[pos+4 : pos+8])
		if id != pkeyAppUserModelID {
			props.Write(storage[pos : pos+vsz])
		}
		pos += vsz
	}
	props.Write(encodeAUMIDPropertyValue(aumid))
	var out bytes.Buffer
	out.Write(storage[:24])
	out.Write(props.Bytes())
	out.Write([]byte{0, 0, 0, 0})
	b := out.Bytes()
	binary.LittleEndian.PutUint32(b[0:4], uint32(len(b)))
	return b, nil
}

// updatePropertyStorePayload 改写 PropertyStoreDataBlock 的存储序列。
func updatePropertyStorePayload(payload []byte, aumid string) ([]byte, error) {
	var out bytes.Buffer
	pos := 0
	found := false
	for pos+4 <= len(payload) {
		sz := int(binary.LittleEndian.Uint32(payload[pos : pos+4]))
		if sz == 0 {
			break
		}
		if sz < 24 || pos+sz > len(payload) {
			return nil, errors.New("快捷方式属性存储块长度无效")
		}
		raw := payload[pos : pos+sz]
		pos += sz
		if bytes.Equal(raw[8:24], fmtidAppUserModel) {
			rewritten, err := rewriteAUMIDStorage(raw, aumid)
			if err != nil {
				return nil, err
			}
			raw = rewritten
			found = true
		}
		out.Write(raw)
	}
	if !found {
		out.Write(buildAUMIDStorage(aumid))
	}
	out.Write([]byte{0, 0, 0, 0})
	return out.Bytes(), nil
}

func buildPropertyStoreBlock(payload []byte) []byte {
	b := make([]byte, 8+len(payload))
	binary.LittleEndian.PutUint32(b[0:4], uint32(len(b)))
	binary.LittleEndian.PutUint32(b[4:8], lnkBlockSignaturePropertyStore)
	copy(b[8:], payload)
	return b
}

// setLnkAUMIDBytes 在 .lnk 字节中写入或替换 AppUserModelID，其余内容原样保留。
func setLnkAUMIDBytes(b []byte, aumid string) ([]byte, error) {
	extraStart, err := lnkExtraDataStart(b)
	if err != nil {
		return nil, err
	}
	pos := extraStart
	blockStart, blockEnd := -1, -1
	termPos := -1
	for pos+4 <= len(b) {
		sz := int(binary.LittleEndian.Uint32(b[pos : pos+4]))
		if sz == 0 {
			termPos = pos
			break
		}
		if sz < 8 || pos+sz > len(b) {
			return nil, errors.New(".lnk ExtraData 块长度无效")
		}
		if blockStart < 0 && binary.LittleEndian.Uint32(b[pos+4:pos+8]) == lnkBlockSignaturePropertyStore {
			blockStart, blockEnd = pos, pos+sz
		}
		pos += sz
	}
	var out bytes.Buffer
	if blockStart >= 0 {
		payload, err := updatePropertyStorePayload(b[blockStart+8:blockEnd], aumid)
		if err != nil {
			return nil, err
		}
		newBlock := buildPropertyStoreBlock(payload)
		out.Write(b[:blockStart])
		out.Write(newBlock)
		out.Write(b[blockEnd:])
		return out.Bytes(), nil
	}
	var payload bytes.Buffer
	payload.Write(buildAUMIDStorage(aumid))
	payload.Write([]byte{0, 0, 0, 0})
	newBlock := buildPropertyStoreBlock(payload.Bytes())
	if termPos < 0 {
		termPos = len(b)
		out.Write(b[:termPos])
		out.Write(newBlock)
		out.Write([]byte{0, 0, 0, 0})
		return out.Bytes(), nil
	}
	out.Write(b[:termPos])
	out.Write(newBlock)
	out.Write(b[termPos:])
	return out.Bytes(), nil
}

// SetShortcutAppUserModelID 给已存在的 .lnk 文件写入 System.AppUserModel.ID。
func SetShortcutAppUserModelID(path, aumid string) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	out, err := setLnkAUMIDBytes(b, aumid)
	if err != nil {
		return err
	}
	return writeFileAtomic(path, out, 0o644)
}

// parseAUMIDFromExtraData 从 ExtraData 的 PropertyStoreDataBlock 读取
// System.AppUserModel.ID；找不到或格式不合法时返回空串。
func parseAUMIDFromExtraData(b []byte, start int) string {
	pos := start
	for pos+8 <= len(b) {
		sz := int(binary.LittleEndian.Uint32(b[pos : pos+4]))
		if sz == 0 {
			return ""
		}
		if sz < 8 || pos+sz > len(b) {
			return ""
		}
		if binary.LittleEndian.Uint32(b[pos+4:pos+8]) != lnkBlockSignaturePropertyStore {
			pos += sz
			continue
		}
		payload := b[pos+8 : pos+sz]
		sp := 0
		for sp+24 <= len(payload) {
			stSize := int(binary.LittleEndian.Uint32(payload[sp : sp+4]))
			if stSize == 0 {
				return ""
			}
			if stSize < 28 || sp+stSize > len(payload) {
				return ""
			}
			storage := payload[sp : sp+stSize]
			sp += stSize
			if !bytes.Equal(storage[8:24], fmtidAppUserModel) {
				continue
			}
			p := 24
			for p+4 <= len(storage) {
				vsz := int(binary.LittleEndian.Uint32(storage[p : p+4]))
				if vsz == 0 {
					break
				}
				if vsz < 13 || p+vsz > len(storage) {
					return ""
				}
				if binary.LittleEndian.Uint32(storage[p+4:p+8]) == pkeyAppUserModelID {
					if vsz < 17 || binary.LittleEndian.Uint16(storage[p+9:p+11]) != vtLPWStr {
						return ""
					}
					chars := int(binary.LittleEndian.Uint32(storage[p+13 : p+17]))
					if chars < 1 {
						return ""
					}
					byteLen := (chars - 1) * 2
					if p+17+byteLen > p+vsz {
						return ""
					}
					return decodeUTF16(storage[p+17 : p+17+byteLen])
				}
				p += vsz
			}
			return ""
		}
		return ""
	}
	return ""
}
