package tray

// Package tray 提供 Akira 平台的系统托盘常驻能力（平台阶段 7 的独立里程碑）。
// 跨平台入口与状态轮询差分在 status.go；Win32 机制细节在 tray_windows.go；
// 非 Windows 平台由 tray_other.go 桩接住，编译不受影响、运行时报 ErrUnsupported。
// 与 sandbox-agent 的托盘不同：这里不做收件箱文件监听，而是轮询平台状态
//（实例锁 + 事件计数），计数变化时弹气泡，状态常驻菜单第一项。

import (
	"errors"
	"fmt"
	"time"
)

// ErrUnsupported 非 Windows 平台运行托盘时返回（平台能力差异由编译标签分发）。
var ErrUnsupported = errors.New("tray is only supported on windows")

// defaultPollInterval PollInterval 缺省值：状态轮询不必激进，3s 足够跟手。
const defaultPollInterval = 3 * time.Second

// StatusFunc 托盘轮询时的一次平台状态采样。
// running 表示平台实例正在运行（实例锁存在）；runningCount/succeededCount
// 是事件统计里 running/succeeded 两档的计数；summary 是附加摘要（如读取失败原因）。
type StatusFunc func() (running bool, runningCount int, succeededCount int, summary string)

// Options 托盘模式全部运行参数。
type Options struct {
	DataDir      string        // “打开数据目录”菜单项的目标目录
	Status       StatusFunc    // 状态采样回调（轮询 goroutine 每个周期调用一次）
	PollInterval time.Duration // 状态轮询间隔，<=0 时取默认 3s
	OnExit       func()        // 菜单“退出”触发：先回调再退出消息循环（只收托盘自身，不 stop 平台实例）
}

// Run 托盘模式入口：启动状态轮询后进入平台消息循环（阻塞直至菜单“退出”）。
// 平台分发靠编译标签：Windows 走 tray_windows.go 的 Win32 循环，其余走桩。
func Run(opts Options) error {
	if opts.Status == nil {
		return errors.New("tray: Options.Status 不能为空")
	}
	return runTrayWindows(opts)
}

// statusSnapshot 一次采样的归一化结果：未运行时计数一律归零 ——
// 实例都停了，数据库里残留的历史计数不应触发气泡或出现在菜单上。
type statusSnapshot struct {
	running        bool
	runningCount   int
	succeededCount int
	summary        string
}

// normalize 归一化一次采样（未运行 → 计数清零，summary 保留）。
func normalize(running bool, rc, sc int, summary string) statusSnapshot {
	if !running {
		return statusSnapshot{summary: summary}
	}
	return statusSnapshot{running: true, runningCount: rc, succeededCount: sc, summary: summary}
}

// statusTracker 状态差分器：首拍只记录不通知（托盘启动不轰炸气泡），
// 之后 running/计数变化才报；summary 只进菜单文本，不算变化。
type statusTracker struct {
	seen bool // 是否已有首拍
	last statusSnapshot
}

// observe 记录一次采样，返回 (是否需要弹气泡, 菜单第一项文本)。
func (t *statusTracker) observe(s statusSnapshot) (bool, string) {
	menu := statusMenuText(s)
	if !t.seen {
		t.seen = true
		t.last = s
		return false, menu
	}
	changed := s.running != t.last.running ||
		s.runningCount != t.last.runningCount ||
		s.succeededCount != t.last.succeededCount
	t.last = s
	return changed, menu
}

// statusMenuText 渲染菜单第一项（禁用态）文本：当前状态 + 计数 + 摘要。
func statusMenuText(s statusSnapshot) string {
	if !s.running {
		if s.summary != "" {
			return "Akira 平台状态: 未运行 · " + s.summary
		}
		return "Akira 平台状态: 未运行"
	}
	text := fmt.Sprintf("Akira 平台状态: 运行中 · 进行中 %d / 已完成 %d", s.runningCount, s.succeededCount)
	if s.summary != "" {
		text += " · " + s.summary
	}
	return text
}

// statusNotifyText 渲染计数变化时的气泡正文。
func statusNotifyText(s statusSnapshot) string {
	if !s.running {
		return "平台实例已停止"
	}
	return fmt.Sprintf("实例运行中 · 进行中 %d · 已完成 %d", s.runningCount, s.succeededCount)
}

// pollLoop 状态轮询主循环（平台层就绪后由 goroutine 调用）。
// 启动即首拍（立即填充菜单、不弹气泡），之后每 PollInterval 采样一次；
// done 关闭后退出 —— 托盘消息循环结束时由平台层负责关闭。
// notify/setMenuText 为平台能力注入：气泡通知 + 菜单第一项文本更新，可单测。
func pollLoop(done <-chan struct{}, opts Options, notify func(title, msg string), setMenuText func(string)) {
	interval := opts.PollInterval
	if interval <= 0 {
		interval = defaultPollInterval
	}
	var tracker statusTracker
	sample := func() {
		running, rc, sc, summary := opts.Status()
		changed, menu := tracker.observe(normalize(running, rc, sc, summary))
		setMenuText(menu)
		if changed {
			notify("Akira 平台状态更新", statusNotifyText(tracker.last))
		}
	}
	sample() // 首拍
	tk := time.NewTicker(interval)
	defer tk.Stop()
	for {
		select {
		case <-done:
			return
		case <-tk.C:
			sample()
		}
	}
}
