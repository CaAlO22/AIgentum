package install

import (
	"bytes"
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"unicode/utf16"
)

// ShortcutInfo describes a Windows .lnk shortcut (pure Go Shell Link binary).
type ShortcutInfo struct {
	TargetPath       string
	Arguments        string
	WorkingDirectory string
	IconLocation     string
	WindowStyle      uint32 // SW_SHOWMINIMIZED = 7 (avoids extra console flash)
	AppUserModelID   string // System.AppUserModel.ID；空表示不写入
}

const (
	lnkFlagHasLinkTargetIDList = 0x00000001
	lnkFlagHasLinkInfo         = 0x00000002
	lnkFlagHasName             = 0x00000004
	lnkFlagHasRelativePath     = 0x00000008
	lnkFlagHasWorkingDir       = 0x00000010
	lnkFlagHasArguments        = 0x00000020
	lnkFlagHasIconLocation     = 0x00000040
	lnkFlagIsUnicode           = 0x00000080
)

func encodeUTF16NoNull(s string) []byte {
	u := utf16.Encode([]rune(s))
	b := make([]byte, len(u)*2)
	for i, v := range u {
		binary.LittleEndian.PutUint16(b[i*2:], v)
	}
	return b
}

func decodeUTF16(b []byte) string {
	if len(b)%2 != 0 {
		b = b[:len(b)-1]
	}
	u := make([]uint16, len(b)/2)
	for i := range u {
		u[i] = binary.LittleEndian.Uint16(b[i*2:])
	}
	// trim at first NUL
	for i, v := range u {
		if v == 0 {
			u = u[:i]
			break
		}
	}
	return string(utf16.Decode(u))
}

func putStringData(buf *bytes.Buffer, s string) {
	b := encodeUTF16NoNull(s)
	_ = binary.Write(buf, binary.LittleEndian, uint16(len(b)/2))
	buf.Write(b)
}

// BuildShortcut serializes a Windows Shell Link (.lnk) file in memory.
func BuildShortcut(info ShortcutInfo) []byte {
	if info.WindowStyle == 0 {
		info.WindowStyle = 7
	}
	relativePath := `.\` + filepath.Base(info.TargetPath)
	flags := uint32(lnkFlagHasLinkInfo | lnkFlagHasRelativePath | lnkFlagIsUnicode)
	if info.WorkingDirectory != "" {
		flags |= lnkFlagHasWorkingDir
	}
	if info.Arguments != "" {
		flags |= lnkFlagHasArguments
	}
	if info.IconLocation != "" {
		flags |= lnkFlagHasIconLocation
	}

	// LinkInfo with header size 0x1C (28), matching Windows Explorer output.
	volID := make([]byte, 17)
	binary.LittleEndian.PutUint32(volID[0:4], 17)   // VolumeIDSize
	binary.LittleEndian.PutUint32(volID[4:8], 3)    // DRIVE_FIXED
	binary.LittleEndian.PutUint32(volID[8:12], 0)   // DriveSerialNumber
	binary.LittleEndian.PutUint32(volID[12:16], 16) // VolumeLabelOffset
	volID[16] = 0

	localBaseANSIBytes := ansiEncode(info.TargetPath)
	commonSuffixANSIBytes := ansiEncode(filepath.Base(info.TargetPath))

	const hdrSize = 28
	volOff := hdrSize
	lbpOff := volOff + len(volID)
	cpsOff := lbpOff + len(localBaseANSIBytes)

	liSize := cpsOff + len(commonSuffixANSIBytes)
	li := make([]byte, hdrSize)
	binary.LittleEndian.PutUint32(li[0:4], uint32(liSize))   // LinkInfoSize
	binary.LittleEndian.PutUint32(li[4:8], uint32(hdrSize))  // LinkInfoHeaderSize
	binary.LittleEndian.PutUint32(li[8:12], 0x1)             // VolumeIDAndLocalBasePath
	binary.LittleEndian.PutUint32(li[12:16], uint32(volOff)) // VolumeIDOffset
	binary.LittleEndian.PutUint32(li[16:20], uint32(lbpOff)) // LocalBasePathOffset
	binary.LittleEndian.PutUint32(li[20:24], 0)              // CommonNetworkRelativeLinkOffset
	binary.LittleEndian.PutUint32(li[24:28], uint32(cpsOff)) // CommonPathSuffixOffset
	li = append(li, volID...)
	li = append(li, localBaseANSIBytes...)
	li = append(li, commonSuffixANSIBytes...)

	var sd bytes.Buffer
	// StringData order: NAME, RELATIVE_PATH, WORKING_DIR, COMMAND_LINE_ARGUMENTS, ICON_LOCATION.
	putStringData(&sd, relativePath)
	if info.WorkingDirectory != "" {
		putStringData(&sd, info.WorkingDirectory)
	}
	if info.Arguments != "" {
		putStringData(&sd, info.Arguments)
	}
	if info.IconLocation != "" {
		putStringData(&sd, info.IconLocation)
	}

	var buf bytes.Buffer
	hdr := make([]byte, 76)
	binary.LittleEndian.PutUint32(hdr[0:4], 76)
	copy(hdr[4:20], []byte{0x01, 0x14, 0x02, 0x00, 0x00, 0x00, 0x00, 0x00, 0xC0, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x46})
	binary.LittleEndian.PutUint32(hdr[20:24], flags)
	binary.LittleEndian.PutUint32(hdr[24:28], 0x20) // FILE_ATTRIBUTE_ARCHIVE
	binary.LittleEndian.PutUint32(hdr[52:56], 0)    // FileSize
	binary.LittleEndian.PutUint32(hdr[56:60], 0)    // IconIndex
	binary.LittleEndian.PutUint32(hdr[60:64], info.WindowStyle)
	buf.Write(hdr)
	buf.Write(li)
	buf.Write(sd.Bytes())
	_ = binary.Write(&buf, binary.LittleEndian, uint32(0)) // TerminalBlock
	return buf.Bytes()
}

// WriteShortcut writes a pure-Go .lnk file to path.
func WriteShortcut(path string, info ShortcutInfo) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	data := BuildShortcut(info)
	if info.AppUserModelID != "" {
		var err error
		data, err = setLnkAUMIDBytes(data, info.AppUserModelID)
		if err != nil {
			return err
		}
	}
	return writeFileAtomic(path, data, 0o644)
}

// ReadShortcut parses a .lnk file (pure Go, works for any valid Shell Link).
func ReadShortcut(path string) (*ShortcutInfo, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return ParseShortcut(b)
}

// ParseShortcut parses Shell Link bytes.
func ParseShortcut(b []byte) (*ShortcutInfo, error) {
	if len(b) < 76 || binary.LittleEndian.Uint32(b[0:4]) != 76 {
		return nil, errors.New("不是有效的 .lnk 文件（头部长度无效）")
	}
	flags := binary.LittleEndian.Uint32(b[20:24])
	info := &ShortcutInfo{WindowStyle: binary.LittleEndian.Uint32(b[60:64])}
	pos := 76

	if flags&lnkFlagHasLinkTargetIDList != 0 {
		if pos+2 > len(b) {
			return nil, errors.New(".lnk IDList 越界")
		}
		sz := int(binary.LittleEndian.Uint16(b[pos : pos+2]))
		pos += 2 + sz
	}

	if flags&lnkFlagHasLinkInfo != 0 {
		if pos+28 > len(b) {
			return nil, errors.New(".lnk LinkInfo 越界")
		}
		liSize := int(binary.LittleEndian.Uint32(b[pos : pos+4]))
		hdrSize := int(binary.LittleEndian.Uint32(b[pos+4 : pos+8]))
		if pos+liSize > len(b) || liSize < 28 {
			return nil, errors.New(".lnk LinkInfoSize 无效")
		}
		liEnd := pos + liSize
		lbpOff := int(binary.LittleEndian.Uint32(b[pos+16 : pos+20]))
		if hdrSize >= 0x24 && pos+32 <= liEnd {
			lbpUOff := int(binary.LittleEndian.Uint32(b[pos+28 : pos+32]))
			start := pos + lbpUOff
			if lbpUOff > 0 && start < liEnd {
				end := start
				for end+2 <= liEnd && !(b[end] == 0 && b[end+1] == 0) {
					end += 2
				}
				info.TargetPath = decodeUTF16(b[start:end])
			}
		}
		if info.TargetPath == "" && lbpOff > 0 && pos+lbpOff < liEnd {
			start := pos + lbpOff
			end := start
			for end < liEnd && b[end] != 0 {
				end++
			}
			info.TargetPath = ansiDecode(b[start:end])
		}
		pos += liSize
	}

	readStringData := func() (string, error) {
		if pos+2 > len(b) {
			return "", errors.New(".lnk StringData 越界")
		}
		count := int(binary.LittleEndian.Uint16(b[pos : pos+2]))
		pos += 2
		byteLen := count * 2
		if flags&lnkFlagIsUnicode == 0 {
			byteLen = count
		}
		if pos+byteLen > len(b) {
			return "", errors.New(".lnk StringData 长度越界")
		}
		var s string
		if flags&lnkFlagIsUnicode != 0 {
			s = decodeUTF16(b[pos : pos+byteLen])
		} else {
			s = string(b[pos : pos+byteLen])
		}
		pos += byteLen
		return s, nil
	}

	if flags&lnkFlagHasName != 0 {
		if _, err := readStringData(); err != nil {
			return nil, err
		}
	}
	if flags&lnkFlagHasRelativePath != 0 {
		if _, err := readStringData(); err != nil {
			return nil, err
		}
	}
	if flags&lnkFlagHasWorkingDir != 0 {
		s, err := readStringData()
		if err != nil {
			return nil, err
		}
		info.WorkingDirectory = s
	}
	if flags&lnkFlagHasArguments != 0 {
		s, err := readStringData()
		if err != nil {
			return nil, err
		}
		info.Arguments = s
	}
	if flags&lnkFlagHasIconLocation != 0 {
		s, err := readStringData()
		if err != nil {
			return nil, err
		}
		info.IconLocation = s
	}
	info.AppUserModelID = parseAUMIDFromExtraData(b, pos)
	return info, nil
}
