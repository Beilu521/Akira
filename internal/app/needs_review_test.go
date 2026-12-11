package app_test

// 阶段5验收补充:伪造证据 → needs_review(受限副本保留,事件终态 needs_review)。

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

// forgedReportLLM 直接返回携带伪造证据 ID 的报告。
type forgedReportLLM struct{}

func (forgedReportLLM) Chat(ctx context.Context, msgs []llm.Message, tools []llm.ToolDefinition) (llm.LLMReply, error) {
	return llm.LLMReply{Content: `{"summary":"磁盘写满","root_cause":"写入失败","severity":"P2",` +
		`"evidence":["ev-forged0000000000"],"actions":["清理磁盘"]}`}, nil
}

// TestSchedulerNeedsReviewOnForgedEvidence 报告校验器拒绝伪造证据:任务 needs_review,
// 事件 needs_review,受限副本(原始报告 JSON + validation 标记)持久化。
func TestSchedulerNeedsReviewOnForgedEvidence(t *testing.T) {
	store, err := storage.OpenPlatform(filepath.Join(t.TempDir(), "p.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	eng := &diagnosis.Engine{LLM: forgedReportLLM{}, Toolbox: diagnosis.NewToolbox(), MaxSteps: 4}
	cfg := testSchedulerConfig(1, 4, 30*time.Second, time.Second)
	cfg.Mode = "react"
	s := app.NewScheduler(store, eng, cfg)
	s.SetReportValidator(func(r diagnosis.Report) []string {
		return diagnosis.ValidateReport(r, func(id string) bool {
			return strings.HasPrefix(id, "ev-real") // 只认注册过的证据
		})
	})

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
	if !strings.Contains(payload, "ev-forged0000000000") {
		t.Fatalf("restricted copy lost original evidence: %q", payload)
	}
}

// TestSchedulerHappyPathStillSucceeds 合法证据引用照常 succeeded。
func TestSchedulerHappyPathStillSucceeds(t *testing.T) {
	store, err := storage.OpenPlatform(filepath.Join(t.TempDir(), "p.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	eng := &diagnosis.Engine{LLM: forgedReportLLM{}, Toolbox: diagnosis.NewToolbox(), MaxSteps: 4}
	cfg := testSchedulerConfig(1, 4, 30*time.Second, time.Second)
	cfg.Mode = "react"
	s := app.NewScheduler(store, eng, cfg)
	s.SetReportValidator(func(r diagnosis.Report) []string {
		return diagnosis.ValidateReport(r, func(string) bool { return true }) // 全部证据已知
	})

	id, _, err := s.SubmitAlert(diskFullAlert("disk_full", "write /data: no space left on device"), nil)
	if err != nil {
		t.Fatal(err)
	}
	runSchedulerFor(t, s, 1500*time.Millisecond)

	inc, _ := store.GetIncident(id)
	if inc.Status != model.IncidentSucceeded {
		t.Fatalf("incident status = %q, want succeeded", inc.Status)
	}
}
