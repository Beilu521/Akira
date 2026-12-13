package app_test

// F04 收尾回放:同一个 Lite 数据目录,先成功诊断(OOM)再待复核(自由文本),
// 两者共存、报告各就各位 —— 收尾冻结前的最终回放验收。

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"akira-reference/internal/app"
	"akira-reference/internal/diagnosis"
	"akira-reference/internal/evidence"
	"akira-reference/internal/model"
	"akira-reference/internal/storage"
)

func TestFinalReplaySuccessThenNeedsReviewInSameDataDir(t *testing.T) {
	dir := t.TempDir() // 同一个 Lite 数据目录
	store, err := storage.OpenPlatform(filepath.Join(dir, "akira.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	cfg := testSchedulerConfig(1, 4, 30*time.Second, 30*time.Millisecond)

	// 第一次回放:合规 OOM 草稿(走真实快照取证)→ succeeded
	s1 := app.NewScheduler(store, mustEngine(t), cfg)
	okID, _, err := s1.SubmitAlert(diskFullAlert("oom", "pod web-1 OOMKilled"), nil)
	if err != nil {
		t.Fatal(err)
	}
	runSchedulerFor(t, s1, 1200*time.Millisecond)
	okInc, err := store.GetIncident(okID)
	if err != nil {
		t.Fatal(err)
	}
	if okInc.Status != model.IncidentSucceeded {
		t.Fatalf("replay#1 status=%q, want succeeded", okInc.Status)
	}
	okJobs, _ := store.RecentJobs(10)
	var okJob, okSnap string
	for _, j := range okJobs {
		if j.IncidentID == okID {
			okJob, okSnap = j.ID, j.SnapshotID
		}
	}
	if okJob == "" || okSnap == "" {
		t.Fatalf("replay#1 job=%q snapshot=%q", okJob, okSnap)
	}
	okPayload, _ := store.LatestReportByIncident(okID)
	var v2 diagnosis.ReportV2
	if err := json.Unmarshal([]byte(okPayload), &v2); err != nil || v2.SchemaVersion != 2 || len(v2.Evidence) == 0 {
		t.Fatalf("replay#1 report invalid: %v", err)
	}
	// 引用可由绑定快照重算(EvidenceRoot 与调度器一致)
	set, err := evidence.LoadSet(cfg.EvidenceRoot, okSnap)
	if err != nil {
		t.Fatal(err)
	}
	for _, ref := range v2.Evidence {
		if err := set.Verify(ref); err != nil {
			t.Fatalf("replay#1 ref not verifiable: %v", err)
		}
	}

	// 第二次回放:模型伪造引用 → 校验失败 needs_review(同一数据目录)
	eng := mustEngine(t)
	eng.LLM = forgedDraftLLM{}
	cfg2 := cfg
	cfg2.Mode = "react" // 与既有伪造场景一致:react 直出报告,不走 plan 回落
	s2 := app.NewScheduler(store, eng, cfg2)
	badID, _, err := s2.SubmitAlert(diskFullAlert("cert_expired", "x509 certificate has expired"), nil)
	if err != nil {
		t.Fatal(err)
	}
	runSchedulerFor(t, s2, 1200*time.Millisecond)
	badInc, _ := store.GetIncident(badID)
	if badInc.Status != model.IncidentNeedsReview {
		badJobs2, _ := store.RecentJobs(10)
		code := ""
		for _, j := range badJobs2 {
			if j.IncidentID == badID {
				code = j.LastErrorCode
			}
		}
		t.Fatalf("replay#2 status=%q code=%s", badInc.Status, code)
	}
	badJobs, _ := store.RecentJobs(10)
	var badJob string
	for _, j := range badJobs {
		if j.IncidentID == badID {
			badJob = j.ID
		}
	}
	badPayload, _ := store.LatestReportByIncident(badID)
	var reason struct {
		Status string `json:"status"`
		Reason string `json:"reason"`
	}
	if err := json.Unmarshal([]byte(badPayload), &reason); err != nil {
		t.Fatalf("replay#2 payload unparsable: %v", err)
	}
	if reason.Status != model.IncidentNeedsReview || reason.Reason != "report_validation_failed" {
		t.Fatalf("replay#2 review = %+v", reason)
	}

	// 终局断言:两种终态在同一库共存,身份可追溯
	t.Logf("回放账本: 成功 incident=%s job=%s snapshot=%s (schema2 %d 条引用) | 待复核 incident=%s job=%s reason=%s",
		okID, okJob, okSnap, len(v2.Evidence), badID, badJob, reason.Reason)
	if okID == badID || okJob == badJob {
		t.Fatal("two incidents must be independent")
	}
	if !strings.Contains(okPayload, `"schema_version":2`) {
		t.Fatal("success report must stay schema2")
	}
}
