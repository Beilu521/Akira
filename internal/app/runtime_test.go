package app_test

// 一键 Lite 闭环验收:干净环境单命令 日志→事件→报告,零网络(有凭据仍 mock)、
// 无 Docker;停止后锁释放、停止请求清理;重启可查历史报告。

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"akira-reference/internal/app"
	"akira-reference/internal/model"
	"akira-reference/internal/storage"
)

const demoLog = `2026-12-08 09:14:01 ERROR [disk] write /data/cache/seg-77.bin: no space left on device
2026-12-08 09:14:10 ERROR [app] runtime error: out of memory
`

// writePlatformConfig 生成最小 Lite 配置(路径相对配置目录解析)。
func writePlatformConfig(t *testing.T, root string, fromStart bool) *app.Config {
	t.Helper()
	dir := filepath.Join(root, "configs")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	cfgText := `
mode: lite
storage:
  path: data/akira.db
watch:
  paths: [../app.log]
  from_start: ` + boolText(fromStart) + `
`
	path := filepath.Join(dir, "platform.yaml")
	if err := os.WriteFile(path, []byte(cfgText), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := app.LoadConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

func boolText(b bool) string {
	if b {
		return "true"
	}
	return "false"
}

// TestRuntimeLiteEndToEnd 单命令闭环 + 停止请求 + 重启查历史 + 凭据被忽略零外呼。
func TestRuntimeLiteEndToEnd(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "app.log"), []byte(demoLog), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := writePlatformConfig(t, root, true)
	dataDir := cfg.DataDir()

	// 故意放置真实凭据:Lite 必须忽略,零网络
	creds := app.Credentials{BaseURL: "http://127.0.0.1:9", APIKey: "sk-real-credentials", Model: "gpt-x"}
	rt, err := app.StartRuntime(cfg, creds)
	if err != nil {
		t.Fatalf("StartRuntime: %v", err)
	}
	if got := rt.LLMMode(); got != "mock" {
		t.Fatalf("llm mode = %q, want mock (凭据必须被忽略)", got)
	}

	var runErr error
	done := make(chan struct{})
	var once sync.Once
	go func() {
		runErr = rt.Run(context.Background())
		once.Do(func() { close(done) })
	}()

	// 等待两个独立事件(disk_full / oom)全部 succeeded
	waitIncidentsSucceeded(t, dataDir, 2, 10*time.Second)

	// 通过停止请求优雅关停(token 由锁文件分发)
	if err := app.RequestStop(dataDir); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("runtime did not stop in time")
	}
	if runErr != nil {
		t.Fatalf("Run returned error: %v", runErr)
	}
	// 锁已释放、停止请求已清理
	if _, err := app.ReadInstanceLock(dataDir); !os.IsNotExist(err) {
		t.Fatalf("lock must be released after stop, err=%v", err)
	}
	if _, err := os.Stat(filepath.Join(dataDir, "akira.stop")); !os.IsNotExist(err) {
		t.Fatal("stop request must be cleaned up")
	}

	// 重启后查历史:事件 + 报告载荷仍在
	snap, err := app.LoadStatus(dataDir, 10)
	if err != nil {
		t.Fatal(err)
	}
	if snap.Lock != nil {
		t.Fatal("status after stop must report not running")
	}
	if snap.Incidents[model.IncidentSucceeded] != 2 {
		t.Fatalf("history lost: %v", snap.Incidents)
	}
	report, err := app.LatestReport(dataDir, snap.Recent[0].ID)
	if err != nil || !strings.Contains(report, "no space") && !strings.Contains(report, "out of memory") && !strings.Contains(report, "summary") {
		t.Fatalf("latest report missing/empty: %q err=%v", report, err)
	}
}

// TestRuntimeProcessesAppendedLines 运行中追加日志 → 新事件 → 报告(tail 语义)。
func TestRuntimeProcessesAppendedLines(t *testing.T) {
	root := t.TempDir()
	logPath := filepath.Join(root, "app.log")
	if err := os.WriteFile(logPath, []byte(""), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := writePlatformConfig(t, root, false)
	dataDir := cfg.DataDir()
	rt, err := app.StartRuntime(cfg, app.Credentials{})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { _ = rt.Run(context.Background()); close(done) }()

	time.Sleep(300 * time.Millisecond) // 等待 watcher 就位
	f, err := os.OpenFile(logPath, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString("2026-12-08 09:20:01 ERROR [disk] write failed: no space left on device\n"); err != nil {
		t.Fatal(err)
	}
	f.Close()

	waitIncidentsSucceeded(t, dataDir, 1, 10*time.Second)
	if err := app.RequestStop(dataDir); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("runtime did not stop")
	}
}

// TestStartRuntimeRejectsMissingWatchFile 必需组件缺失 → 启动失败且不留锁。
func TestStartRuntimeRejectsMissingWatchFile(t *testing.T) {
	root := t.TempDir()
	cfg := writePlatformConfig(t, root, true) // app.log 未创建
	_, err := app.StartRuntime(cfg, app.Credentials{})
	if err == nil {
		t.Fatal("missing watch file must fail startup")
	}
	if _, lockErr := app.ReadInstanceLock(cfg.DataDir()); !os.IsNotExist(lockErr) {
		t.Fatalf("failed startup must not leave a lock, err=%v", lockErr)
	}
}

// TestStartRuntimeFullRealRequiresCredentials full+real 缺凭据:明确失败,不静默变 mock。
func TestStartRuntimeFullRealRequiresCredentials(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "app.log"), []byte(demoLog), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := writePlatformConfig(t, root, true)
	cfg.Mode = "full"
	cfg.LLM.Provider = "real"
	_, err := app.StartRuntime(cfg, app.Credentials{}) // 无凭据
	if err == nil || !strings.Contains(err.Error(), "refusing to silently fall back to mock") {
		t.Fatalf("full+real without creds must refuse fallback, got %v", err)
	}
}

// TestStartRuntimeSecondInstanceRejected 实例锁互斥:同数据目录不允许第二个实例。
func TestStartRuntimeSecondInstanceRejected(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "app.log"), []byte(""), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := writePlatformConfig(t, root, true)
	rt, err := app.StartRuntime(cfg, app.Credentials{})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { _ = rt.Run(context.Background()); close(done) }()

	_, err = app.StartRuntime(cfg, app.Credentials{})
	if err == nil {
		t.Fatal("second instance must be rejected")
	}
	if err := app.RequestStop(cfg.DataDir()); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("first instance did not stop")
	}
}

// waitIncidentsSucceeded 轮询等待指定数量的 succeeded 事件(直接开库读,不经过运行实例)。
func waitIncidentsSucceeded(t *testing.T, dataDir string, want int64, d time.Duration) {
	t.Helper()
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		store, err := storage.OpenPlatform(filepath.Join(dataDir, "akira.db"))
		if err == nil {
			st, err := store.CountIncidentsByStatus()
			_ = store.Close()
			if err == nil && st[model.IncidentSucceeded] >= want {
				return
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("only waiting %s: succeeded incidents did not reach %d", d, want)
}
