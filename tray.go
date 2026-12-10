package main

// tray.go — 托盘常驻模式的业务调度层（跨平台逻辑）。
// Win32 机制细节在 tray_windows.go；本文件负责：目录准备、引擎装配、
// 收件箱监听生命周期、菜单动作的业务实现（诊断/写报告/气泡通知）。
// 平台能力（气泡通知/打开目录）以函数字段注入，非 Windows 编译不受影响。

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// trayConfig 托盘模式全部运行参数。
type trayConfig struct {
	Inbox      string // 收件箱目录：新告警 JSON 自动诊断
	Reports    string // 报告落盘目录
	Evidence   string // 证据目录（挂进沙箱）
	DemoAlert  string // 菜单“立即诊断”用的示例告警
	Image      string // 沙箱镜像
	ExecMode   string // docker | mock
	Mode       string // react | workflow | plan
	MatchScore float64
	MaxSteps   int
}

func defaultTrayConfig() trayConfig {
	return trayConfig{
		Inbox:      "alerts",
		Reports:    "reports",
		Evidence:   "examples/evidence",
		DemoAlert:  "examples/alert.json",
		Image:      "alpine:3.20",
		ExecMode:   "docker",
		Mode:       "workflow",
		MatchScore: 0.2,
		MaxSteps:   8,
	}
}

// trayState 一次托盘会话的全部共享状态。
// Diagnose 用 mu 串行化：收件箱监听与菜单动作可能并发触发。
type trayState struct {
	cfg trayConfig
	eng *Engine

	notify  func(title, msg string) // 平台层注入：气泡通知
	openDir func(dir string) error  // 平台层注入：资源管理器打开目录
	mu      sync.Mutex              // 串行化 Diagnose
	seen    map[string]int64        // inbox 文件名 -> modTime(UnixNano)，去重
}

// runTray 托盘模式入口：装配依赖后进入平台消息循环（阻塞直至“退出”）。
func runTray(cfg trayConfig) error {
	for _, d := range []string{cfg.Inbox, cfg.Reports} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return fmt.Errorf("create dir %s: %w", d, err)
		}
	}
	eng, _, err := buildEngine(cfg.Image, cfg.Evidence, cfg.ExecMode, "auto", cfg.MatchScore, cfg.MaxSteps)
	if err != nil {
		return err
	}

	st := &trayState{
		cfg:     cfg,
		eng:     eng,
		notify:  func(string, string) {}, // 平台层就绪前为 no-op
		openDir: func(string) error { return nil },
		seen:    map[string]int64{},
	}
	// 启动即处理一遍历史遗留告警，随后交给平台层循环
	st.mu.Lock()
	st.processInboxOnce(st.notify)
	st.mu.Unlock()

	if err := runTrayWindows(st); err != nil {
		st.logError(err)
		return err
	}
	return nil
}

// watchLoop 收件箱轮询主循环（平台层就绪后由 goroutine 调用）。
func (t *trayState) watchLoop() {
	tk := time.NewTicker(5 * time.Second)
	defer tk.Stop()
	for range tk.C {
		t.mu.Lock()
		t.processInboxOnce(t.notify)
		t.mu.Unlock()
	}
}

// processInboxOnce 扫描收件箱：新增或内容变化的告警 → 诊断 → 报告落盘 → 气泡。
// 可单测：notify 为注入回调，不依赖 Win32。
func (t *trayState) processInboxOnce(notify func(title, msg string)) []string {
	entries, err := os.ReadDir(t.cfg.Inbox)
	if err != nil {
		notify("收件箱不可读", err.Error())
		return nil
	}
	var done []string
	for _, e := range entries {
		name := e.Name()
		if filepath.Ext(name) != ".json" {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		mt := info.ModTime().UnixNano()
		if prev, ok := t.seen[name]; ok && prev == mt {
			continue // 已处理且未变化
		}
		t.seen[name] = mt

		alert, err := loadAlert(filepath.Join(t.cfg.Inbox, name))
		if err != nil {
			notify("告警解析失败", name+": "+err.Error())
			continue
		}
		res, _, err := t.eng.Diagnose(context.Background(), t.cfg.Mode, alert)
		if err != nil {
			notify("诊断失败", name+": "+err.Error())
			continue
		}
		base := fmt.Sprintf("%s-%s", time.Now().Format("20060102-150405"), trimJSONExt(name))
		if _, err := writeReportFile(t.cfg.Reports, base, res.Report); err != nil {
			notify("报告写入失败", err.Error())
			continue
		}
		notify("诊断完成", res.Report.Summary)
		done = append(done, base)
	}
	return done
}

// runDemo 菜单动作：诊断内置示例告警。
func (t *trayState) runDemo() {
	t.mu.Lock()
	defer t.mu.Unlock()
	alert, err := loadAlert(t.cfg.DemoAlert)
	if err != nil {
		t.notify("示例告警不可读", err.Error())
		return
	}
	res, _, err := t.eng.Diagnose(context.Background(), t.cfg.Mode, alert)
	if err != nil {
		t.notify("诊断失败", err.Error())
		return
	}
	base := fmt.Sprintf("manual-%s", time.Now().Format("20060102-150405"))
	_, _ = writeReportFile(t.cfg.Reports, base, res.Report)
	t.notify("诊断完成", res.Report.Summary)
}

// openReports 菜单动作：资源管理器打开报告目录。
func (t *trayState) openReports() {
	_ = t.openDir(t.cfg.Reports)
}

// writeReportFile 报告 JSON 落盘，返回文件路径。
func writeReportFile(dir, base string, r Report) (string, error) {
	b, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return "", err
	}
	p := filepath.Join(dir, base+".report.json")
	if err := os.WriteFile(p, b, 0o644); err != nil {
		return "", err
	}
	return p, nil
}

// logError gui 构建下 stderr 不可见，错误落到 tray-error.log。
func (t *trayState) logError(errs ...error) {
	var b []byte
	for _, e := range errs {
		if e != nil {
			b = append(b, []byte(time.Now().Format("15:04:05 ")+e.Error()+"\n")...)
		}
	}
	if len(b) == 0 {
		return
	}
	_ = os.WriteFile("tray-error.log", b, 0o644)
}

func trimJSONExt(name string) string {
	return name[:len(name)-len(".json")]
}
