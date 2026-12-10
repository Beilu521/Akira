package storage

// Incident/Job 持久层验收:迁移幂等、窗口归并、并发领取互斥、迟到结果拒绝、
// 租约恢复、库不可写时明确报错。

import (
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"akira-reference/internal/model"
)

func newJobStore(t *testing.T) *SQLiteStore {
	t.Helper()
	s, err := OpenPlatform(filepath.Join(t.TempDir(), "platform.db"))
	if err != nil {
		t.Fatalf("OpenPlatform: %v", err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func testIncident(id, symptom string) *model.Incident {
	return &model.Incident{
		ID:            id,
		SchemaVersion: model.IncidentSchemaVersion,
		SourceID:      "src-a",
		RuleID:        "disk_full",
		Fingerprint:   model.IncidentFingerprint("src-a", "disk_full", symptom),
		Severity:      "P2",
		Title:         symptom,
		Count:         1,
	}
}

func TestMigrationsIdempotent(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "p.db")
	for i := 0; i < 2; i++ {
		s, err := OpenPlatform(path)
		if err != nil {
			t.Fatalf("open #%d: %v", i, err)
		}
		var n int
		if err := s.db.QueryRow(`SELECT COUNT(*) FROM schema_migrations`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != len(migrations) {
			t.Fatalf("applied = %d, want %d", n, len(migrations))
		}
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

func TestSubmitMergesWithinWindow(t *testing.T) {
	s := newJobStore(t)
	now := time.Now()
	merged, err := s.SubmitIncident(testIncident("inc-1", "no space on /data"), "job-1", 2*time.Second, now)
	if err != nil || merged {
		t.Fatalf("first submit: merged=%v err=%v", merged, err)
	}
	// 同指纹、窗口内:归并,不建新 Job
	merged, err = s.SubmitIncident(testIncident("inc-1", "no space on /data"), "job-2", 2*time.Second, now.Add(1*time.Second))
	if err != nil || !merged {
		t.Fatalf("second submit: merged=%v err=%v", merged, err)
	}
	inc, err := s.GetIncident("inc-1")
	if err != nil {
		t.Fatal(err)
	}
	if inc.Count != 2 || inc.Version != 2 {
		t.Fatalf("count=%d version=%d, want 2/2", inc.Count, inc.Version)
	}
	if _, err := s.GetJob("job-2"); err == nil {
		t.Fatal("merged submit must not create a new job")
	}
	if _, err := s.GetJob("job-1"); err != nil {
		t.Fatalf("original job missing: %v", err)
	}
}

func TestSubmitNewIncidentOutsideWindow(t *testing.T) {
	s := newJobStore(t)
	now := time.Now()
	if _, err := s.SubmitIncident(testIncident("inc-1", "no space on /data"), "job-1", 2*time.Second, now); err != nil {
		t.Fatal(err)
	}
	merged, err := s.SubmitIncident(testIncident("inc-2", "no space on /data"), "job-2", 2*time.Second, now.Add(10*time.Second))
	if err != nil || merged {
		t.Fatalf("outside window: merged=%v err=%v", merged, err)
	}
	if _, err := s.GetJob("job-2"); err != nil {
		t.Fatalf("new window must create a job: %v", err)
	}
	if inc, err := s.GetIncident("inc-2"); err != nil || inc.Status != model.IncidentQueued {
		t.Fatalf("second incident missing: %+v err=%v", inc, err)
	}
}

// TestClaimJobExclusive 并发领取互斥:每个任务只被成功领取一次。
func TestClaimJobExclusive(t *testing.T) {
	s := newJobStore(t)
	now := time.Now()
	const jobs = 5
	for i := 0; i < jobs; i++ {
		inc := testIncident("inc-"+string(rune('a'+i)), "symptom-"+string(rune('a'+i)))
		if _, err := s.SubmitIncident(inc, "job-"+string(rune('a'+i)), 0, now); err != nil {
			t.Fatal(err)
		}
	}
	var mu sync.Mutex
	claimed := map[string]string{}
	var wg sync.WaitGroup
	for w := 0; w < 20; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for {
				job, err := s.ClaimJob("owner-x", now, 30*time.Second)
				if errors.Is(err, ErrNoJob) {
					return
				}
				if err != nil {
					t.Errorf("claim: %v", err)
					return
				}
				mu.Lock()
				if prev, ok := claimed[job.ID]; ok {
					t.Errorf("job %s claimed twice (%s and owner-%d)", job.ID, prev, w)
				}
				claimed[job.ID] = "owner"
				mu.Unlock()
				return
			}
		}(w)
	}
	wg.Wait()
	if len(claimed) != jobs {
		t.Fatalf("claimed %d jobs, want %d", len(claimed), jobs)
	}
}

func TestCompleteJobWritesReportAndStatus(t *testing.T) {
	s := newJobStore(t)
	now := time.Now()
	if _, err := s.SubmitIncident(testIncident("inc-1", "disk full"), "job-1", 0, now); err != nil {
		t.Fatal(err)
	}
	job, err := s.ClaimJob("owner-1", now, 30*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if job.Attempt != 1 {
		t.Fatalf("attempt = %d, want 1", job.Attempt)
	}
	payload := `{"summary":"ok"}`
	if err := s.CompleteJob(job.ID, "owner-1", job.Attempt, model.IncidentSchemaVersion, payload); err != nil {
		t.Fatalf("complete: %v", err)
	}
	got, err := s.LatestReportPayload(job.ID)
	if err != nil || got != payload {
		t.Fatalf("report payload = %q err=%v", got, err)
	}
	inc, _ := s.GetIncident("inc-1")
	if inc.Status != model.IncidentSucceeded {
		t.Fatalf("incident status = %q", inc.Status)
	}
	// 迟到的重复提交(相同 attempt)必须拒绝
	if err := s.CompleteJob(job.ID, "owner-1", job.Attempt, 1, payload); !errors.Is(err, ErrStaleResult) {
		t.Fatalf("duplicate complete err = %v, want ErrStaleResult", err)
	}
}

// TestCompleteJobStaleOwner 模拟旧 worker 迟到提交:owner/attempt 不符拒绝写入。
func TestCompleteJobStaleOwner(t *testing.T) {
	s := newJobStore(t)
	now := time.Now()
	_, _ = s.SubmitIncident(testIncident("inc-1", "disk full"), "job-1", 0, now)
	if _, err := s.ClaimJob("owner-1", now, 30*time.Second); err != nil {
		t.Fatal(err)
	}
	// owner 不符
	if err := s.CompleteJob("job-1", "owner-2", 1, 1, "{}"); !errors.Is(err, ErrStaleResult) {
		t.Fatalf("wrong owner err = %v", err)
	}
	// attempt 不符(旧 worker 的第 1 次尝试结果在重试后才到达)
	if err := s.CompleteJob("job-1", "owner-1", 0, 1, "{}"); !errors.Is(err, ErrStaleResult) {
		t.Fatalf("wrong attempt err = %v", err)
	}
	job, _ := s.GetJob("job-1")
	if job.State != model.JobRunning || job.Owner != "owner-1" {
		t.Fatalf("job mutated by stale submit: %+v", job)
	}
	if got, _ := s.LatestReportPayload("job-1"); got != "" {
		t.Fatalf("stale result wrote a report: %q", got)
	}
}

func TestFailJobRetryThenTerminal(t *testing.T) {
	s := newJobStore(t)
	now := time.Now()
	_, _ = s.SubmitIncident(testIncident("inc-1", "disk full"), "job-1", 0, now)
	const maxAttempts = 3

	// 第 1 次尝试失败,可重试 → retry_wait,backoff 后再排
	if _, err := s.ClaimJob("owner-1", now, 30*time.Second); err != nil {
		t.Fatal(err)
	}
	if err := s.FailJob("job-1", "owner-1", 1, "llm_500", true, 5*time.Second, maxAttempts, now); err != nil {
		t.Fatal(err)
	}
	job, _ := s.GetJob("job-1")
	if job.State != model.JobRetryWait || job.LastErrorCode != "llm_500" {
		t.Fatalf("after retryable fail: %+v", job)
	}
	// 未到期不可领取
	if _, err := s.ClaimJob("owner-2", now.Add(1*time.Second), 30*time.Second); !errors.Is(err, ErrNoJob) {
		t.Fatalf("due job claimed early: %v", err)
	}
	// 到期领取,attempt 递增
	job, err := s.ClaimJob("owner-2", now.Add(6*time.Second), 30*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if job.Attempt != 2 {
		t.Fatalf("attempt = %d, want 2", job.Attempt)
	}
	// 第 2 次尝试仍在预算内 → 再次 retry_wait
	if err := s.FailJob("job-1", "owner-2", 2, "llm_500", true, 5*time.Second, maxAttempts, now); err != nil {
		t.Fatal(err)
	}
	job, _ = s.GetJob("job-1")
	if job.State != model.JobRetryWait {
		t.Fatalf("attempt-2 state = %q, want retry_wait", job.State)
	}
	// 第 3 次尝试 = 最大尝试次数,失败即 failed 终态
	job, err = s.ClaimJob("owner-3", now.Add(12*time.Second), 30*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if job.Attempt != 3 {
		t.Fatalf("attempt = %d, want 3", job.Attempt)
	}
	if err := s.FailJob("job-1", "owner-3", 3, "llm_500", true, 5*time.Second, maxAttempts, now); err != nil {
		t.Fatal(err)
	}
	job, _ = s.GetJob("job-1")
	if job.State != model.JobFailed {
		t.Fatalf("terminal state = %q", job.State)
	}
	inc, _ := s.GetIncident("inc-1")
	if inc.Status != model.IncidentFailed {
		t.Fatalf("incident status = %q", inc.Status)
	}
}

func TestFailJobNonRetryableIsTerminal(t *testing.T) {
	s := newJobStore(t)
	now := time.Now()
	_, _ = s.SubmitIncident(testIncident("inc-1", "disk full"), "job-1", 0, now)
	if _, err := s.ClaimJob("owner-1", now, 30*time.Second); err != nil {
		t.Fatal(err)
	}
	if err := s.FailJob("job-1", "owner-1", 1, "policy_denied", false, time.Second, 3, now); err != nil {
		t.Fatal(err)
	}
	job, _ := s.GetJob("job-1")
	if job.State != model.JobFailed {
		t.Fatalf("non-retryable must be terminal, got %q", job.State)
	}
}

func TestRecoverExpiredLeases(t *testing.T) {
	s := newJobStore(t)
	now := time.Now()
	_, _ = s.SubmitIncident(testIncident("inc-1", "disk full"), "job-1", 0, now)
	if _, err := s.ClaimJob("owner-1", now, 200*time.Millisecond); err != nil {
		t.Fatal(err)
	}
	// 租约未过期不回收
	if n, _ := s.RecoverExpiredLeases(now.Add(100 * time.Millisecond)); n != 0 {
		t.Fatalf("recovered %d before expiry", n)
	}
	n, err := s.RecoverExpiredLeases(now.Add(300 * time.Millisecond))
	if err != nil || n != 1 {
		t.Fatalf("recovered = %d err=%v, want 1", n, err)
	}
	job, _ := s.GetJob("job-1")
	if job.State != model.JobQueued || job.Owner != "" {
		t.Fatalf("after recover: %+v", job)
	}
}

// TestDBClosedFailsLoudly 数据库不可写时不能宣称任务已接收。
func TestDBClosedFailsLoudly(t *testing.T) {
	s := newJobStore(t)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	_, err := s.SubmitIncident(testIncident("inc-1", "disk full"), "job-1", 0, time.Now())
	if err == nil {
		t.Fatal("submit to closed DB must fail")
	}
}

func TestCancelOwnerJobs(t *testing.T) {
	s := newJobStore(t)
	now := time.Now()
	_, _ = s.SubmitIncident(testIncident("inc-1", "disk full"), "job-1", 0, now)
	if _, err := s.ClaimJob("owner-1", now, 30*time.Second); err != nil {
		t.Fatal(err)
	}
	n, err := s.CancelOwnerJobs("owner-1")
	if err != nil || n != 1 {
		t.Fatalf("canceled = %d err=%v", n, err)
	}
	job, _ := s.GetJob("job-1")
	if job.State != model.JobCanceled {
		t.Fatalf("job state = %q", job.State)
	}
	inc, _ := s.GetIncident("inc-1")
	if inc.Status != model.IncidentCanceled {
		t.Fatalf("incident status = %q", inc.Status)
	}
}

// TestNeedsReviewJob 伪造证据路径:受限副本 + validation 标记,任务与事件 needs_review。
func TestNeedsReviewJob(t *testing.T) {
	s := newJobStore(t)
	now := time.Now()
	_, _ = s.SubmitIncident(testIncident("inc-1", "disk full"), "job-1", 0, now)
	if _, err := s.ClaimJob("owner-1", now, 30*time.Second); err != nil {
		t.Fatal(err)
	}
	payload := `{"summary":"磁盘写满","evidence":["ev-forged"]}`
	if err := s.NeedsReviewJob("job-1", "owner-1", 1, payload, "evidence[0] 引用未知证据"); err != nil {
		t.Fatal(err)
	}
	job, _ := s.GetJob("job-1")
	if job.State != model.JobNeedsReview || job.LastErrorCode != "report_validation_failed" {
		t.Fatalf("job = %+v", job)
	}
	inc, _ := s.GetIncident("inc-1")
	if inc.Status != model.IncidentNeedsReview {
		t.Fatalf("incident status = %q", inc.Status)
	}
	got, err := s.LatestReportByIncident("inc-1")
	if err != nil || got != payload {
		t.Fatalf("restricted copy = %q err=%v", got, err)
	}
	// 迟到提交仍被拒绝
	if err := s.NeedsReviewJob("job-1", "owner-1", 1, payload, "x"); !errors.Is(err, ErrStaleResult) {
		t.Fatalf("duplicate needs_review err = %v", err)
	}
}
