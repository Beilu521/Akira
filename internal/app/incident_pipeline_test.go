package app_test

// B01:告警接收、事件归并与任务提交 ——
// 采集失败不入库、重放不重复建任务、不同来源相似日志不串案、未唤醒任务由补扫兜底。

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"akira-reference/internal/app"
	"akira-reference/internal/model"
	"akira-reference/internal/storage"
)

func TestB01CaptureFailureDoesNotEnqueue(t *testing.T) {
	store, err := storage.OpenPlatform(filepath.Join(t.TempDir(), "p.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	eng := mustEngine(t)
	cfg := testSchedulerConfig(1, 4, 30*time.Second, time.Second)
	s := app.NewScheduler(store, eng, cfg)

	// 来源文件不存在 → 采集失败,事件不得入库,也不得返回"已接收"
	a := diskFullAlert("disk_full", "no space left on device")
	a.File = filepath.Join(t.TempDir(), "missing.log")
	_, _, err = s.SubmitAlert(a, nil)
	if err == nil {
		t.Fatal("capture failure must return error")
	}
	st, _ := store.CountIncidentsByStatus()
	if st[model.IncidentQueued] != 0 || len(st) != 0 {
		t.Fatalf("capture failure must not enqueue: %v", st)
	}
}

func TestB01ReplaySameSourceDoesNotDuplicateJob(t *testing.T) {
	store, err := storage.OpenPlatform(filepath.Join(t.TempDir(), "p.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	cfg := testSchedulerConfig(1, 4, 30*time.Second, time.Second)
	s := app.NewScheduler(store, mustEngine(t), cfg)
	a := diskFullAlert("disk_full", "write /data/no space left on device")
	id1, merged1, err := s.SubmitAlert(a, nil)
	if err != nil || merged1 {
		t.Fatalf("first submit: id=%s merged=%v err=%v", id1, merged1, err)
	}
	id2, merged2, err := s.SubmitAlert(a, nil) // 同一来源+规则+症状重放
	if err != nil || !merged2 || id2 != id1 {
		t.Fatalf("replay must merge: id=%s/%s merged=%v err=%v", id1, id2, merged2, err)
	}
	jobs, _ := store.RecentJobs(10)
	if len(jobs) != 1 {
		t.Fatalf("replay created %d jobs, want 1", len(jobs))
	}
}

func TestB01DifferentSourcesSameSymptomDoNotCross(t *testing.T) {
	dir := t.TempDir()
	fileA, fileB := filepath.Join(dir, "a.log"), filepath.Join(dir, "b.log")
	line := "ERROR disk no space left on device"
	if err := os.WriteFile(fileA, []byte(line+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fileB, []byte(line+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	store, err := storage.OpenPlatform(filepath.Join(dir, "p.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	s := app.NewScheduler(store, mustEngine(t), testSchedulerConfig(1, 4, 30*time.Second, time.Second))
	a, b := diskFullAlert("disk_full", line), diskFullAlert("disk_full", line)
	a.File, b.File = fileA, fileB
	if _, _, err := s.SubmitAlert(a, nil); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.SubmitAlert(b, nil); err != nil {
		t.Fatal(err)
	}
	jobs, _ := store.RecentJobs(10)
	if len(jobs) != 2 || jobs[0].SnapshotID == jobs[1].SnapshotID {
		t.Fatalf("different sources must produce 2 jobs with distinct snapshots: %+v", jobs)
	}
}

func TestB01UnwokenJobRecoveredBySweep(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "app.log")
	if err := os.WriteFile(logPath, []byte("ERROR no space left on device\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	store, err := storage.OpenPlatform(filepath.Join(dir, "p.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	// 直接提交已绑定快照的任务,但不调 Wake:补扫器必须兜底领取执行
	cfg := testSchedulerConfig(1, 4, 30*time.Second, 30*time.Millisecond)
	svc := &app.EvidenceService{Root: cfg.EvidenceRoot}
	set, cleanup, err := svc.CaptureForSource(logPath, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	inc := &model.Incident{ID: "inc-sweep", SchemaVersion: 1, SourceID: logPath, RuleID: "disk_full",
		Fingerprint: "fp-sweep", Severity: "P2", Title: "no space", Count: 1, Status: model.IncidentQueued, Version: 1}
	if _, err := store.SubmitIncidentWithSnapshot(inc, "job-sweep", set.ID, 2*time.Second, time.Now()); err != nil {
		t.Fatal(err)
	}
	s := app.NewScheduler(store, mustEngine(t), cfg)
	s.SetLogf(nil)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_ = s.Run(ctx)
	job, _ := store.GetJob("job-sweep")
	if job.State != model.JobSucceeded {
		payload, _ := app.LatestReport(dir, "inc-sweep")
		t.Fatalf("unwoken job must be swept to succeeded, got %s code=%s payload=%s", job.State, job.LastErrorCode, payload)
	}
}
