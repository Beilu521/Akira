package app_test

// A08:CLI 与 HTTP 复用同一审批服务 —— schema2 报告可审批,
// 重复审批/越界的业务结果一致;证据不足给出明确原因。

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"akira-reference/internal/app"
	"akira-reference/internal/model"
	"akira-reference/internal/storage"
)

func approvalFixture(t *testing.T, payload string) (string, *app.PlatformService, *storage.SQLiteStore) {
	t.Helper()
	dir := t.TempDir()
	db := filepath.Join(dir, "akira.db")
	store, err := storage.OpenPlatform(db)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	inc := &model.Incident{ID: "inc-a08", SchemaVersion: 1, SourceID: "src", RuleID: "disk_full",
		Fingerprint: "fp", Severity: "P2", Title: "x", Count: 1, Status: model.IncidentQueued, Version: 1}
	if _, err := store.SubmitIncident(inc, "job-a08", 2*time.Second, time.Now()); err != nil {
		t.Fatal(err)
	}
	job, err := store.ClaimJob("owner", time.Now(), time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.CompleteJob(job.ID, "owner", job.Attempt, 2, payload); err != nil {
		t.Fatal(err)
	}
	return dir, app.NewPlatformService(store), store
}

func TestCLIApprovesSchema2Report(t *testing.T) {
	payload := `{"schema_version":2,"summary":"s","root_cause":"r","severity":"P2",` +
		`"evidence":[{"id":"ev-1","start_line":1,"end_line":1}],"actions":["清理","扩容"]}`
	dir, _, _ := approvalFixture(t, payload)
	action, err := app.GrantApprovalCLI(dir, "inc-a08", 1, "beilu", "note")
	if err != nil {
		t.Fatalf("CLI must approve schema2 report: %v", err)
	}
	if action != "扩容" {
		t.Fatalf("action=%q", action)
	}
}

func TestCLIAndHTTPApproveConflictIdentical(t *testing.T) {
	payload := `{"schema_version":2,"summary":"s","root_cause":"r","severity":"P2",` +
		`"evidence":[{"id":"ev-1","start_line":1,"end_line":1}],"actions":["清理"]}`
	dir, svc, _ := approvalFixture(t, payload)
	// CLI 先审批,HTTP 再审批同一动作 → 同样得到"already approved"冲突
	if _, err := app.GrantApprovalCLI(dir, "inc-a08", 0, "a", ""); err != nil {
		t.Fatal(err)
	}
	_, errHTTP := svc.Approve("inc-a08", 0, "b", "")
	_, errCLI := app.GrantApprovalCLI(dir, "inc-a08", 0, "b", "")
	if errHTTP == nil || errCLI == nil {
		t.Fatalf("both must reject duplicate: http=%v cli=%v", errHTTP, errCLI)
	}
	if errHTTP.Error() != errCLI.Error() {
		t.Fatalf("conflict messages differ: http=%q cli=%q", errHTTP, errCLI)
	}
	// 越界同样一致
	_, errHTTP = svc.Approve("inc-a08", 9, "b", "")
	_, errCLI = app.GrantApprovalCLI(dir, "inc-a08", 9, "b", "")
	if errHTTP == nil || errCLI == nil || errHTTP.Error() != errCLI.Error() {
		t.Fatalf("out-of-range mismatch: http=%v cli=%v", errHTTP, errCLI)
	}
}

func TestCLIApproveNoReportHasReason(t *testing.T) {
	dir := t.TempDir()
	store, err := storage.OpenPlatform(filepath.Join(dir, "akira.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	inc := &model.Incident{ID: "inc-no-report", SchemaVersion: 1, SourceID: "src", RuleID: "r",
		Fingerprint: "fp", Severity: "P2", Title: "x", Count: 1, Status: model.IncidentQueued, Version: 1}
	if _, err := store.SubmitIncident(inc, "job", 2*time.Second, time.Now()); err != nil {
		t.Fatal(err)
	}
	_, err = app.GrantApprovalCLI(dir, "inc-no-report", 0, "a", "")
	if err == nil || !strings.Contains(err.Error(), "report") {
		t.Fatalf("no-report must give clear reason, got %v", err)
	}
}
