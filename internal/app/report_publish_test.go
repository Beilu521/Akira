package app_test

// A01 验收:平台任务只有合规草稿 + 通过校验的证据才能写 succeeded;
// 自由文本/无效 JSON/旧字符串引用/空引用/耗尽回退/越界行号全部 needs_review,
// 且复核原因以稳定码与顶层可见字段写入有界载荷。

import (
	"context"
	"encoding/json"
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

// scriptedReportLLM 首轮即返回固定最终内容(无工具调用),用于隔离测试发布门槛。
type scriptedReportLLM struct{ content string }

func (s scriptedReportLLM) Chat(ctx context.Context, msgs []llm.Message, tools []llm.ToolDefinition) (llm.LLMReply, error) {
	return llm.LLMReply{Content: s.content}, nil
}

func newGateScheduler(t *testing.T, content string) (*app.Scheduler, *storage.SQLiteStore) {
	t.Helper()
	store, err := storage.OpenPlatform(filepath.Join(t.TempDir(), "p.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	eng := mustEngine(t) // 复用装配好的任务级工具箱/上下文
	eng.LLM = scriptedReportLLM{content: content}
	cfg := testSchedulerConfig(1, 4, 30*time.Second, 50*time.Millisecond)
	cfg.Mode = "react"
	return app.NewScheduler(store, eng, cfg), store
}

func TestPublishGateOnlyCompliantSucceeds(t *testing.T) {
	cases := []struct {
		name       string
		content    string
		wantReason string
	}{
		{"自由文本", "我觉得是磁盘满了", "report_invalid_json"},
		{"无效JSON", "{", "report_invalid_json"},
		{"旧字符串引用", `{"summary":"x","root_cause":"y","severity":"P2","evidence":["app.log:1"],"actions":["a"]}`, "report_legacy_evidence"},
		{"空引用", `{"summary":"x","root_cause":"y","severity":"P2","evidence":[],"actions":["a"]}`, "report_empty_evidence"},
		{"耗尽回退", `{"summary":"步数用尽,未产出结论","root_cause":"未知","severity":"P3","evidence":[],"actions":["人工介入排查"],"runbook_id":""}`, "report_steps_exhausted"},
		{"越界行号", `{"summary":"x","root_cause":"y","severity":"P2","evidence":[{"id":"ev-00000000000000ff","start_line":1,"end_line":99}],"actions":["a"]}`, "report_validation_failed"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, store := newGateScheduler(t, tc.content)
			id, _, err := s.SubmitAlert(diskFullAlert("gate_"+tc.name, "no space left on device"), nil)
			if err != nil {
				t.Fatal(err)
			}
			runSchedulerFor(t, s, 1200*time.Millisecond)

			inc, err := store.GetIncident(id)
			if err != nil {
				t.Fatal(err)
			}
			if inc.Status != model.IncidentNeedsReview {
				t.Fatalf("status=%q, want needs_review", inc.Status)
			}
			payload, err := store.LatestReportByIncident(id)
			if err != nil || payload == "" {
				t.Fatalf("review payload empty: %q err=%v", payload, err)
			}
			if !strings.Contains(payload, `"reason":"`+tc.wantReason+`"`) {
				t.Fatalf("payload missing reason %q: %q", tc.wantReason, payload)
			}
			// 复核原因必须在 API/页面可读的顶层字段中
			var view struct {
				Summary   string `json:"summary"`
				RootCause string `json:"root_cause"`
			}
			if err := json.Unmarshal([]byte(payload), &view); err != nil {
				t.Fatal(err)
			}
			if view.Summary == "" || view.RootCause == "" {
				t.Fatalf("review payload lacks visible fields: %q", payload)
			}
			// 非法报告不得伪装成 schema_version=2 成功报告
			if strings.Contains(payload, `"schema_version":2`) {
				t.Fatalf("invalid report masqueraded as schema2: %q", payload)
			}
		})
	}
}

func TestPublishGateCompliantDraftSucceedsWithVerifiableRef(t *testing.T) {
	store, err := storage.OpenPlatform(filepath.Join(t.TempDir(), "p.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	cfg := testSchedulerConfig(1, 4, 30*time.Second, 50*time.Millisecond)
	cfg.Mode = "workflow"
	s := app.NewScheduler(store, mustEngine(t), cfg)

	id, _, err := s.SubmitAlert(diskFullAlert("disk_full", "write /data: no space left on device"), nil)
	if err != nil {
		t.Fatal(err)
	}
	runSchedulerFor(t, s, 1500*time.Millisecond)

	inc, _ := store.GetIncident(id)
	if inc.Status != model.IncidentSucceeded {
		t.Fatalf("status=%q, want succeeded", inc.Status)
	}
	payload, err := store.LatestReportByIncident(id)
	if err != nil {
		t.Fatal(err)
	}
	var v2 diagnosis.ReportV2
	if err := json.Unmarshal([]byte(payload), &v2); err != nil {
		t.Fatalf("payload not schema2 JSON: %q err=%v", payload, err)
	}
	if v2.SchemaVersion != 2 || len(v2.Evidence) == 0 {
		t.Fatalf("schema2 report invalid: %+v", v2)
	}
	// 每条引用都能由本任务快照重算
	jobs, _ := store.RecentJobs(10)
	for _, j := range jobs {
		if j.IncidentID != id || j.SnapshotID == "" {
			continue
		}
		set, lerr := (&app.EvidenceService{Root: testEvidenceRoot()}).Load(j.SnapshotID)
		if lerr != nil {
			t.Fatalf("load set: %v", lerr)
		}
		for _, ref := range v2.Evidence {
			if verr := set.Verify(ref); verr != nil {
				t.Fatalf("ref not verifiable from job snapshot: %v", verr)
			}
		}
		return
	}
	t.Fatal("no snapshot-bound job found for incident")
}

func TestSchema1HistoricalReportReadable(t *testing.T) {
	store, err := storage.OpenPlatform(filepath.Join(t.TempDir(), "p.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	inc := &model.Incident{ID: "inc-legacy", SchemaVersion: 1, Fingerprint: "fp-legacy",
		RuleID: "disk_full", Severity: "P2", Title: "legacy", Count: 1, Status: model.IncidentQueued, Version: 1}
	if _, err := store.SubmitIncident(inc, "job-legacy", 2*time.Second, time.Now()); err != nil {
		t.Fatal(err)
	}
	owner := "gate-owner"
	if _, err := store.ClaimJob(owner, time.Now(), time.Minute); err != nil {
		t.Fatal(err)
	}
	job, _ := store.GetJob("job-legacy")
	legacy := `{"summary":"legacy report","root_cause":"old","severity":"P2","evidence":["app.log:1"],"actions":["a"]}`
	if err := store.CompleteJob(job.ID, owner, job.Attempt, 1, legacy); err != nil {
		t.Fatal(err)
	}
	got, err := store.LatestReportByIncident(inc.ID)
	if err != nil || got != legacy {
		t.Fatalf("schema1 report not readable: %q err=%v", got, err)
	}
	rep, err := diagnosis.ParseReportLoose(got)
	if err != nil || rep.Summary != "legacy report" {
		t.Fatalf("schema1 report not parseable: %+v err=%v", rep, err)
	}
}
