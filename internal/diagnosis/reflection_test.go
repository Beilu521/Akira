package diagnosis

// 任务9 验收:反思结构与有界循环 —— 反思由确定性规则产生、下一轮确实读取、
// 预算用尽立即停止、事实足够时不额外反思。

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"

	"akira-reference/internal/evidence"
	"akira-reference/internal/executor"
	"akira-reference/internal/llm"
	"akira-reference/internal/runbook"
)

func assessOnlyEngine(ex executor.Executor, set *evidence.Set) *Engine {
	tool := executor.NewEvidenceActionsTool(ex, set, set.Root, "")
	tb := NewToolbox()
	tb.Register(tool)
	return &Engine{
		Toolbox:    tb,
		Retriever:  runbook.NewInProcessRetriever(runbook.Defaults()),
		MaxSteps:   8,
		MatchScore: 0.2,
		ContextNote: "[AVAILABLE EVIDENCE 本任务证据清单]\n- " + set.Items()[0].EvidenceID +
			" (app.log, 3 行)\n只能引用以上 ID。",
		ResolveEvidence: func(string) (string, error) { return set.Items()[0].EvidenceID, nil },
	}
}

func reflectionSnapshot(t *testing.T) *evidence.Set {
	t.Helper()
	dir, err := os.MkdirTemp("", "akira-refl-test")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	set, err := evidence.CaptureBytes("test", "app.log",
		[]byte("line-1 unrelated noise\nline-2 pod killed: OOMKilled out of memory\nline-3 tail\n"), dir)
	if err != nil {
		t.Fatal(err)
	}
	return set
}

func mockDraftWith(id string, line int64) string {
	return fmt.Sprintf(`{"summary":"进程因内存超限被终止(OOM)","root_cause":"OOMKilled","severity":"P1",`+
		`"evidence":[{"id":%q,"start_line":%d,"end_line":%d}],"actions":["限制内存"]}`, id, line, line)
}

// TestAssessRoundClassification 确定性评估:分类正确,事实足够时不反思。
func TestAssessRoundClassification(t *testing.T) {
	if AssessRound(nil) != nil {
		t.Fatal("empty round must not reflect")
	}
	if r := AssessRound([]planStepResult{{name: "ok", output: "real lines"}}); r != nil {
		t.Fatalf("non-empty output must not reflect, got %+v", r)
	}
	r := AssessRound([]planStepResult{
		{name: "s1", command: "search_lines target=x", output: ""},
		{name: "s2", command: "tail_lines target=x", output: ""},
	})
	if r == nil || r.FailureKind != ReflectNoMatch {
		t.Fatalf("no-match classification wrong: %+v", r)
	}
	if len(r.AvoidActions) != 2 || !strings.Contains(r.PromptBlock(), "[REFLECTION") {
		t.Fatalf("reflection block wrong: %+v", r)
	}
	r2 := AssessRound([]planStepResult{{name: "s1", err: "evidence action failed: boom"}})
	if r2 == nil || r2.FailureKind != ReflectToolError {
		t.Fatalf("tool-error classification wrong: %+v", r2)
	}
}

// TestReflectionGuidedReplan 脚本化模型:第一轮无匹配 → 反思 → 第二轮读取反思
// 并用合法检索拿到真实引用;预算与轮次固定。
func TestReflectionGuidedReplan(t *testing.T) {
	set := reflectionSnapshot(t)
	id := set.Items()[0].EvidenceID
	lm := &scriptedLLM{replies: []llm.LLMReply{
		// 第一轮计划:检索一个必然无匹配的词
		{Content: `{"steps":[{"name":"scan","action":"search_lines","target":"","pattern":"totally-absent-token","max_lines":10}]}`},
		// 第二轮计划:读取反思后用宽 pattern
		{Content: `{"steps":[{"name":"rescan","action":"search_lines","target":"","pattern":"oom|killed|memory","max_lines":10}]}`},
		// 合成
		{Content: ""},
	}}
	lm.replies[2] = llm.LLMReply{Content: mockDraftWith(id, 2)}
	e := assessOnlyEngine(&executor.NativeExecutor{}, set)
	e.LLM = lm
	e.Budget = Budget{MaxLLMCalls: 8, MaxToolCalls: 8}
	res, m, err := e.runPlan(context.Background(), Alert{ID: "a", Title: "pod OOMKilled"})
	if err != nil {
		t.Fatalf("runPlan: %v", err)
	}
	if res.Reflection == nil || res.Reflection.FailureKind != ReflectNoMatch {
		t.Fatalf("reflection missing: %+v", res.Reflection)
	}
	if !res.ReflectionUsed {
		t.Fatal("reflection must be used by next round")
	}
	// 第二轮规划提示确实包含反思内容
	if len(lm.seen) < 3 {
		t.Fatalf("expected 3 llm calls, got %d", len(lm.seen))
	}
	if !strings.Contains(lm.seen[1][0].Content, "[REFLECTION") {
		t.Fatal("replan prompt missing reflection block")
	}
	// 第二轮拿到了真实 OOM 行,草稿引用可由快照重建
	if res.Draft == nil || len(res.Draft.Evidence) != 1 {
		t.Fatalf("draft evidence missing: %+v", res.Draft)
	}
	req := res.Draft.Evidence[0]
	ref, err := set.MakeRef(req.ID, req.StartLine, req.EndLine)
	if err != nil {
		t.Fatalf("ref invalid: %v", err)
	}
	if err := set.Verify(ref); err != nil {
		t.Fatalf("ref verify: %v", err)
	}
	if !strings.Contains(ref.Excerpt, "OOMKilled") {
		t.Fatalf("excerpt wrong: %q", ref.Excerpt)
	}
	if m.LLMCalls.Load() != 3 || m.ToolCalls.Load() != 2 {
		t.Fatalf("cost = llm=%d tools=%d", m.LLMCalls.Load(), m.ToolCalls.Load())
	}
}

// TestBudgetStopsReflection 预算用尽立即停止:不产生第三次规划。
func TestBudgetStopsReflection(t *testing.T) {
	set := reflectionSnapshot(t)
	lm := &scriptedLLM{replies: []llm.LLMReply{
		{Content: `{"steps":[{"name":"scan","action":"search_lines","target":"","pattern":"totally-absent-token","max_lines":10}]}`},
	}}
	e := assessOnlyEngine(&executor.NativeExecutor{}, set)
	e.LLM = lm
	e.Budget = Budget{MaxLLMCalls: 1, MaxToolCalls: 8} // 规划已用 1 次 → 反思重规划被预算拒绝
	_, _, err := e.runPlan(context.Background(), Alert{ID: "a", Title: "pod OOMKilled"})
	if err == nil || !strings.Contains(err.Error(), "预算") {
		t.Fatalf("budget must stop reflection loop, got %v", err)
	}
}
