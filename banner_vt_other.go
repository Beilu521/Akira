//go:build !windows

package main

// enableVT 非 Windows 终端原生支持 ANSI，无需处理。
func enableVT() {}
