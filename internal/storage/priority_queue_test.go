package storage_test

// 告警/诊断解耦:①严重故障优先领取(P0>P1>P2>P3) ②队列积压可观测。

import (
	"path/filepath"
	"testing"
	"time"

	"akira/internal/model"
	"akira/internal/storage"
)

func claimFixture(t *testing.T) *storage.SQLiteStore {
	t.Helper()
	store, err := storage.OpenPlatform(filepath.Join(t.TempDir(), "p.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	return store
}

func submitWithSeverity(t *testing.T, store *storage.SQLiteStore, id, severity string) {
	t.Helper()
	inc := &model.Incident{ID: id, SchemaVersion: 1, SourceID: "s", RuleID: "r",
		Fingerprint: "fp-" + id, Severity: severity, Title: "x", Count: 1, Status: model.IncidentQueued, Version: 1}
	if _, err := store.SubmitIncidentWithSnapshot(inc, "job-"+id, "evs-"+id, 2*time.Second, time.Now()); err != nil {
		t.Fatal(err)
	}
}

func TestClaimJobPriorityBySeverity(t *testing.T) {
	store := claimFixture(t)
	// 先来两个普通任务,后到一个严重故障:领取顺序仍应 P0 最先
	submitWithSeverity(t, store, "inc-p2a", "P2")
	submitWithSeverity(t, store, "inc-p2b", "P2")
	submitWithSeverity(t, store, "inc-p0", "P0")

	want := []string{"inc-p0", "inc-p2a", "inc-p2b"}
	for i, sev := range want {
		job, err := store.ClaimJob("w1", time.Now(), time.Minute)
		if err != nil {
			t.Fatalf("claim#%d: %v", i, err)
		}
		if job.IncidentID != sev {
			t.Fatalf("claim#%d got %s, want %s (severity priority)", i, job.IncidentID, sev)
		}
	}
	if _, err := store.ClaimJob("w1", time.Now(), time.Minute); err != storage.ErrNoJob {
		t.Fatalf("queue must be empty, err=%v", err)
	}
}

func TestQueueStats(t *testing.T) {
	store := claimFixture(t)
	submitWithSeverity(t, store, "inc-a", "P1")
	submitWithSeverity(t, store, "inc-b", "P2")

	depth, oldest, err := store.QueueStats(time.Now())
	if err != nil || depth != 2 || oldest <= 0 {
		t.Fatalf("depth=%d oldest=%v err=%v", depth, oldest, err)
	}
	// 领走一个后深度减一
	if _, err := store.ClaimJob("w", time.Now(), time.Minute); err != nil {
		t.Fatal(err)
	}
	depth, _, _ = store.QueueStats(time.Now())
	if depth != 1 {
		t.Fatalf("after claim depth=%d, want 1", depth)
	}
}
