package app_test

// 迭代 A:审计入库 —— 审批/重试自动落库,查询可过滤,slog 之外的正式账本。

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"akira-reference/internal/app"
	"akira-reference/internal/model"
	"akira-reference/internal/storage"
)

func auditFixture(t *testing.T) (*storage.SQLiteStore, *model.Incident) {
	t.Helper()
	store, err := storage.OpenPlatform(filepath.Join(t.TempDir(), "p.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	inc := &model.Incident{ID: "inc-audit", SchemaVersion: 1, SourceID: "src", RuleID: "r",
		Fingerprint: "fp", Severity: "P2", Title: "x", Count: 1, Status: model.IncidentQueued, Version: 1}
	if _, err := store.SubmitIncident(inc, "job-audit", 2*time.Second, time.Now()); err != nil {
		t.Fatal(err)
	}
	return store, inc
}

func TestAuditApproveRecorded(t *testing.T) {
	store, inc := auditFixture(t)
	job, _ := store.ClaimJob("owner", time.Now(), time.Minute)
	if err := store.CompleteJob(job.ID, "owner", job.Attempt, 2, `{"schema_version":2,"summary":"s","evidence":[],"actions":["清理"]}`); err != nil {
		t.Fatal(err)
	}
	svc := app.NewPlatformService(store)
	if _, err := svc.Approve(inc.ID, 0, "beilu", "note-1"); err != nil {
		t.Fatal(err)
	}
	list, err := store.ListAudit("approve", 10)
	if err != nil || len(list) != 1 {
		t.Fatalf("audit list = %d err=%v", len(list), err)
	}
	if list[0].Actor != "beilu" || list[0].IncidentID != inc.ID || !strings.Contains(list[0].Detail, "清理") {
		t.Fatalf("audit entry wrong: %+v", list[0])
	}
}

func TestAuditRetryRecorded(t *testing.T) {
	store, inc := auditFixture(t)
	svc := app.NewPlatformService(store)
	// needs_review 才能重试:先领到 running 再 needs_review
	job, _ := store.ClaimJob("owner", time.Now(), time.Minute)
	if err := store.NeedsReviewJob(job.ID, "owner", job.Attempt, "{}", "reason"); err != nil {
		t.Fatal(err)
	}
	if err := svc.RetryIncident(inc.ID, "", "op-b"); err != nil {
		t.Fatal(err)
	}
	list, err := store.ListAudit("retry", 10)
	if err != nil || len(list) != 1 {
		t.Fatalf("retry audit = %d err=%v", len(list), err)
	}
	if list[0].Actor != "op-b" || !strings.Contains(list[0].Detail, "same_snapshot") {
		t.Fatalf("retry audit wrong: %+v", list[0])
	}
}

func TestAuditListFilterAndOrder(t *testing.T) {
	store, _ := auditFixture(t)
	_ = store.RecordAudit("approve", "a", "operator", "inc-1", nil)
	_ = store.RecordAudit("retry", "b", "operator", "inc-2", nil)
	only, err := store.ListAudit("approve", 10)
	if err != nil || len(only) != 1 || only[0].Actor != "a" {
		t.Fatalf("action filter broken: %+v err=%v", only, err)
	}
	all, _ := store.ListAudit("", 10)
	if len(all) != 2 || all[0].Actor != "b" { // 时间倒序,后写的在前
		t.Fatalf("order broken: %+v", all)
	}
}
