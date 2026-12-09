//go:build windows

package main

// tray_windows.go — Windows 托盘常驻骨架（方案 A：纯标准库 FFI，零第三方依赖）。
// 本文件只做 Win32 机制：注册托盘图标（内嵌 .ico）、右键菜单、气泡通知、消息循环；
// 业务决策全部通过 trayState 回调转发给 tray.go 的调度层。

import (
	_ "embed"
	"encoding/binary"
	"fmt"
	"path/filepath"
	"runtime"
	"syscall"
	"unsafe"
)

//go:embed assets/icon.ico
var iconBytes []byte

const (
	nimAdd    = 0 // Shell_NotifyIcon: 添加图标
	nimModify = 1 // Shell_NotifyIcon: 修改（气泡通知复用）
	nimDelete = 2 // Shell_NotifyIcon: 移除图标

	nifMessage = 0x01
	nifIcon    = 0x02
	nifTip     = 0x04
	nifInfo    = 0x10
	niifInfo   = 0x01 // 气泡带信息图标

	wmAppTray = 0x8000 + 1 // WM_APP+1：托盘图标鼠标回调消息

	wmNull      = 0x0000
	wmDestroy   = 0x0002
	wmClose     = 0x0010
	wmCommand   = 0x0111
	wmLButtonUp = 0x0202
	wmRButtonUp = 0x0205

	mfSeparator   = 0x0800
	tpmRightBtn   = 0x0002
	tpmBottomAlgn = 0x0020

	// 菜单项 ID（WM_COMMAND wParam 低 16 位）
	menuDemo = 1001
	menuOpen = 1002
	menuQuit = 1003
)

var (
	user32   = syscall.NewLazyDLL("user32.dll")
	shell32  = syscall.NewLazyDLL("shell32.dll")
	kernel32 = syscall.NewLazyDLL("kernel32.dll")

	procRegisterClassExW  = user32.NewProc("RegisterClassExW")
	procCreateWindowExW   = user32.NewProc("CreateWindowExW")
	procDefWindowProcW    = user32.NewProc("DefWindowProcW")
	procGetMessageW       = user32.NewProc("GetMessageW")
	procTranslateMessage  = user32.NewProc("TranslateMessage")
	procDispatchMessageW  = user32.NewProc("DispatchMessageW")
	procPostQuitMessage   = user32.NewProc("PostQuitMessage")
	procPostMessageW      = user32.NewProc("PostMessageW")
	procDestroyWindow     = user32.NewProc("DestroyWindow")
	procDestroyMenu       = user32.NewProc("DestroyMenu")
	procCreatePopupMenu   = user32.NewProc("CreatePopupMenu")
	procAppendMenuW       = user32.NewProc("AppendMenuW")
	procTrackPopupMenu    = user32.NewProc("TrackPopupMenu")
	procSetForegroundWin  = user32.NewProc("SetForegroundWindow")
	procGetCursorPos      = user32.NewProc("GetCursorPos")
	procRegWindowMessageW = user32.NewProc("RegisterWindowMessageW")
	procCreateIconFromRes = user32.NewProc("CreateIconFromResourceEx")

	procShellNotifyIcon  = shell32.NewProc("Shell_NotifyIconW")
	procGetModuleHandleW = kernel32.NewProc("GetModuleHandleW")
)

// notifyIconData 对应 Win32 NOTIFYICONDATAW（Unicode 版，Vista+ 接受完整结构尺寸）。
type notifyIconData struct {
	CbSize           uint32
	HWnd             uintptr
	UID              uint32
	UFlags           uint32
	UCallbackMessage uint32
	HIcon            uintptr
	SzTip            [128]uint16
	DwState          uint32
	DwStateMask      uint32
	SzInfo           [256]uint16
	UVersion         uint32
	SzInfoTitle      [64]uint16
	DwInfoFlags      uint32
	GuidItem         [16]byte
	HBalloonIcon     uintptr
}

type wndClassEx struct {
	CbSize        uint32
	Style         uint32
	LpfnWndProc   uintptr
	CbClsExtra    int32
	CbWndExtra    int32
	HInstance     uintptr
	HIcon         uintptr
	HCursor       uintptr
	HbrBackground uintptr
	LpszMenuName  *uint16
	LpszClassName *uint16
	HIconSm       uintptr
}

type point struct {
	X, Y int32
}

// trayActive 当前托盘会话；整个进程只允许一个托盘实例。
var (
	trayActive   *trayState
	trayHWND     uintptr
	trayMsgMutex = make(chan struct{}, 1) // 气泡通知互斥
	taskbarMsg   uintptr                  // Explorer 重启后重挂图标用
	trayWndProc  uintptr                  // NewCallback 只允许创建一次，缓存复用
)

// consoleDetached 判断进程是否无控制台（windowsgui 构建双击启动时为 true）。
func consoleDetached() bool {
	h, err := syscall.GetStdHandle(syscall.STD_INPUT_HANDLE)
	if err != nil || h == 0 {
		return true
	}
	return false
}

// openInExplorer 用资源管理器打开目录（cwd 指向目标目录即打开该目录）。
func openInExplorer(dir string) error {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return err
	}
	_, _, err = syscall.StartProcess("explorer.exe", []string{"explorer.exe"}, &syscall.ProcAttr{
		Dir: abs,
	})
	return err
}

func runTrayWindows(t *trayState) error {
	// Win32 消息循环必须固定在创建窗口的系统线程上
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	if trayWndProc == 0 {
		trayWndProc = syscall.NewCallback(trayWndProcFn)
	}
	trayActive = t
	// 注入平台能力：气泡通知 + 资源管理器打开目录
	t.notify = trayBalloon
	t.openDir = openInExplorer
	taskbarMsg, _, _ = procRegWindowMessageW.Call(uintptr(unsafe.Pointer(utf16p("TaskbarCreated"))))

	hInst, _, _ := procGetModuleHandleW.Call(0)
	clsName := utf16p("AkiraTrayWnd")
	wc := wndClassEx{
		CbSize:        uint32(unsafe.Sizeof(wndClassEx{})),
		LpfnWndProc:   trayWndProc,
		LpszClassName: clsName,
		HInstance:     hInst,
	}
	if atom, _, err := procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc))); atom == 0 {
		return fmt.Errorf("RegisterClassExW: %v", err)
	}

	// 样式 0 = 不可见窗口，仅承载托盘消息
	hwnd, _, err := procCreateWindowExW.Call(
		0, uintptr(unsafe.Pointer(clsName)), uintptr(unsafe.Pointer(utf16p("akira"))),
		0, 0, 0, 0, 0, 0, 0, hInst, 0,
	)
	if hwnd == 0 {
		return fmt.Errorf("CreateWindowExW: %v", err)
	}
	trayHWND = hwnd

	if err := trayIconAdd(hwnd); err != nil {
		return err
	}

	// 业务侧就绪：启动收件箱监听
	go t.watchLoop()

	// 消息循环：GetMessage 返回 0 = 收到 WM_QUIT
	var m msg
	for {
		r, _, _ := procGetMessageW.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0)
		switch int64(r) {
		case 0:
			trayHWND = 0
			return nil
		case -1:
			return fmt.Errorf("GetMessageW error")
		}
		procTranslateMessage.Call(uintptr(unsafe.Pointer(&m)))
		procDispatchMessageW.Call(uintptr(unsafe.Pointer(&m)))
	}
}

// msg 对应 Win32 MSG。
type msg struct {
	HWnd     uintptr
	Message  uint32
	WParam   uintptr
	LParam   uintptr
	Time     uint32
	Pt       point
	LPrivate uint32
}

// trayWndProcFn 托盘窗口过程：菜单/点击/任务栏重建在此分发。
func trayWndProcFn(hwnd, m, wParam, lParam uintptr) uintptr {
	switch m {
	case wmAppTray: // 托盘图标鼠标事件（经典版本：lParam = 鼠标消息）
		switch lParam {
		case wmRButtonUp:
			showTrayMenu(hwnd)
			return 0
		case wmLButtonUp:
			go trayActive.openReports()
			return 0
		}
	case taskbarMsg: // Explorer 重启 → 重新挂图标
		_ = trayIconAdd(hwnd)
		return 0
	case wmCommand:
		switch wParam & 0xFFFF {
		case menuDemo:
			go trayActive.runDemo()
		case menuOpen:
			go trayActive.openReports()
		case menuQuit:
			procDestroyWindow.Call(hwnd)
		}
		return 0
	case wmClose:
		procDestroyWindow.Call(hwnd)
		return 0
	case wmDestroy:
		trayIconRemove(hwnd)
		procPostQuitMessage.Call(0)
		return 0
	}
	ret, _, _ := procDefWindowProcW.Call(hwnd, m, wParam, lParam)
	return ret
}

func trayIconAdd(hwnd uintptr) error {
	hIcon := loadTrayIcon()
	if hIcon == 0 {
		return fmt.Errorf("load tray icon failed")
	}
	nid := notifyIconData{
		CbSize:           uint32(unsafe.Sizeof(notifyIconData{})),
		HWnd:             hwnd,
		UID:              1,
		UFlags:           nifMessage | nifIcon | nifTip,
		UCallbackMessage: wmAppTray,
		HIcon:            hIcon,
	}
	copyUtf16(nid.SzTip[:], "AKIRA · 运维取证 Agent")
	if r, _, err := procShellNotifyIcon.Call(nimAdd, uintptr(unsafe.Pointer(&nid))); r == 0 {
		return fmt.Errorf("Shell_NotifyIconW NIM_ADD: %v", err)
	}
	return nil
}

func trayIconRemove(hwnd uintptr) {
	nid := notifyIconData{CbSize: uint32(unsafe.Sizeof(notifyIconData{})), HWnd: hwnd, UID: 1}
	procShellNotifyIcon.Call(nimDelete, uintptr(unsafe.Pointer(&nid)))
}

// trayBalloon 弹出托盘气泡通知（Shell_NotifyIcon 跨线程调用安全，mutex 防乱序）。
func trayBalloon(title, text string) {
	trayMsgMutex <- struct{}{}
	defer func() { <-trayMsgMutex }()
	if trayHWND == 0 {
		return
	}
	nid := notifyIconData{
		CbSize:      uint32(unsafe.Sizeof(notifyIconData{})),
		HWnd:        trayHWND,
		UID:         1,
		UFlags:      nifInfo,
		DwInfoFlags: niifInfo,
	}
	copyUtf16(nid.SzInfoTitle[:], title)
	copyUtf16(nid.SzInfo[:], text)
	procShellNotifyIcon.Call(nimModify, uintptr(unsafe.Pointer(&nid)))
}

// showTrayMenu 弹出托盘右键菜单。
// 先 SetForegroundWindow 再 TrackPopupMenu 是托盘菜单的标准姿势，
// 否则点击菜单外区域菜单不会消失；菜单后补发 WM_NULL 复位前台焦点。
func showTrayMenu(hwnd uintptr) {
	menu, _, _ := procCreatePopupMenu.Call()
	defer procDestroyMenu.Call(menu)
	appendMenuItem(menu, menuDemo, "立即诊断（示例告警）")
	appendMenuItem(menu, menuOpen, "打开报告目录")
	procAppendMenuW.Call(menu, mfSeparator, 0, 0)
	appendMenuItem(menu, menuQuit, "退出")
	procSetForegroundWin.Call(hwnd)
	var pt point
	procGetCursorPos.Call(uintptr(unsafe.Pointer(&pt)))
	procTrackPopupMenu.Call(menu, tpmRightBtn|tpmBottomAlgn,
		uintptr(pt.X), uintptr(pt.Y), 0, hwnd, 0)
	procPostMessageW.Call(hwnd, wmNull, 0, 0)
}

func appendMenuItem(menu uintptr, id uintptr, text string) {
	procAppendMenuW.Call(menu, 0, id, uintptr(unsafe.Pointer(utf16p(text))))
}

// loadTrayIcon 解析内嵌 .ico 字节并创建 HICON。
// ICO 布局：ICONDIR(6B) + ICONDIRENTRY(16B)，取第一个图像的偏移与长度。
func loadTrayIcon() uintptr {
	if len(iconBytes) < 22 || binary.LittleEndian.Uint16(iconBytes[4:6]) != 1 {
		return 0
	}
	size := binary.LittleEndian.Uint32(iconBytes[14:18])
	off := binary.LittleEndian.Uint32(iconBytes[18:22])
	if int(off)+int(size) > len(iconBytes) {
		return 0
	}
	h, _, _ := procCreateIconFromRes.Call(
		uintptr(unsafe.Pointer(&iconBytes[off])), uintptr(size),
		1, 0x00030000, 0, 0, // fIcon=TRUE, dwVer=0x00030000, 尺寸默认, LR_DEFAULTCOLOR
	)
	return h
}

func utf16p(s string) *uint16 {
	p, _ := syscall.UTF16PtrFromString(s)
	return p
}

func copyUtf16(dst []uint16, s string) {
	v := []uint16(utf16Encode(s))
	copy(dst, v)
}

func utf16Encode(s string) []uint16 {
	v, _ := syscall.UTF16FromString(s)
	return v[:len(v)-1] // 去掉结尾 NUL，定长数组内自带零填充
}
