//go:build !windows

// raw_other.go：非 Windows 平台的占位实现。
// raw 模式与系统集成不可用时，输入管线自动回落到按行读取。
package main

import "fmt"

func makeRaw() (func(), error) {
	return nil, fmt.Errorf("raw mode unsupported on this platform")
}

func clipboardImage() ([]byte, string, bool) { return nil, "", false }

func clipboardText() (string, bool) { return "", false }

func pickFile() (string, error) {
	return "", fmt.Errorf("file picker unsupported on this platform")
}
