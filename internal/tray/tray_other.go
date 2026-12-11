//go:build !windows

package tray

// tray_other.go — 非 Windows 平台的托盘桩：编译不受影响，运行时报 ErrUnsupported。

// runTrayWindows 非 Windows 平台的托盘桩:Run 统一入口在此落到 ErrUnsupported。
func runTrayWindows(opts Options) error {
	return ErrUnsupported
}
