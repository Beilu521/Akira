package app_test

// 调度验收(阶段3):队满不丢任务、崩溃恢复、迟到结果拒绝、持久字段不丢、全程 race 干净。

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"akira-reference/internal/app"
	"akira-reference/internal/diagnosis"
	"akira-reference/internal/executor"
	"akira-reference/internal/llm"
	"akira-reference/internal/model"
	"akira-reference/internal/runbook"
	"akira-reference/internal/storage"
)

func testSchedulerConfig(workers, queue int, lease, sweep time.Duration) app.SchedulerConfig {
	return app.SchedulerConfig{
		Mode:            "workflow",
		Workers:         workers,
		QueueCapacity:   queue,
		Timeout:         10 * time.Second,
		MaxAttempts:     3,
		Lease:           lease,
		Backoff:         200 * time.Millisecond,
		AggregateWindow: 2 * time.Second,
		SweepInterval:   sweep,
		EvidenceRoot:    testEvidenceRoot(),
		Executor:        executor.NativeExecutor{},
	}
}

// testEvidenceRoot 每个测试一次调用,返回独占的快照根目录(进程级复用,测试结束统一清理)。
var testEvidenceRootOnce struct {
	sync.Once
	path string
}

func testEvidenceRoot() string {
	testEvidenceRootOnce.Do(func() {
		path, err := os.MkdirTemp("", "akira-test-evidence")
		if err != nil {
			panic(err)
		}
		testEvidenceRootOnce.path = path
		// 共享证据文件:调度器测试的告警来源(任务2 按 a.File 采集快照)
		log := "2026-12-08 09:14:01 ERROR [disk] write /data: no space left on device\n" +
			"2026-12-08 09:14:05 WARN  [gc] partition /data usage 97%\n"
		if err := os.WriteFile(filepath.Join(path, "app.log"), []byte(log), 0o644); err != nil {
			panic(err)
		}
	})
	return testEvidenceRootOnce.path
}

func diskFullAlert(rule, line string) model.Alert {
	return model.Alert{
		Time:      time.Now(),
		RuleID:    rule,
		Component: "disk",
		Severity:  "P2",
		Line:      line,
		File:      filepath.Join(testEvidenceRoot(), "app.log"),
	}
}

// runSchedulerFor 启动调度器并在 d 后停止。
func runSchedulerFor(t *testing.T, s *app.Scheduler, d time.Duration) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), d)
	defer cancel()
	_ = s.Run(ctx)
}

// TestSchedulerEndToEnd 提交 → 领取 → mock 诊断 → 报告落库 → 事件 succeeded。
func TestSchedulerEndToEnd(t *testing.T) {
	store, err := storage.OpenPlatform(filepath.Join(t.TempDir(), "p.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	eng := mustEngine(t)
	s := app.NewScheduler(store, eng, testSchedulerConfig(1, 4, 30*time.Second, 50*time.Millisecond))

	id, merged, err := s.SubmitAlert(diskFullAlert("disk_full", "write /data/cache/seg-77.bin: no space left on device"), nil)
	if err != nil || merged {
		t.Fatalf("submit: merged=%v err=%v", merged, err)
	}

	runSchedulerFor(t, s, 1500*time.Millisecond)

	inc, err := store.GetIncident(id)
	if err != nil {
		t.Fatal(err)
	}
	if inc.Status != model.IncidentSucceeded {
		t.Fatalf("incident status = %q, want succeeded", inc.Status)
	}
	if inc.Count != 1 || inc.Severity != "P2" || inc.SourceID == "" {
		t.Fatalf("persistent fields lost: %+v", inc)
	}
}

// TestSchedulerMergesDuplicateAlerts 窗口内重复告警不重复建任务。
func TestSchedulerMergesDuplicateAlerts(t *testing.T) {
	store, err := storage.OpenPlatform(filepath.Join(t.TempDir(), "p.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	eng := mustEngine(t)
	s := app.NewScheduler(store, eng, testSchedulerConfig(1, 4, 30*time.Second, time.Second))

	line := "write /data/cache/seg-77.bin: no space left on device"
	for i := 0; i < 5; i++ {
		if _, _, err := s.SubmitAlert(diskFullAlert("disk_full", line), nil); err != nil {
			t.Fatal(err)
		}
	}
	st, err := store.CountIncidentsByStatus()
	if err != nil {
		t.Fatal(err)
	}
	if st[model.IncidentQueued] != 1 {
		t.Fatalf("queued incidents = %d, want 1 (窗口内归并)", st[model.IncidentQueued])
	}
}

// TestSchedulerQueueFullNoLoss 队满只丢唤醒信号,任务全部留在数据库并被补扫消费。
func TestSchedulerQueueFullNoLoss(t *testing.T) {
	store, err := storage.OpenPlatform(filepath.Join(t.TempDir(), "p.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	eng := mustEngine(t)
	s := app.NewScheduler(store, eng, testSchedulerConfig(2, 1, 30*time.Second, 100*time.Millisecond))

	const n = 8
	for i := 0; i < n; i++ {
		// 不同规则 → 不同指纹 → 8 个独立事件/任务;唤醒通道容量 1,大部分信号被丢
		if _, _, err := s.SubmitAlert(diskFullAlert("rule_"+string(rune('a'+i)), "line for rule "+string(rune('a'+i))), nil); err != nil {
			t.Fatalf("submit #%d: %v", i, err)
		}
	}
	runSchedulerFor(t, s, 4*time.Second)

	st, err := store.CountIncidentsByStatus()
	if err != nil {
		t.Fatal(err)
	}
	if st[model.IncidentSucceeded] != n {
		t.Fatalf("succeeded = %d, want %d (任务不允许静默丢失)", st[model.IncidentSucceeded], n)
	}
}

// TestSchedulerCrashRecovery 模拟领取后崩溃:租约过期由补扫回收,新 owner 接力完成。
func TestSchedulerCrashRecovery(t *testing.T) {
	store, err := storage.OpenPlatform(filepath.Join(t.TempDir(), "p.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	eng := mustEngine(t)

	// 提交后手动领取(模拟 worker 崩溃前持有租约,不再写回)
	s0 := app.NewScheduler(store, eng, testSchedulerConfig(1, 4, 150*time.Millisecond, time.Second))
	id, _, err := s0.SubmitAlert(diskFullAlert("disk_full", "write /data/cache/seg-77.bin: no space left on device"), nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.ClaimJob("crashed-worker", time.Now(), 150*time.Millisecond); err != nil {
		t.Fatal(err)
	}

	// 新实例接管:短租约 + 密集补扫,过期租约被回收后任务重跑成功
	s := app.NewScheduler(store, eng, testSchedulerConfig(1, 4, 150*time.Millisecond, 30*time.Millisecond))
	runSchedulerFor(t, s, 2*time.Second)

	inc, err := store.GetIncident(id)
	if err != nil {
		t.Fatal(err)
	}
	if inc.Status != model.IncidentSucceeded {
		t.Fatalf("incident status = %q, want succeeded after recovery", inc.Status)
	}
}

// TestSchedulerShutdownCancelsInFlight 停机取消本实例在途任务,事件标 canceled。
func TestSchedulerShutdownCancelsInFlight(t *testing.T) {
	store, err := storage.OpenPlatform(filepath.Join(t.TempDir(), "p.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	// 阻塞引擎:诊断期间停机
	eng := blockingEngine()
	s := app.NewScheduler(store, eng, testSchedulerConfig(1, 4, 30*time.Second, time.Second))

	id, _, err := s.SubmitAlert(diskFullAlert("disk_full", "blocked symptom"), nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = s.Run(ctx); close(done) }()
	waitIncidentStatus(t, store, id, model.IncidentRunning, 2*time.Second)
	cancel()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("scheduler did not stop in time")
	}
	inc, err := store.GetIncident(id)
	if err != nil {
		t.Fatal(err)
	}
	if inc.Status != model.IncidentCanceled {
		t.Fatalf("incident status = %q, want canceled", inc.Status)
	}
}

func waitIncidentStatus(t *testing.T, store *storage.SQLiteStore, id, status string, d time.Duration) {
	t.Helper()
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		inc, err := store.GetIncident(id)
		if err == nil && inc.Status == status {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("incident %s did not reach %s in %s", id, status, d)
}

// mustEngine 用阶段2的装配入口构造全离线诊断引擎。
func mustEngine(t *testing.T) *diagnosis.Engine {
	t.Helper()
	dir := t.TempDir()
	log := "2026-12-08 09:14:01 ERROR [disk] write /data: no space left on device\n" +
		"2026-12-08 09:14:05 WARN  [gc] partition /data usage 97%\n"
	if err := os.WriteFile(filepath.Join(dir, "app.log"), []byte(log), 0o644); err != nil {
		t.Fatal(err)
	}
	eng, _, err := app.Assemble(app.AssembleOptions{LLMMode: "mock", ExecMode: "mock", EvidenceDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	return eng
}

// blockingEngine 诊断永不返回(直到 ctx 取消),用于停机取消路径。
func blockingEngine() *diagnosis.Engine {
	return &diagnosis.Engine{
		LLM:        blockingLLM{},
		Toolbox:    diagnosis.NewToolbox(),
		Retriever:  runbook.NewInProcessRetriever(runbook.Defaults()),
		MaxSteps:   8,
		MatchScore: 0.2,
	}
}

type blockingLLM struct{}

func (blockingLLM) Chat(ctx context.Context, msgs []llm.Message, tools []llm.ToolDefinition) (llm.LLMReply, error) {
	<-ctx.Done()
	// 停机序列验证:让 CancelOwnerJobs 先把任务标 canceled,
	// worker 的失败写回按迟到结果拒绝,事件保持 canceled 而非 failed。
	time.Sleep(100 * time.Millisecond)
	return llm.LLMReply{}, ctx.Err()
}
