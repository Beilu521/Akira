package app_test

// B09:备份与恢复 —— VACUUM INTO 一致副本 + 证据目录整体复制,恢复到临时目录可启动。

import (
	"path/filepath"
	"testing"
	"time"

	"akira-reference/internal/app"
	"akira-reference/internal/evidence"
	"akira-reference/internal/model"
	"akira-reference/internal/storage"
)

func TestB09BackupAndRestoreReadable(t *testing.T) {
	src := t.TempDir()
	store, err := storage.OpenPlatform(filepath.Join(src, "akira.db"))
	if err != nil {
		t.Fatal(err)
	}
	// 写一条完整事件+任务+报告
	inc := &model.Incident{ID: "inc-bk", SchemaVersion: 1, SourceID: "src", RuleID: "disk_full",
		Fingerprint: "fp-bk", Severity: "P2", Title: "no space", Count: 1, Status: model.IncidentQueued, Version: 1}
	if _, err := store.SubmitIncident(inc, "job-bk", 2*time.Second, time.Now()); err != nil {
		t.Fatal(err)
	}
	job, _ := store.ClaimJob("owner", time.Now(), time.Minute)
	if err := store.CompleteJob(job.ID, "owner", job.Attempt, 2, `{"schema_version":2,"summary":"ok","evidence":[]}`); err != nil {
		t.Fatal(err)
	}
	_ = store.Close()
	// 造一个真实证据快照(含清单)
	set, err := evidence.CaptureBytes("bk", "app.log", []byte("snapshot\n"), filepath.Join(src, "evidence"))
	if err != nil {
		t.Fatal(err)
	}

	dest := filepath.Join(t.TempDir(), "backup")
	if err := app.BackupWorkspace(src, dest); err != nil {
		t.Fatalf("backup: %v", err)
	}
	// 拒绝覆盖已存在的备份
	if err := app.BackupWorkspace(src, dest); err == nil {
		t.Fatal("backup must refuse to overwrite existing target")
	}
	// 备份库可读:事件/任务/报告都在
	restored, err := storage.OpenPlatform(filepath.Join(dest, "akira.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer restored.Close()
	inc2, err := restored.GetIncident("inc-bk")
	if err != nil || inc2.Status != model.IncidentSucceeded {
		t.Fatalf("restored incident: %+v err=%v", inc2, err)
	}
	payload, err := restored.LatestReportByIncident("inc-bk")
	if err != nil || payload == "" {
		t.Fatalf("restored report: %q err=%v", payload, err)
	}
	// 证据目录整体复制
	if _, err := evidence.LoadSet(filepath.Join(dest, "evidence"), set.ID); err != nil {
		t.Fatalf("restored set not loadable: %v", err)
	}
}
