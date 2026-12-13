package app_test

// F01 端到端:大日志 from_start 回放,触发行在文件头部 ——
// 修复前实时流 LineNo=0 退化为尾部窗口,快照只含尾部噪声,不含触发行;
// 修复后 watcher 提供触发行字节偏移,窗口对准触发行。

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

func TestF01WindowCoversTriggerLineInBigFile(t *testing.T) {
	if testing.Short() {
		t.Skip("short mode")
	}
	root := t.TempDir()
	logPath := filepath.Join(root, "big.log")
	head := "2026-12-13 09:00:00 INFO [api] boot ok\n" +
		"2026-12-13 09:00:01 ERROR [app] pod web-1 OOMKilled\n"
	// 触发行(第二行)的起始字节偏移 = 第一行长度(F01 锚点是行起点)
	triggerOffset := int64(strings.Index(head, "\n")) + 1
	// 触发行后接 10MiB 噪声:分块追赶期间文件远大于窗口,旧行为会取尾部
	noise := strings.Repeat("2026-12-13 09:10:00 INFO [api] noise\n", 300000) // ≈11MiB
	if err := os.WriteFile(logPath, []byte(head+noise), 0o644); err != nil {
		t.Fatal(err)
	}

	cfgText := "mode: lite\nstorage:\n  path: " + filepath.Join(root, "data", "akira.db") + "\n" +
		"watch:\n  paths: [" + logPath + "]\n  from_start: true\n  poll_interval_ms: 50\n"
	cfgPath := filepath.Join(root, "platform.yaml")
	if err := os.WriteFile(cfgPath, []byte(cfgText), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := app.LoadConfig(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	rt, err := app.StartRuntime(cfg, app.Credentials{})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = rt.Run(ctx); close(done) }()

	deadline := time.Now().Add(30 * time.Second)
	var state string
	for time.Now().Before(deadline) {
		store, e := storage.OpenPlatform(filepath.Join(cfg.DataDir(), "akira.db"))
		if e == nil {
			jobs, je := store.RecentJobs(5)
			_ = store.Close()
			if je == nil {
				for _, j := range jobs {
					if j.SnapshotID != "" &&
						(j.State == model.JobSucceeded || j.State == model.JobNeedsReview || j.State == model.JobFailed) {
						state, _ = j.State, j.SnapshotID
						break
					}
				}
			}
		}
		if state != "" {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	cancel()
	<-done
	if state == "" {
		t.Fatal("job never reached a terminal state")
	}

	// 快照含触发行原文,窗口元信息标明锚点与覆盖
	store, err := storage.OpenPlatform(filepath.Join(cfg.DataDir(), "akira.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	jobs, _ := store.RecentJobs(5)
	var snapID string
	for _, j := range jobs {
		if j.SnapshotID != "" {
			snapID = j.SnapshotID
		}
	}
	if snapID == "" {
		t.Fatal("no snapshot")
	}
	if state != model.JobSucceeded {
		payload, _ := store.LatestReportByIncident(jobs[0].IncidentID)
		t.Fatalf("job state = %q code=%s payload=%s", state, jobs[0].LastErrorCode, payload[:min(len(payload), 600)])
	}
	set, err := evidence.LoadSet(filepath.Join(cfg.DataDir(), "evidence"), snapID)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(set.Root, set.Items()[0].RelativePath))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "OOMKilled") {
		t.Fatalf("snapshot lost the trigger line (window not anchored): %s", raw[:min(len(raw), 400)])
	}
	w, ok := evidence.WindowMeta(set.Items()[0].Source)
	if !ok || w.AnchorByte != triggerOffset || w.Covered != "yes" || w.Direction != "both" {
		t.Fatalf("window meta wrong: source=%s parsed=%+v ok=%v wantAnchor=%d", set.Items()[0].Source, w, ok, triggerOffset)
	}
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}
