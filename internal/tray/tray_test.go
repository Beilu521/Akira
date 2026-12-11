package tray

// tray_test.go — 状态差分与轮询逻辑的单测（全部平台无关）：
// 不启动真实 Win32 消息循环，气泡/菜单文本以回调注入收集。

import (
	"errors"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

// TestStatusFirstShotNoNotify 首拍只记录不通知:托盘启动不轰炸气泡,菜单立即有状态。
func TestStatusFirstShotNoNotify(t *testing.T) {
	var tr statusTracker
	changed, menu := tr.observe(normalize(true, 1, 2, ""))
	if changed {
		t.Fatal("首拍不应通知")
	}
	if !strings.Contains(menu, "运行中") || !strings.Contains(menu, "进行中 1") || !strings.Contains(menu, "已完成 2") {
		t.Fatalf("菜单文本未反映首拍状态: %q", menu)
	}
}

// TestStatusNotifyOnCountChange 计数变化才通知;仅 summary 变化不算变化。
func TestStatusNotifyOnCountChange(t *testing.T) {
	var tr statusTracker
	tr.observe(normalize(true, 1, 2, "")) // 首拍

	if changed, _ := tr.observe(normalize(true, 1, 2, "摘要变了")); changed {
		t.Fatal("仅 summary 变化不应通知")
	}
	if changed, _ := tr.observe(normalize(true, 2, 2, "")); !changed {
		t.Fatal("running 计数变化应通知")
	}
	if changed, _ := tr.observe(normalize(true, 2, 3, "")); !changed {
		t.Fatal("succeeded 计数变化应通知")
	}
}

// TestStatusZeroOnNotRunning Status 返回未运行时计数归零:
// 运行 → 停止是一次通知;之后脏计数抖动不得再触发气泡。
func TestStatusZeroOnNotRunning(t *testing.T) {
	var tr statusTracker
	tr.observe(normalize(true, 3, 5, "")) // 首拍:运行中

	// 实例停了,采样仍带回残留计数 → 归一化归零,菜单显示未运行
	changed, menu := tr.observe(normalize(false, 3, 5, ""))
	if !changed {
		t.Fatal("运行 → 停止应通知")
	}
	if !strings.Contains(menu, "未运行") || strings.Contains(menu, "已完成") {
		t.Fatalf("停止后菜单应显示未运行且不带计数: %q", menu)
	}
	// 归零生效:残留计数再怎么变也不是"变化"
	if changed, _ = tr.observe(normalize(false, 2, 9, "")); changed {
		t.Fatal("未运行态计数应归零,残留计数变化不应通知")
	}
}

// TestStatusMenuAndNotifyText 菜单与气泡文本的渲染规则(含读取失败摘要透传)。
func TestStatusMenuAndNotifyText(t *testing.T) {
	running := normalize(true, 2, 5, "")
	if got := statusMenuText(running); !strings.Contains(got, "进行中 2") || !strings.Contains(got, "已完成 5") {
		t.Fatalf("运行中菜单文本: %q", got)
	}
	if got := statusNotifyText(running); !strings.Contains(got, "进行中 2") || !strings.Contains(got, "已完成 5") {
		t.Fatalf("运行中气泡文本: %q", got)
	}

	stopped := normalize(false, 9, 9, "")
	if got := statusMenuText(stopped); !strings.Contains(got, "未运行") || strings.Contains(got, "9") {
		t.Fatalf("停止菜单文本不得带计数: %q", got)
	}
	if got := statusNotifyText(stopped); !strings.Contains(got, "已停止") {
		t.Fatalf("停止气泡文本: %q", got)
	}

	failed := normalize(false, 0, 0, "状态读取失败: boom")
	if got := statusMenuText(failed); !strings.Contains(got, "未运行") || !strings.Contains(got, "boom") {
		t.Fatalf("读取失败摘要应透传进菜单: %q", got)
	}
}

// TestPollLoopNotifiesOnChange 轮询主循环:首拍不弹气泡,之后每次变化弹一条;
// done 关闭后退出(托盘消息循环结束的收尾路径)。
func TestPollLoopNotifiesOnChange(t *testing.T) {
	states := [][3]int{
		{1, 0, 0}, // 首拍:运行中
		{1, 1, 0}, // running 计数变化
		{1, 1, 1}, // succeeded 计数变化
		{0, 1, 1}, // 停止
	}
	i := 0
	opts := Options{
		Status: func() (bool, int, int, string) {
			s := states[min(i, len(states)-1)]
			i++
			return s[0] == 1, s[1], s[2], ""
		},
		PollInterval: 10 * time.Millisecond,
	}
	var mu sync.Mutex
	var notes, menus []string
	notify := func(title, msg string) { mu.Lock(); notes = append(notes, title+": "+msg); mu.Unlock() }
	setMenu := func(s string) { mu.Lock(); menus = append(menus, s); mu.Unlock() }

	done := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		pollLoop(done, opts, notify, setMenu)
	}()
	time.Sleep(200 * time.Millisecond) // 足够跑完 4 个状态(10ms 间隔)
	close(done)
	wg.Wait() // goroutine 已退出,之后读切片无竞争

	mu.Lock()
	defer mu.Unlock()
	if len(notes) != 3 {
		t.Fatalf("应恰好 3 条变化气泡(首拍除外), got %d: %v", len(notes), notes)
	}
	if len(menus) == 0 || !strings.Contains(menus[len(menus)-1], "未运行") {
		t.Fatalf("最新菜单文本应反映停止态: %v", menus)
	}
}

// TestRunRejectsNilStatus Status 缺失直接报错,不进入平台消息循环。
func TestRunRejectsNilStatus(t *testing.T) {
	err := Run(Options{})
	if err == nil || !strings.Contains(err.Error(), "Status") {
		t.Fatalf("nil Status 应被拒绝: %v", err)
	}
}

// TestStubPlatformReturnsUnsupported 非 Windows 平台的桩行为:Run 返回 ErrUnsupported。
// Windows 上跳过 —— 真实 Win32 循环不在单测中启动。
func TestStubPlatformReturnsUnsupported(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("非 Windows 桩仅在非 Windows 平台编译运行")
	}
	err := Run(Options{Status: func() (bool, int, int, string) { return false, 0, 0, "" }})
	if !errors.Is(err, ErrUnsupported) {
		t.Fatalf("非 Windows 平台应返回 ErrUnsupported: %v", err)
	}
}
