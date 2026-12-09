//go:build !windows

package main

// tray_other.go — 非 Windows 平台的托盘桩：编译不受影响，运行时报错。

import "fmt"

func runTrayWindows(t *trayState) error {
	return fmt.Errorf("tray mode is Windows-only")
}

func consoleDetached() bool { return false }
