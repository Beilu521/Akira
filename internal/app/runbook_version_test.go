package app_test

// C03:报告可看本次使用的 Runbook 版本(命中可执行 runbook 时 RunbookID 非空)。

import (
	"context"
	"testing"

	"akira-reference/internal/app"
	"akira-reference/internal/diagnosis"
	"akira-reference/internal/evidence"
	"akira-reference/internal/executor"
	"akira-reference/internal/model"
)

func TestC03ReportCarriesRunbookVersion(t *testing.T) {
	dir := t.TempDir()
	set, err := evidence.CaptureBytes("rb", "app.log", []byte(
		"line-1 ok\nline-2 ERROR no space left on device\nline-3 ok\n"), dir)
	if err != nil {
		t.Fatal(err)
	}
	eng, _, err := app.Assemble(app.AssembleOptions{LLMMode: "mock", ExecMode: "mock", EvidenceDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	jobEng, err := app.BuildJobEngine(eng, model.Job{}, set, executor.NativeExecutor{}, "")
	if err != nil {
		t.Fatal(err)
	}
	res, _, err := jobEng.Diagnose(context.Background(), "workflow",
		diagnosis.Alert{ID: "disk-full", Title: "disk write failed: no space left on device on /data", Severity: "P2"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Draft == nil || res.Draft.RunbookID == "" {
		t.Fatalf("draft must carry the runbook version used: mode=%s draft=%+v", res.Mode, res.Draft)
	}
	if res.Mode != "workflow" {
		t.Fatalf("expected workflow hit, got %s", res.Mode)
	}
}
