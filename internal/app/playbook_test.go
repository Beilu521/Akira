package app_test

// D06:人工修复预案 —— 依据可核对、前置条件/影响/回滚来自 Runbook,
// 无证据时明确警告;审批拒绝不改变任何状态。

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"akira-reference/internal/app"
	"akira-reference/internal/model"
	"akira-reference/internal/storage"
)

func playbookFixture(t *testing.T, payload string) (*storage.SQLiteStore, *model.Incident) {
	t.Helper()
	store, err := storage.OpenPlatform(filepath.Join(t.TempDir(), "p.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	inc := &model.Incident{ID: "inc-pb", SchemaVersion: 1, SourceID: "src", RuleID: "disk_full",
		Fingerprint: "fp-pb", Severity: "P2", Title: "no space", Count: 1, Status: model.IncidentSucceeded, Version: 1}
	if _, err := store.SubmitIncident(inc, "job-pb", 2*time.Second, time.Now()); err != nil {
		t.Fatal(err)
	}
	job, _ := store.ClaimJob("owner", time.Now(), time.Minute)
	if err := store.CompleteJob(job.ID, "owner", job.Attempt, 2, payload); err != nil {
		t.Fatal(err)
	}
	return store, inc
}

func TestD06PlaybookHasEvidenceAndRunbookFields(t *testing.T) {
	payload := `{"schema_version":2,"summary":"磁盘写满","root_cause":"写入持续失败","severity":"P2",` +
		`"evidence":[{"id":"ev-1","start_line":2,"end_line":2}],"actions":["清理过期数据","扩容"],"runbook_id":"rb-disk-full"}`
	store, inc := playbookFixture(t, payload)
	got, err := store.LatestReportByIncident(inc.ID)
	if err != nil {
		t.Fatal(err)
	}
	out, err := app.RenderPlaybook(inc, got)
	if err != nil {
		t.Fatal(err)
	}
	for _, kw := range []string{
		"[依据]", "ev-1:2-2", // 依据引用可核对
		"[前置条件]", "[影响范围]", "[回滚步骤]", // Runbook 预案字段
		"清理过期数据", "#1 扩容", // 建议动作带编号
		"rb-disk-full",
	} {
		if !strings.Contains(out, kw) {
			t.Fatalf("playbook missing %q:\n%s", kw, out)
		}
	}
}

func TestD06PlaybookWarnsWithoutEvidenceOrRunbook(t *testing.T) {
	store, inc := playbookFixture(t, `{"schema_version":2,"summary":"s","root_cause":"r","severity":"P3","evidence":[],"actions":[]}`)
	got, _ := store.LatestReportByIncident(inc.ID)
	out, err := app.RenderPlaybook(inc, got)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "请先复核,不要直接执行") {
		t.Fatalf("no-evidence playbook must warn: %s", out)
	}
	if !strings.Contains(out, "未命中 Runbook") {
		t.Fatalf("missing runbook must be explicit: %s", out)
	}
}

func TestD06RejectedApprovalChangesNothing(t *testing.T) {
	// 拒绝/失败审批不产生任何状态变更:审批只记账(D06 交付的"只读诊断+记录审批"成品)
	payload := `{"schema_version":2,"summary":"s","root_cause":"r","severity":"P2","evidence":[],"actions":["清理"],"runbook_id":"rb-disk-full"}`
	store, inc := playbookFixture(t, payload)
	svc := app.NewPlatformService(store)
	if _, err := svc.Approve(inc.ID, 0, "a", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Approve(inc.ID, 0, "b", ""); err == nil {
		t.Fatal("duplicate approve must fail")
	}
	// 两次审批尝试后,事件状态保持 succeeded 不变
	got, _ := store.GetIncident(inc.ID)
	if got.Status != model.IncidentSucceeded {
		t.Fatalf("approval must not change incident status, got %s", got.Status)
	}
}

func TestIterEPlaybookHasDrillChecklist(t *testing.T) {
	// 演练核对段:按 Runbook Steps 的证据正则给出 dry-run 核对方法
	payload := `{"schema_version":2,"summary":"s","root_cause":"r","severity":"P2",` +
		`"evidence":[{"id":"ev-1","start_line":1,"end_line":1}],"actions":["清理"],"runbook_id":"rb-disk-full"}`
	store, inc := playbookFixture(t, payload)
	got, _ := store.LatestReportByIncident(inc.ID)
	out, err := app.RenderPlaybook(inc, got)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "[演练核对]") {
		t.Fatalf("missing drill checklist: %s", out)
	}
	if !strings.Contains(out, "证据正则") || !strings.Contains(out, "dry-run") {
		t.Fatalf("drill checklist lacks verification method: %s", out)
	}
}

func TestIterECheckPlaybook(t *testing.T) {
	// 完整预案(rb-disk-full 三字段+证据+动作)零缺失
	good := `{"schema_version":2,"summary":"s","root_cause":"r","severity":"P2",` +
		`"evidence":[{"id":"ev-1","start_line":1,"end_line":1}],"actions":["清理"],"runbook_id":"rb-disk-full"}`
	store, inc := playbookFixture(t, good)
	got, _ := store.LatestReportByIncident(inc.ID)
	if missing := app.CheckPlaybook(inc, got); len(missing) != 0 {
		t.Fatalf("complete playbook has missing: %v", missing)
	}
	// 残缺预案(无证据/无动作/未命中 runbook)逐项报缺失
	bad := `{"schema_version":2,"summary":"","root_cause":"","severity":"P3","evidence":[],"actions":[]}`
	if missing := app.CheckPlaybook(inc, bad); len(missing) < 3 {
		t.Fatalf("incomplete playbook must report missing items: %v", missing)
	}
}
