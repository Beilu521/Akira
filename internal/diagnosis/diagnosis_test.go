package diagnosis

// 诊断引擎回归:协议回显(A01)、三模式端到端、步数上限、未知工具、
// plan 工具缺失报错 —— 全部基于注入的 Mock LLM 与 Mock 执行器,零外呼。

import (
	"context"
	"errors"
	"strings"
	"testing"

	"akira-reference/internal/executor"
	"akira-reference/internal/llm"
	"akira-reference/internal/runbook"
)

func newTestEngine(ex executor.Executor) *Engine {
	tb := NewToolbox()
	tb.Register(executor.NewSandboxExecTool(ex, "alpine:3.20", "/tmp/evidence"))
	rbs := runbook.Defaults()
	return &Engine{
		LLM:        llm.NewDiagnosisMock(),
		Toolbox:    tb,
		Retriever:  runbook.NewInProcessRetriever(rbs),
		MaxSteps:   8,
		MatchScore: 0.2,
	}
}

// scriptedLLM 按脚本回包并捕获每次请求的完整消息数组。
type scriptedLLM struct {
	replies []llm.LLMReply
	seen    [][]llm.Message
	i       int
}

func (s *scriptedLLM) Chat(_ context.Context, msgs []llm.Message, _ []llm.ToolDefinition) (llm.LLMReply, error) {
	cp := append([]llm.Message(nil), msgs...)
	s.seen = append(s.seen, cp)
	r := s.replies[s.i]
	if s.i < len(s.replies)-1 {
		s.i++
	}
	return r, nil
}

// assertSandboxGates 闸门 2 断言:沙箱必须携带全部安全参数,一个都不许少。
func assertSandboxGates(t *testing.T, mock *executor.MockExecutor) {
	t.Helper()
	if len(mock.Calls) == 0 {
		t.Fatal("sandbox was never executed")
	}
	argv := strings.Join(mock.Calls[0], " ")
	for _, want := range []string{"--rm", "--network=none", "--read-only", "--cap-drop=ALL",
		"no-new-privileges", "--memory", "--pids-limit", "/evidence:ro", "sh", "-c"} {
		if !strings.Contains(argv, want) {
			t.Errorf("gate-2 flag missing: %q not in %s", want, argv)
		}
	}
}

func TestReactEndToEnd(t *testing.T) {
	mock := &executor.MockExecutor{}
	eng := newTestEngine(mock)
	res, m, err := eng.Diagnose(context.Background(), "react",
		Alert{ID: "a1", Severity: "P2", Title: "磁盘满告警 no space left"})
	if err != nil {
		t.Fatalf("react diagnosis failed: %v", err)
	}
	assertSandboxGates(t, mock)
	if res.Report.Summary == "" || res.Report.RootCause == "" || len(res.Report.Actions) == 0 {
		t.Errorf("incomplete report: %+v", res.Report)
	}
	if m.LLMCalls.Load() < 2 || m.ToolCalls.Load() == 0 {
		t.Errorf("react loop did not run: llm=%d tools=%d", m.LLMCalls.Load(), m.ToolCalls.Load())
	}
}

func TestWorkflowRoutesToRunbook(t *testing.T) {
	mock := &executor.MockExecutor{}
	eng := newTestEngine(mock)
	alert := Alert{ID: "a1", Severity: "P2",
		Title: "应用日志持续报 no space left on device,/data 分区使用率 97%"}
	res, m, err := eng.Diagnose(context.Background(), "workflow", alert)
	if err != nil {
		t.Fatalf("workflow diagnosis failed: %v", err)
	}
	assertSandboxGates(t, mock)
	if res.Mode != "workflow" {
		t.Errorf("mode = %q, want workflow (hit expected)", res.Mode)
	}
	if res.RunbookID != "rb-disk-full" {
		t.Errorf("runbook = %q, want rb-disk-full", res.RunbookID)
	}
	if res.Report.RunbookID != "rb-disk-full" {
		t.Errorf("report runbook_id = %q, want rb-disk-full", res.Report.RunbookID)
	}
	if len(res.Report.Evidence) == 0 {
		t.Errorf("report has no evidence")
	}
	if m.LLMCalls.Load() != 1 || m.ToolCalls.Load() != 2 {
		t.Errorf("workflow cost unexpected: llm=%d tools=%d", m.LLMCalls.Load(), m.ToolCalls.Load())
	}
}

func TestWorkflowMissFallsBackToPlan(t *testing.T) {
	eng := newTestEngine(&executor.MockExecutor{})
	res, m, err := eng.Diagnose(context.Background(), "workflow",
		Alert{ID: "a2", Severity: "P3", Title: "办公室考勤机离线"})
	if err != nil {
		t.Fatalf("workflow fallback failed: %v", err)
	}
	if res.Mode != "workflow->plan" {
		t.Errorf("mode = %q, want workflow->plan", res.Mode)
	}
	if res.RunbookID != "" {
		t.Errorf("unexpected runbook hit: %q", res.RunbookID)
	}
	if m.LLMCalls.Load() < 2 {
		t.Errorf("expected planner + synthesis calls, got llm=%d", m.LLMCalls.Load())
	}
}

type failingExecutor struct{}

func (failingExecutor) Run(ctx context.Context, argv []string) (string, error) {
	return "", errors.New("docker unavailable")
}

func TestPlanReplanOnFailure(t *testing.T) {
	eng := newTestEngine(failingExecutor{})
	res, m, err := eng.Diagnose(context.Background(), "plan",
		Alert{ID: "a3", Severity: "P2", Title: "磁盘满告警"})
	if err != nil {
		t.Fatalf("plan diagnosis failed: %v", err)
	}
	if m.LLMCalls.Load() < 3 {
		t.Errorf("expected plan + replan + synthesis, got llm=%d", m.LLMCalls.Load())
	}
	if res.Report.Summary == "" {
		t.Errorf("missing degraded summary")
	}
}

func TestReactLoopEchoesToolCallIDs(t *testing.T) {
	lm := &scriptedLLM{replies: []llm.LLMReply{
		{ToolName: "sandbox_exec", ToolArgs: `{"command":"ls /evidence"}`, ToolCallID: "call_abc123",
			ToolCalls: []llm.ToolCall{{ID: "call_abc123", Type: "function",
				Function: llm.Function{Name: "sandbox_exec", Arguments: `{"command":"ls /evidence"}`}}}},
		{Content: llm.DiagnosisMockReport},
	}}
	e := &Engine{LLM: lm, Toolbox: NewToolbox(), MaxSteps: 4}
	res, _, err := e.runReact(context.Background(), Alert{ID: "a1", Title: "磁盘满"})
	if err != nil {
		t.Fatalf("runReact: %v", err)
	}
	if res.Report.Summary == "" {
		t.Fatal("未产出报告")
	}
	if len(lm.seen) < 2 {
		t.Fatalf("期望至少两轮 LLM 调用,实际 %d", len(lm.seen))
	}
	second := lm.seen[1]
	var assistantWithCalls, toolWithID bool
	for _, m := range second {
		if m.Role == "assistant" {
			for _, c := range m.ToolCalls {
				if c.ID == "call_abc123" {
					assistantWithCalls = true
				}
			}
		}
		if m.Role == "tool" && m.ToolCallID == "call_abc123" {
			toolWithID = true
		}
	}
	if !assistantWithCalls {
		t.Fatal("第二轮缺少携带 tool_calls.id 的 assistant 消息")
	}
	if !toolWithID {
		t.Fatal("第二轮缺少带 tool_call_id 的 tool 消息")
	}
}

// TestReactLoopSynthesizesIDsForBareReplies Mock 等不回传 ID 的客户端,循环必须合成合法 ID。
func TestReactLoopSynthesizesIDsForBareReplies(t *testing.T) {
	lm := &scriptedLLM{replies: []llm.LLMReply{
		{ToolName: "sandbox_exec", ToolArgs: `{"command":"ls /evidence"}`},
		{Content: llm.DiagnosisMockReport},
	}}
	e := &Engine{LLM: lm, Toolbox: NewToolbox(), MaxSteps: 4}
	if _, _, err := e.runReact(context.Background(), Alert{ID: "a1", Title: "磁盘满"}); err != nil {
		t.Fatalf("runReact: %v", err)
	}
	second := lm.seen[1]
	var hasID bool
	for _, m := range second {
		if m.Role == "tool" && m.ToolCallID != "" {
			hasID = true
		}
	}
	if !hasID {
		t.Fatal("tool 消息的 tool_call_id 为空")
	}
}

// TestReactUnknownToolGetsErrorReply 未知工具不 panic:错误以同一 tool_call_id 回灌对话。
func TestReactUnknownToolGetsErrorReply(t *testing.T) {
	lm := &scriptedLLM{replies: []llm.LLMReply{
		{ToolName: "does_not_exist", ToolArgs: `{}`},
		{Content: llm.DiagnosisMockReport},
	}}
	e := &Engine{LLM: lm, Toolbox: NewToolbox(), MaxSteps: 4}
	res, _, err := e.runReact(context.Background(), Alert{ID: "a1", Title: "磁盘满"})
	if err != nil {
		t.Fatalf("runReact: %v", err)
	}
	if res.Report.Summary == "" {
		t.Fatal("未产出报告")
	}
	var found bool
	for _, msg := range lm.seen[1] {
		if msg.Role == "tool" && strings.Contains(msg.Content, "未知工具 does_not_exist") {
			found = true
		}
	}
	if !found {
		t.Fatal("未知工具错误未以 tool 消息回灌")
	}
}

// TestReactStepCapProducesFallback 步数用尽是确定终态:回退报告,不悬挂。
func TestReactStepCapProducesFallback(t *testing.T) {
	lm := &scriptedLLM{replies: []llm.LLMReply{
		{ToolName: "sandbox_exec", ToolArgs: llm.DiagnosisMockGrepCmd},
	}}
	e := &Engine{LLM: lm, Toolbox: NewToolbox(), MaxSteps: 2}
	res, m, err := e.runReact(context.Background(), Alert{ID: "a1", Title: "磁盘满"})
	if err != nil {
		t.Fatalf("runReact: %v", err)
	}
	if m.Steps.Load() != 2 {
		t.Fatalf("steps = %d, want 2", m.Steps.Load())
	}
	if res.Report.Summary != "步数用尽,未产出结论" {
		t.Fatalf("fallback summary = %q", res.Report.Summary)
	}
}

// TestPlanMissingToolErrors 工具未注册时 plan 必须报错,不允许 nil 调用。
func TestPlanMissingToolErrors(t *testing.T) {
	e := &Engine{LLM: llm.NewDiagnosisMock(), Toolbox: NewToolbox(),
		Retriever: runbook.NewInProcessRetriever(runbook.Defaults()), MaxSteps: 4, MatchScore: 0.2}
	if _, _, err := e.Diagnose(context.Background(), "plan", Alert{ID: "a", Title: "磁盘满"}); err == nil {
		t.Fatal("missing sandbox_exec tool should error")
	}
}

func TestUnknownModeRejected(t *testing.T) {
	eng := newTestEngine(&executor.MockExecutor{})
	if _, _, err := eng.Diagnose(context.Background(), "magic", Alert{ID: "a", Title: "x"}); err == nil {
		t.Fatal("unknown mode should error")
	}
}

// TestThreeModeComparison 三模式对照(阶段2验收):同一告警、同一注入依赖,
// react/workflow/plan 均产出结构化报告,开销口径一致可比较。
func TestThreeModeComparison(t *testing.T) {
	alert := Alert{ID: "a1", Severity: "P2",
		Title: "应用日志持续报 no space left on device,/data 分区使用率 97%"}
	seen := map[string]bool{}
	for _, mode := range []string{"react", "workflow", "plan"} {
		eng := newTestEngine(&executor.MockExecutor{})
		res, m, err := eng.Diagnose(context.Background(), mode, alert)
		if err != nil {
			t.Fatalf("%s: %v", mode, err)
		}
		if res.Report.Summary == "" {
			t.Errorf("%s: empty summary", mode)
		}
		if m.LLMCalls.Load() == 0 || m.Steps.Load() == 0 {
			t.Errorf("%s: metrics empty", mode)
		}
		seen[res.Mode] = true
	}
	for _, want := range []string{"react", "workflow", "plan"} {
		if !seen[want] {
			t.Errorf("mode %s missing from comparison", want)
		}
	}
}

func TestParseReportFallback(t *testing.T) {
	r := parseReport("我觉得是磁盘满了,建议扩容。")
	if r.Summary == "" || r.RootCause == "" {
		t.Errorf("fallback lost the original text")
	}
}

func TestToolboxRegisterAndDefs(t *testing.T) {
	tb := NewToolbox()
	tool := executor.NewSandboxExecTool(&executor.MockExecutor{}, "alpine:3.20", "/tmp/evidence")
	tb.Register(tool)
	if _, ok := tb.Get("sandbox_exec"); !ok {
		t.Fatal("sandbox_exec not registered")
	}
	defs := tb.Defs()
	if len(defs) != 1 || defs[0].Function.Name != "sandbox_exec" || defs[0].Function.Parameters == nil {
		t.Fatalf("defs malformed: %+v", defs)
	}
}
