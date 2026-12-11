package app_test

// 任务2 验收:快照绑定持久任务 —— 自定义文件名 OOM 场景。
// 必须断言:Job.SnapshotID 非空、manifest 存在、快照内容为 OOMKilled 且无磁盘内容、
// 原文件改写不影响已发布快照、K8s 来源走文本快照、无快照任务 evidence_missing 终态。

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"akira-reference/internal/app"
	"akira-reference/internal/evidence"
	"akira-reference/internal/model"
	"akira-reference/internal/storage"
)

const oomLog = "2026-12-11 08:00:01 ERROR [k8s] pod oom-service-7d9f killed: OOMKilled\n"

func snapshotPathFor(dataDir, snapshotID string) string {
	return filepath.Join(dataDir, "evidence", snapshotID)
}

// TestEvidencePipelineBindsSnapshot 真实入口(StartRuntime)下提交 → 任务绑定专属快照。
func TestEvidencePipelineBindsSnapshot(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "app.log"), []byte(oomLog), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := writePlatformConfig(t, root, true) // watch ../app.log → root/app.log
	dataDir := cfg.DataDir()

	rt, err := app.StartRuntime(cfg, app.Credentials{})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { _ = rt.Run(context.Background()); close(done) }()

	snapID := waitJobWithSnapshot(t, dataDir, 10*time.Second)
	_ = app.RequestStop(dataDir)
	<-done

	// manifest 存在;快照内容为 OOM 场景,无磁盘内容
	manifest := filepath.Join(snapshotPathFor(dataDir, snapID), "manifest.json")
	if _, err := os.Stat(manifest); err != nil {
		t.Fatalf("manifest missing: %v", err)
	}
	set, err := evidence.LoadSet(filepath.Join(dataDir, "evidence"), snapID)
	if err != nil {
		t.Fatal(err)
	}
	item := set.Items()[0]
	snapFile := filepath.Join(snapshotPathFor(dataDir, snapID), item.RelativePath)
	data, err := os.ReadFile(snapFile)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "OOMKilled") || strings.Contains(string(data), "no space") {
		t.Fatalf("snapshot content wrong: %q", string(data))
	}

	// 原文件改写不影响已发布快照(不可变)
	if err := os.WriteFile(filepath.Join(root, "app.log"), []byte("modified after capture\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	data2, err := os.ReadFile(snapFile)
	if err != nil {
		t.Fatal(err)
	}
	if string(data2) != string(data) {
		t.Fatal("snapshot content must not change after source modification")
	}

	// 重启后仍可 LoadSet
	if _, err := evidence.LoadSet(filepath.Join(dataDir, "evidence"), snapID); err != nil {
		t.Fatalf("LoadSet after stop: %v", err)
	}
}

// TestEvidencePipelineK8sSourceCaptureBytes K8s 来源走 CaptureBytes;禁止对 k8s:// 字符串 os.Open。
func TestEvidencePipelineK8sSourceCaptureBytes(t *testing.T) {
	dir := t.TempDir()
	svc := &app.EvidenceService{Root: filepath.Join(dir, "evidence")}
	set, cleanup, err := svc.CaptureForSource("k8s://prod", []string{
		"K8S pod=oom-1 container terminated reason=OOMKilled exitCode=137",
		"K8S event object=oom-1.1 reason=BackOff",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	if set.Items()[0].Source != "k8s://prod" || set.Items()[0].Lines != 2 {
		t.Fatalf("item = %+v", set.Items()[0])
	}
	ref, err := set.MakeRef(set.Items()[0].EvidenceID, 1, 1)
	if err != nil || !strings.Contains(ref.Excerpt, "OOMKilled") {
		t.Fatalf("ref = %+v err=%v", ref, err)
	}
	if err := set.Verify(ref); err != nil {
		t.Fatal(err)
	}
	// 空收集文本拒绝发布
	if _, _, err := svc.CaptureForSource("k8s://prod", nil); err == nil {
		t.Fatal("empty k8s text must be rejected")
	}
}

// TestEvidenceMissingTerminal 旧路径(无快照绑定)的任务不伪造成功:evidence_missing 终态。
func TestEvidenceMissingTerminal(t *testing.T) {
	store, err := storage.OpenPlatform(filepath.Join(t.TempDir(), "p.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	inc := &model.Incident{
		ID: "inc-legacy", SchemaVersion: 1, SourceID: "src", RuleID: "oom",
		Fingerprint: "fp-legacy", Severity: "P2", Title: "legacy",
		FirstSeenMS: 1, LastSeenMS: 2, Count: 1, Status: model.IncidentQueued, Version: 1,
	}
	if _, err := store.SubmitIncident(inc, "job-legacy", 0, time.Now()); err != nil {
		t.Fatal(err)
	}
	eng := mustEngine(t)
	s := app.NewScheduler(store, eng, testSchedulerConfig(1, 4, 30*time.Second, 50*time.Millisecond))
	runSchedulerFor(t, s, 1500*time.Millisecond)

	job, err := store.GetJob("job-legacy")
	if err != nil {
		t.Fatal(err)
	}
	if job.State != model.JobFailed || job.LastErrorCode != "evidence_missing" {
		t.Fatalf("job = %+v, want failed/evidence_missing", job)
	}
	incNow, _ := store.GetIncident("inc-legacy")
	if incNow.Status != model.IncidentFailed {
		t.Fatalf("incident status = %q", incNow.Status)
	}
}

// TestConcurrentSourcesDifferentSnapshots 不同来源并发提交 → 各自绑定不同快照,内容互不交叉。
func TestConcurrentSourcesDifferentSnapshots(t *testing.T) {
	dir := t.TempDir()
	fileA := filepath.Join(dir, "oom-a.log")
	fileB := filepath.Join(dir, "disk-b.log")
	if err := os.WriteFile(fileA, []byte(oomLog), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fileB, []byte("2026-12-11 08:00:05 ERROR [disk] no space left on device\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	store, err := storage.OpenPlatform(filepath.Join(dir, "p.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	eng := mustEngine(t)
	s := app.NewScheduler(store, eng, testSchedulerConfig(2, 8, 30*time.Second, 50*time.Millisecond))
	idA, _, err := s.SubmitAlert(diskFullAlert("oom", "OOMKilled"), nil)
	_ = idA
	// 注意:SubmitAlert 以 a.File 为快照来源;直接构造两个不同来源的告警
	alertA := diskFullAlert("oom", "OOMKilled")
	alertA.File = fileA
	alertB := diskFullAlert("disk_full", "no space left on device")
	alertB.File = fileB
	if _, _, err := s.SubmitAlert(alertA, nil); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.SubmitAlert(alertB, nil); err != nil {
		t.Fatal(err)
	}
	runSchedulerFor(t, s, 2*time.Second)

	jobs, err := store.RecentJobs(5)
	if err != nil || len(jobs) < 2 {
		t.Fatalf("jobs = %v err=%v", jobs, err)
	}
	if jobs[0].SnapshotID == jobs[1].SnapshotID {
		t.Fatal("distinct sources must bind distinct snapshots")
	}
	svc := &app.EvidenceService{Root: testSchedulerConfig(1, 1, time.Second, time.Second).EvidenceRoot}
	for _, j := range jobs {
		set, err := svc.Load(j.SnapshotID)
		if err != nil {
			t.Fatalf("load %s: %v", j.SnapshotID, err)
		}
		raw, err := os.ReadFile(filepath.Join(set.Root, set.Items()[0].RelativePath))
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(raw), "no space") && strings.Contains(string(raw), "OOMKilled") {
			t.Fatal("snapshots must not cross-contaminate")
		}
	}
}

func waitJobWithSnapshot(t *testing.T, dataDir string, d time.Duration) string {
	t.Helper()
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		store, err := storage.OpenPlatform(filepath.Join(dataDir, "akira.db"))
		if err == nil {
			jobs, err := store.RecentJobs(5)
			_ = store.Close()
			if err == nil && len(jobs) > 0 && jobs[0].SnapshotID != "" {
				return jobs[0].SnapshotID
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("no job with snapshot binding within %s", d)
	return ""
}
