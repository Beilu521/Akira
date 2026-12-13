package storage_test

// 迭代 B:写延迟观测 —— 关键写事务按操作名打点,标签有限,D04 触发条件可自动监测。

import (
	"path/filepath"
	"testing"
	"time"

	"akira-reference/internal/model"
	"akira-reference/internal/storage"
	"github.com/prometheus/client_golang/prometheus"
)

// histSampleCount 读取指定 op 的直方图样本数(全局 registry,进程内共享)。
func histSampleCount(t *testing.T, op string) uint64 {
	t.Helper()
	mfs, err := prometheus.DefaultGatherer.Gather()
	if err != nil {
		t.Fatal(err)
	}
	for _, mf := range mfs {
		if mf.GetName() != "akira_storage_write_seconds" {
			continue
		}
		for _, m := range mf.GetMetric() {
			h := m.GetHistogram()
			if h == nil {
				continue
			}
			for _, l := range m.GetLabel() {
				if l.GetName() == "op" && l.GetValue() == op {
					return h.GetSampleCount()
				}
			}
		}
	}
	return 0
}

func TestStorageWriteDurationObserved(t *testing.T) {
	store, err := storage.OpenPlatform(filepath.Join(t.TempDir(), "p.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	inc := &model.Incident{ID: "inc-obs", SchemaVersion: 1, SourceID: "s", RuleID: "r",
		Fingerprint: "fp-obs", Severity: "P2", Title: "x", Count: 1, Status: model.IncidentQueued, Version: 1}
	claimBefore := histSampleCount(t, "claim_job")
	if _, err := store.SubmitIncident(inc, "job-obs", 2*time.Second, time.Now()); err != nil {
		t.Fatal(err)
	}
	if histSampleCount(t, "submit_incident") == 0 {
		t.Fatal("submit_incident must be observed")
	}
	if _, err := store.ClaimJob("owner", time.Now(), time.Minute); err != nil {
		t.Fatal(err)
	}
	if histSampleCount(t, "claim_job") <= claimBefore {
		t.Fatal("claim_job must add an observation")
	}
	completeBefore := histSampleCount(t, "complete_job")
	if err := store.CompleteJob("job-obs", "owner", 1, 2, "{}"); err != nil {
		t.Fatal(err)
	}
	if histSampleCount(t, "complete_job") <= completeBefore {
		t.Fatal("complete_job must add an observation")
	}
}
