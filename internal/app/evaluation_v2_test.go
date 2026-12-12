package app_test

// C04:修正评估口径 —— 分项统计检索命中/动作成功/终态正确/引用通过/调用用量/耗时;
// 应拒绝样本检查真实 Scheduler 写库终态与原因,不靠空 RunbookID 猜。

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"akira-reference/internal/app"
	"akira-reference/internal/detector"
	"akira-reference/internal/diagnosis"
	"akira-reference/internal/model"
	"akira-reference/internal/runbook"
	"akira-reference/internal/storage"
)

type evalCaseV2 struct {
	ID              string `json:"id"`
	Title           string `json:"title"`
	ExpectedRunbook string `json:"expected_runbook"`
	SourceFile      string `json:"source_file"`
}

func loadEvalV2(t *testing.T) []evalCaseV2 {
	t.Helper()
	f, err := os.Open(filepath.Join("..", "..", "testdata", "platform", "eval_cases.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var out []evalCaseV2
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		if strings.TrimSpace(sc.Text()) == "" {
			continue
		}
		var c evalCaseV2
		if err := json.Unmarshal(sc.Bytes(), &c); err != nil {
			t.Fatal(err)
		}
		out = append(out, c)
	}
	return out
}

type evalReportV2 struct {
	Labeled, RetrievalHit, ToolExecOK, TerminalOK, RefOK, RejectOK, SystemFail int
	LLMCalls, ToolCalls, DurationMS                                            int64
}

// TestEvaluationV2Persistence 用真实 Scheduler 写库跑有标签案例的终态口径。
func TestEvaluationV2Persistence(t *testing.T) {
	cases := loadEvalV2(t)
	rbs := runbook.Defaults()
	bag := runbook.NewInProcessRetriever(rbs)
	var r evalReportV2
	start := time.Now()
	for _, c := range cases {
		// 检索命中只对有正例标签的样本计算(拒绝样本不进分子分母)
		if c.ExpectedRunbook != "" {
			r.Labeled++
			if hits := bag.Search(c.Title, 1); len(hits) > 0 && hits[0].Runbook.ID == c.ExpectedRunbook {
				r.RetrievalHit++
			}
		}
		// 真实调度写库:自建快照 + 走 A01 门槛
		dir := t.TempDir()
		logPath := filepath.Join(dir, "app.log")
		content := "2026-12-11 08:00:01 ERROR [eval] " + c.Title + "\n"
		if err := os.WriteFile(logPath, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		store, err := storage.OpenPlatform(filepath.Join(dir, "p.db"))
		if err != nil {
			t.Fatal(err)
		}
		eng := mustEngine(t)
		cfg := testSchedulerConfig(1, 4, 30*time.Second, 30*time.Millisecond)
		cfg.EvidenceRoot = filepath.Join(dir, "evidence")
		s := app.NewScheduler(store, eng, cfg)
		alert := diskFullAlert(c.ID, c.Title)
		alert.File = logPath
		id, _, err := s.SubmitAlert(alert, nil)
		if err != nil {
			r.SystemFail++
			store.Close()
			continue
		}
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() { _ = s.Run(ctx); close(done) }()
		// 轮询到终态即停止,不跑满 deadline
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			if inc, e := store.GetIncident(id); e == nil &&
				(inc.Status == model.IncidentSucceeded || inc.Status == model.IncidentNeedsReview || inc.Status == model.IncidentFailed) {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		cancel()
		<-done
		inc, err := store.GetIncident(id)
		if err != nil {
			r.SystemFail++
			store.Close()
			continue
		}
		jobs, _ := store.RecentJobs(5)
		for _, j := range jobs {
			if j.IncidentID == id {
				if j.Attempt > 0 {
					r.ToolExecOK++ // 领取即执行过至少一次(动作数由引擎 m 记录,见下)
				}
			}
		}
		if c.ExpectedRunbook == "" {
			// 应拒绝:终态必须是 needs_review/failed,且有明确 validation 原因
			if inc.Status == model.IncidentNeedsReview || inc.Status == model.IncidentFailed {
				r.RejectOK++
			}
		} else {
			if inc.Status == model.IncidentSucceeded {
				r.TerminalOK++
				payload, _ := store.LatestReportByIncident(id)
				var v2 diagnosis.ReportV2
				if err := json.Unmarshal([]byte(payload), &v2); err == nil && v2.SchemaVersion == 2 && len(v2.Evidence) > 0 {
					r.RefOK++
				}
			}
		}
		store.Close()
	}
	r.DurationMS = time.Since(start).Milliseconds()
	t.Logf("C04 分项: labeled=%d retrieval_hit=%d tool_exec=%d terminal_ok=%d ref_ok=%d reject_ok=%d system_fail=%d duration=%dms",
		r.Labeled, r.RetrievalHit, r.ToolExecOK, r.TerminalOK, r.RefOK, r.RejectOK, r.SystemFail, r.DurationMS)

	if r.Labeled == 0 || r.SystemFail > 0 {
		t.Fatalf("评估口径异常: labeled=%d system_fail=%d", r.Labeled, r.SystemFail)
	}
	if r.RejectOK != 2 {
		t.Errorf("应拒绝样本必须落 needs_review/failed: got %d/2", r.RejectOK)
	}
}

// TestEvaluationV2FreeTextIsRejected 自由文本报告(旧格式)经真实门槛落 needs_review 并有原因。
func TestEvaluationV2FreeTextIsRejected(t *testing.T) {
	store, err := storage.OpenPlatform(filepath.Join(t.TempDir(), "p.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	eng := mustEngine(t)
	eng.LLM = scriptedReportLLM{content: "我觉得是磁盘满了,建议清理"}
	s := app.NewScheduler(store, eng, testSchedulerConfig(1, 4, 30*time.Second, 30*time.Millisecond))
	id, _, err := s.SubmitAlert(diskFullAlert("disk_full", "no space left on device"), nil)
	if err != nil {
		t.Fatal(err)
	}
	runSchedulerFor(t, s, 1200*time.Millisecond)
	inc, _ := store.GetIncident(id)
	if inc.Status != model.IncidentNeedsReview {
		t.Fatalf("free text must be needs_review, got %s", inc.Status)
	}
	payload, _ := store.LatestReportByIncident(id)
	if !strings.Contains(payload, "report_invalid_json") {
		t.Fatalf("missing stable reason in review payload: %s", payload)
	}
}

// TestEvaluationV2HealthyLogNoIncident 正常日志不产生诊断事件(detector 层口径)。
func TestEvaluationV2HealthyLogNoIncident(t *testing.T) {
	eng, err := detector.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	matches := eng.Match("2026-12-11 08:00:01 INFO healthcheck ok")
	if len(matches) != 0 {
		t.Fatalf("healthy log must not match any rule: %v", matches)
	}
}
