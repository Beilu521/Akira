package app_test

// 任务8:平台诊断与检索评估 —— 已标注案例从真实装配入口执行,
// 指标分项统计(检索命中/工具执行/证据引用/拒绝正确),不合成笼统准确率。

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"akira-reference/internal/app"
	"akira-reference/internal/diagnosis"
	"akira-reference/internal/evidence"
	"akira-reference/internal/executor"
	"akira-reference/internal/model"
	"akira-reference/internal/runbook"
)

type evalCase struct {
	ID              string `json:"id"`
	Title           string `json:"title"`
	ExpectedRunbook string `json:"expected_runbook"`
	SourceFile      string `json:"source_file"`
	Lang            string `json:"lang"`
	Note            string `json:"note"`
}

type evalMetrics struct {
	Total        int
	Top1Hit      int
	Top3Hit      int
	TfidfTop1Hit int
	E2ERunbookOK int
	RefValid     int
	RejectOK     int
	Executed     int
}

func loadEvalCases(t *testing.T) []evalCase {
	t.Helper()
	f, err := os.Open(filepath.Join("..", "..", "testdata", "platform", "eval_cases.jsonl"))
	if err != nil {
		t.Fatalf("读评测集失败: %v", err)
	}
	defer f.Close()
	var out []evalCase
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var c evalCase
		if err := json.Unmarshal([]byte(line), &c); err != nil {
			t.Fatalf("评测集行损坏: %v", err)
		}
		out = append(out, c)
	}
	return out
}

// scoreThreshold 与工作流命中阈值一致。
const evalThreshold = 0.2

// TestPlatformEvaluation 离线评测(不调真实模型):
//  1. 检索层:词袋 vs TF-IDF 的 Top-1/Top-3;
//  2. 端到端层:真实装配入口 + 任务级引擎 workflow,统计 runbook 命中、
//     工具执行、引用有效与拒绝正确。结果记录在
//     docs/validation/platform-evaluation.md(真实运行数字)。
func TestPlatformEvaluation(t *testing.T) {
	cases := loadEvalCases(t)
	if len(cases) < 20 {
		t.Fatalf("评测集规模不足: %d", len(cases))
	}
	rbs := runbook.Defaults()
	bag := runbook.NewInProcessRetriever(rbs)
	tfidf := runbook.NewTfidfRetriever(rbs)
	var m evalMetrics
	m.Total = len(cases)

	for _, c := range cases {
		// 检索层
		if hits := bag.Search(c.Title, 1); len(hits) > 0 &&
			hits[0].Runbook.ID == c.ExpectedRunbook && (c.ExpectedRunbook != "" || hits[0].Score < evalThreshold) {
			if c.ExpectedRunbook == "" {
				if hits[0].Score < evalThreshold {
					m.Top1Hit++
				}
			} else {
				m.Top1Hit++
			}
		}
		top3OK := false
		for _, h := range bag.Search(c.Title, 3) {
			if h.Runbook.ID == c.ExpectedRunbook {
				top3OK = true
			}
		}
		if c.ExpectedRunbook == "" {
			top3OK = true // 拒绝场景不要求 Top3 命中
		}
		if top3OK {
			m.Top3Hit++
		}
		if hits := tfidf.Search(c.Title, 1); len(hits) > 0 &&
			hits[0].Runbook.ID == c.ExpectedRunbook {
			if c.ExpectedRunbook == "" {
				if hits[0].Score < evalThreshold {
					m.TfidfTop1Hit++
				}
			} else {
				m.TfidfTop1Hit++
			}
		}

		// 端到端层:真实装配入口(Assemble)→ 任务级引擎 workflow
		dir := t.TempDir()
		content := fmt.Sprintf("2026-12-11 08:00:01 ERROR [eval] %s\n", c.Title)
		set, err := evidence.CaptureBytes("eval", c.SourceFile, []byte(content), dir)
		if err != nil {
			t.Fatal(err)
		}
		eng, _, err := app.Assemble(app.AssembleOptions{
			LLMMode: "mock", ExecMode: "mock", EvidenceDir: dir,
		})
		if err != nil {
			t.Fatal(err)
		}
		jobEng, err := app.BuildJobEngine(eng, model.Job{}, set, executor.NativeExecutor{}, "")
		if err != nil {
			t.Fatal(err)
		}
		res, met, err := jobEng.Diagnose(context.Background(), "workflow",
			diagnosis.Alert{ID: c.ID, Severity: "P2", Title: c.Title})
		if err != nil {
			t.Errorf("%s: diagnose: %v", c.ID, err)
			continue
		}
		if met.ToolCalls.Load() > 0 {
			m.Executed++
		}
		if c.ExpectedRunbook == "" {
			// 拒绝正确:没有误判到具体 runbook(含 fallback),或草稿无引用被 gate 拒绝
			if res.RunbookID == "" {
				m.RejectOK++
			}
			continue
		}
		if res.RunbookID == c.ExpectedRunbook {
			m.E2ERunbookOK++
		}
		if res.Draft != nil {
			if _, issues := app.ValidateReportForSet(*res.Draft, set); len(issues) == 0 {
				m.RefValid++
			}
		}
	}

	t.Logf("评测结果: total=%d bag_top1=%d top3=%d tfidf_top1=%d e2e_runbook=%d ref_valid=%d reject_ok=%d executed=%d",
		m.Total, m.Top1Hit, m.Top3Hit, m.TfidfTop1Hit, m.E2ERunbookOK, m.RefValid, m.RejectOK, m.Executed)

	// 结构性底线(不追求高指标,结果不好也保留):
	// - 正常/信息不足案例必须被检索层拒绝
	// - 端到端必须有执行动作
	if m.RejectOK < 1 {
		t.Errorf("拒绝场景全部失守: reject_ok=%d", m.RejectOK)
	}
	if m.Executed < m.Total/2 {
		t.Errorf("端到端执行率过低: executed=%d/%d", m.Executed, m.Total)
	}
}
