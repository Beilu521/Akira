package app_test

// B12:复核后重试 —— 同快照保留证据版本、重新采证产生新版本、状态守卫与并发去重。

import (
	"path/filepath"
	"sync"
	"testing"
	"time"

	"akira-reference/internal/app"
	"akira-reference/internal/model"
	"akira-reference/internal/storage"
)

func needsReviewFixture(t *testing.T) (*storage.SQLiteStore, string, string) {
	t.Helper()
	store, err := storage.OpenPlatform(filepath.Join(t.TempDir(), "p.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	inc := &model.Incident{ID: "inc-retry", SchemaVersion: 1, SourceID: "src", RuleID: "r",
		Fingerprint: "fp", Severity: "P2", Title: "x", Count: 1, Status: model.IncidentQueued, Version: 1}
	if _, err := store.SubmitIncidentWithSnapshot(inc, "job-retry", "evs-old0000000001", 2*time.Second, time.Now()); err != nil {
		t.Fatal(err)
	}
	job, err := store.ClaimJob("owner", time.Now(), time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.NeedsReviewJob(job.ID, "owner", job.Attempt, `{}`, "reason"); err != nil {
		t.Fatal(err)
	}
	return store, job.ID, inc.ID
}

func TestB12SameSnapshotRetry(t *testing.T) {
	store, jobID, incID := needsReviewFixture(t)
	if err := app.NewPlatformService(store).RetryIncident(incID, "", "op"); err != nil {
		t.Fatal(err)
	}
	job, _ := store.GetJob(jobID)
	if job.State != model.JobQueued || job.SnapshotID != "evs-old0000000001" {
		t.Fatalf("same-snapshot retry changed evidence: %+v", job)
	}
	inc, _ := store.GetIncident(incID)
	if inc.Status != model.IncidentQueued {
		t.Fatalf("incident not requeued: %s", inc.Status)
	}
}

func TestB12RecollectChangesSnapshot(t *testing.T) {
	store, jobID, incID := needsReviewFixture(t)
	if err := app.NewPlatformService(store).RetryIncident(incID, "evs-new0000000002", "op"); err != nil {
		t.Fatal(err)
	}
	job, _ := store.GetJob(jobID)
	if job.SnapshotID != "evs-new0000000002" || job.State != model.JobQueued {
		t.Fatalf("recollect must bind new snapshot: %+v", job)
	}
}

func TestB12RetryConcurrentOnlyOnce(t *testing.T) {
	store, jobID, incID := needsReviewFixture(t)
	var wg sync.WaitGroup
	errs := make(chan error, 4)
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs <- app.NewPlatformService(store).RetryIncident(incID, "", "op")
		}()
	}
	wg.Wait()
	close(errs)
	ok, rejected := 0, 0
	for err := range errs {
		if err == nil {
			ok++
		} else {
			rejected++
		}
	}
	if ok != 1 || rejected != 3 {
		t.Fatalf("concurrent retry: ok=%d rejected=%d", ok, rejected)
	}
	job, _ := store.GetJob(jobID)
	if job.State != model.JobQueued {
		t.Fatalf("job state = %s", job.State)
	}
}

func TestB12RunningJobCannotRetry(t *testing.T) {
	store, err := storage.OpenPlatform(filepath.Join(t.TempDir(), "p.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	inc := &model.Incident{ID: "inc-run", SchemaVersion: 1, SourceID: "s", RuleID: "r",
		Fingerprint: "fp", Severity: "P2", Title: "x", Count: 1, Status: model.IncidentQueued, Version: 1}
	if _, err := store.SubmitIncidentWithSnapshot(inc, "job-run", "evs-x", 2*time.Second, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := store.ClaimJob("owner", time.Now(), time.Minute); err != nil {
		t.Fatal(err)
	}
	if err := store.RetryJob("job-run", "", time.Now()); err == nil {
		t.Fatal("running job must not be retryable")
	}
}
