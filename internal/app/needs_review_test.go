package app_test

// 任务5 验收(调度主链路):草稿协议 → gate 校验 → schema_version=2;
// 伪造引用 → needs_review(受限副本),不再依赖手工注入的校验器。

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"akira-reference/internal/app"
	"akira-reference/internal/diagnosis"
	"akira-reference/internal/llm"
	"akira-reference/internal/model"
	"akira-reference/internal/storage"
)

// forgedDraftLLM 输出携带伪造证据 ID 的草稿协议报告。
type forgedDraftLLM struct{}

func (forgedDraftLLM) Chat(ctx context.Context, msgs []llm.Message, tools []llm.ToolDefinition) (llm.LLMReply, error) {
	return llm.LLMReply{Content: `{"summary":"磁盘写满","root_cause":"写入失败","severity":"P2",` +
		`"evidence":[{"id":"ev-00000000000000ff","start_line":1,"end_line":1}],"actions":["清理磁盘"]}`}, nil
}

// TestSchedulerNeedsReviewOnForgedDraft 主入口上的伪造引用被拒绝:needs_review + 受限副本。
func TestSchedulerNeedsReviewOnForgedDraft(t *testing.T) {
	store, err := storage.OpenPlatform(filepath.Join(t.TempDir(), "p.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	eng := &diagnosis.Engine{LLM: forgedDraftLLM{}, Toolbox: diagnosis.NewToolbox(), MaxSteps: 4}
	cfg := testSchedulerConfig(1, 4, 30*time.Second, time.Second)
	cfg.Mode = "react"
	s := app.NewScheduler(store, eng, cfg)

	id, _, err := s.SubmitAlert(diskFullAlert("disk_full", "write /data: no space left on device"), nil)
	if err != nil {
		t.Fatal(err)
	}
	runSchedulerFor(t, s, 1500*time.Millisecond)

	inc, err := store.GetIncident(id)
	if err != nil {
		t.Fatal(err)
	}
	if inc.Status != model.IncidentNeedsReview {
		t.Fatalf("incident status = %q, want needs_review", inc.Status)
	}
	payload, err := store.LatestReportByIncident(id)
	if err != nil || payload == "" {
		t.Fatalf("restricted copy missing: %q err=%v", payload, err)
	}
	if !strings.Contains(payload, "ev-00000000000000ff") {
		t.Fatalf("restricted copy lost original request: %q", payload)
	}
	if !strings.Contains(payload, "issues") {
		t.Fatalf("restricted copy missing issues: %q", payload)
	}
}

// TestSchedulerSchema2ReportOnMainPath 主链路:mock 草稿协议 → succeeded,
// 报告 schema_version=2 且引用可由快照重新生成。
func TestSchedulerSchema2ReportOnMainPath(t *testing.T) {
	store, err := storage.OpenPlatform(filepath.Join(t.TempDir(), "p.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	eng := mustEngine(t) // mock LLM:草稿协议 + 真实快照取证
	cfg := testSchedulerConfig(1, 4, 30*time.Second, time.Second)
	cfg.Mode = "workflow"
	s := app.NewScheduler(store, eng, cfg)

	id, _, err := s.SubmitAlert(diskFullAlert("disk_full", "write /data: no space left on device"), nil)
	if err != nil {
		t.Fatal(err)
	}
	runSchedulerFor(t, s, 1500*time.Millisecond)

	inc, _ := store.GetIncident(id)
	if inc.Status != model.IncidentSucceeded {
		t.Fatalf("incident status = %q, want succeeded", inc.Status)
	}
	payload, err := store.LatestReportByIncident(id)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(payload, `"schema_version":2`) || !strings.Contains(payload, `"evidence_ref"`) && !strings.Contains(payload, "start_line") {
		t.Fatalf("schema2 payload wrong: %q", payload)
	}
}
