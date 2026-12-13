package storage_test

// 迭代 B:写延迟观测 —— 关键写事务按操作名打点,标签有限,D04 触发条件可自动监测。

import (
	"path/filepath"
	"testing"
	"time"

	"akira-reference/internal/metrics"
	"akira-reference/internal/model"
	"akira-reference/internal/storage"
	"github.com/prometheus/client_golang/prometheus/testutil"
)

func TestStorageWriteDurationObserved(t *testing.T) {
	store, err := storage.OpenPlatform(filepath.Join(t.TempDir(), "p.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	inc := &model.Incident{ID: "inc-obs", SchemaVersion: 1, SourceID: "s", RuleID: "r",
		Fingerprint: "fp-obs", Severity: "P2", Title: "x", Count: 1, Status: model.IncidentQueued, Version: 1}
	if _, err := store.SubmitIncident(inc, "job-obs", 2*time.Second, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := store.ClaimJob("owner", time.Now(), time.Minute); err != nil {
		t.Fatal(err)
	}
	before := testutil.CollectAndCount(metrics.StorageWriteDuration, "akira_storage_write_seconds")
	if before < 2 { // submit + claim 至少两次样本
		t.Fatalf("expected observations for submit/claim, got %d series", before)
	}
	// complete 也应有样本
	if err := store.CompleteJob("job-obs", "owner", 1, 2, "{}"); err != nil {
		t.Fatal(err)
	}
	after := testutil.CollectAndCount(metrics.StorageWriteDuration, "akira_storage_write_seconds")
	if after <= before {
		t.Fatalf("complete_job must add observations: %d -> %d", before, after)
	}
}
