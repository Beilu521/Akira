package app_test

// B03:调度租约与有序关停 —— 两 worker 争抢同一任务只执行一次;
// 迟到写回被拒;关停后不再接收新任务且后台循环退出。

import (
	"context"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"akira-reference/internal/app"
	"akira-reference/internal/diagnosis"
	"akira-reference/internal/llm"
	"akira-reference/internal/model"
	"akira-reference/internal/storage"
)

type countingEngineLLM struct {
	calls atomic.Int64
	inner diagnosis.LLM
}

func (c *countingEngineLLM) Chat(ctx context.Context, msgs []llm.Message, tools []llm.ToolDefinition) (llm.LLMReply, error) {
	c.calls.Add(1)
	return c.inner.Chat(ctx, msgs, tools)
}

func TestB03TwoWorkersClaimOneJobOnce(t *testing.T) {
	store, err := storage.OpenPlatform(filepath.Join(t.TempDir(), "p.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	eng := mustEngine(t)
	counter := &countingEngineLLM{inner: eng.LLM}
	eng.LLM = counter
	// 两个 worker 争抢;只有一个任务在库里
	cfg := testSchedulerConfig(2, 4, 5*time.Second, 30*time.Millisecond)
	s := app.NewScheduler(store, eng, cfg)
	if _, _, err := s.SubmitAlert(diskFullAlert("disk_full", "no space left on device"), nil); err != nil {
		t.Fatal(err)
	}
	runSchedulerFor(t, s, 1500*time.Millisecond)

	jobs, _ := store.RecentJobs(10)
	if len(jobs) != 1 || jobs[0].State != model.JobSucceeded {
		t.Fatalf("job must be executed once to succeeded: %+v", jobs)
	}
	if n := counter.calls.Load(); n > 8 {
		t.Fatalf("single job triggered %d LLM calls (possible duplicate execution)", n)
	}
}

func TestB03StaleOwnerWriteRejected(t *testing.T) {
	store, err := storage.OpenPlatform(filepath.Join(t.TempDir(), "p.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	inc := &model.Incident{ID: "inc-stale", SchemaVersion: 1, SourceID: "src", RuleID: "r",
		Fingerprint: "fp-stale", Severity: "P2", Title: "x", Count: 1, Status: model.IncidentQueued, Version: 1}
	if _, err := store.SubmitIncident(inc, "job-stale", 2*time.Second, time.Now()); err != nil {
		t.Fatal(err)
	}
	job, err := store.ClaimJob("owner-1", time.Now(), 10*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	// 租约过期 → 被新 owner 接管并 attempt+1
	time.Sleep(20 * time.Millisecond)
	if _, err := store.RecoverExpiredLeases(time.Now()); err != nil {
		t.Fatal(err)
	}
	job2, err := store.ClaimJob("owner-2", time.Now(), time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if job2.Attempt <= job.Attempt {
		t.Fatalf("attempt not advanced: %d -> %d", job.Attempt, job2.Attempt)
	}
	// 旧 owner 的迟到成功写回必须被拒
	if err := store.CompleteJob(job.ID, "owner-1", job.Attempt, 1, `{"summary":"stale"}`); err == nil {
		t.Fatal("stale owner write must be rejected")
	}
	got, _ := store.GetJob(job.ID)
	if got.Owner != "owner-2" || got.State != model.JobRunning {
		t.Fatalf("stale write corrupted current job: %+v", got)
	}
}
