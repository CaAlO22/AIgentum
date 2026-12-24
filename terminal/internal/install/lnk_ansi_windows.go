//go:build windows

package install

import (
	"syscall"
	"unicode/utf16"
	"unsafe"
)

var (
	kernel32DLL             = syscall.NewLazyDLL("kernel32.dll")
	procWideCharToMultiByte = kernel32DLL.NewProc("WideCharToMultiByte")
)

// ansiEncode converts s to the system ANSI codepage (CP_ACP) used by LinkInfo.
func ansiEncode(s string) []byte {
	u := utf16.Encode([]rune(s + "\x00"))
	cpACP := uint32(0) // CP_ACP
	WC_NO_BEST_FIT_CHARS := uint32(0x00000400)
	flags := WC_NO_BEST_FIT_CHARS
	ret, _, _ := procWideCharToMultiByte.Call(
		uintptr(cpACP),
		uintptr(flags),
		uintptr(unsafe.Pointer(&u[0])),
		uintptr(int32(len(u)-1)),
		0,
		0,
		0,
		0,
	)
	if ret == 0 {
		// Retry without best-fit flags for older codepages.
		ret, _, _ = procWideCharToMultiByte.Call(
			uintptr(cpACP),
			0,
			uintptr(unsafe.Pointer(&u[0])),
			uintptr(int32(len(u)-1)),
			0,
			0,
			0,
			0,
		)
	}
	if ret == 0 {
		return append([]byte(s), 0)
	}
	buf := make([]byte, ret)
	ret2, _, _ := procWideCharToMultiByte.Call(
		uintptr(cpACP),
		uintptr(flags),
		uintptr(unsafe.Pointer(&u[0])),
		uintptr(int32(len(u)-1)),
		uintptr(unsafe.Pointer(&buf[0])),
		uintptr(ret),
		0,
		0,
	)
	if ret2 == 0 {
		ret2, _, _ = procWideCharToMultiByte.Call(
			uintptr(cpACP),
			0,
			uintptr(unsafe.Pointer(&u[0])),
			uintptr(int32(len(u)-1)),
			uintptr(unsafe.Pointer(&buf[0])),
			uintptr(ret),
			0,
			0,
		)
	}
	if ret2 == 0 {
		return append([]byte(s), 0)
	}
	out := make([]byte, ret2+1)
	copy(out, buf[:ret2])
	out[len(out)-1] = 0
	return out
}

var procMultiByteToWideChar = kernel32DLL.NewProc("MultiByteToWideChar")

// ansiDecode converts CP_ACP bytes from LinkInfo into a UTF-8 Go string.
func ansiDecode(b []byte) string {
	for len(b) > 0 && b[len(b)-1] == 0 {
		b = b[:len(b)-1]
	}
	if len(b) == 0 {
		return ""
	}
	ret, _, _ := procMultiByteToWideChar.Call(
		uintptr(0), // CP_ACP
		0,
		uintptr(unsafe.Pointer(&b[0])),
		uintptr(int32(len(b))),
		0,
		0,
	)
	if ret == 0 {
		return string(b)
	}
	u := make([]uint16, ret)
	ret2, _, _ := procMultiByteToWideChar.Call(
		uintptr(0),
		0,
		uintptr(unsafe.Pointer(&b[0])),
		uintptr(int32(len(b))),
		uintptr(unsafe.Pointer(&u[0])),
		uintptr(ret),
	)
	if ret2 == 0 {
		return string(b)
	}
	return string(utf16.Decode(u[:ret2]))
}
