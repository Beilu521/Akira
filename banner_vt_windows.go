//go:build windows

package main

// enableVT 为旧版 Windows 控制台开启 ANSI 转义序列支持。
// Windows Terminal / VS Code 终端原生支持；对已启用终端重复设置幂等无害。

import (
	"syscall"
	"unsafe"
)

func enableVT() {
	const enableVirtualTerminalProcessing = 0x0004
	kernel32 := syscall.NewLazyDLL("kernel32.dll")
	getMode := kernel32.NewProc("GetConsoleMode")
	setMode := kernel32.NewProc("SetConsoleMode")
	h, err := syscall.GetStdHandle(syscall.STD_OUTPUT_HANDLE)
	if err != nil {
		return
	}
	var mode uint32
	if r, _, _ := getMode.Call(uintptr(h), uintptr(unsafe.Pointer(&mode))); r == 0 {
		return
	}
	setMode.Call(uintptr(h), uintptr(mode|enableVirtualTerminalProcessing))
}
