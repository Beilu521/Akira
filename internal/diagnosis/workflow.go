package diagnosis

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"

	"akira/internal/llm"
	"akira/internal/runbook"
)

// StepResult 记录一个 checklist 步骤的执行结果。
type StepResult struct {
	Name     string
	Command  string
	Output   string
	Evidence []string
	Err      string
}

// WorkflowResult 汇总一次 checklist 执行的全部取证结果。
type WorkflowResult struct {
	Runbook *runbook.Runbook
	Steps   []StepResult
	Failed  bool
}

// runWorkflow 按 RAG 路由执行 runbook checklist;
// 无可执行命中(分数不足或命中知识条目)时回落到 plan 模式。
func (e *Engine) runWorkflow(ctx context.Context, alert Alert) (Result, *Metrics, error) {
	m := &Metrics{}
	hits := e.Retriever.Search(alert.Title, 1)
	hit := len(hits) > 0 && hits[0].Score >= e.MatchScore && len(hits[0].Runbook.Steps) > 0
	if !hit {
		res, mp, err := e.runPlan(ctx, alert)
		if err != nil {
			return res, mp, err
		}
		m.add(mp)
		res.Mode = "workflow->plan"
		return res, m, nil
	}
	rb := hits[0].Runbook
	wr, err := e.executeChecklist(ctx, rb, m)
	if err != nil {
		return Result{}, m, err
	}
	rep, draft, raw, err := e.synthesizeWorkflow(ctx, alert, rb, wr, m)
	if err != nil {
		return Result{}, m, err
	}
	return Result{Mode: "workflow", RunbookID: rb.ID, Report: rep, Draft: draft, RawReply: raw}, m, nil
}

// executeChecklist 顺序执行全部步骤,每步都是本任务 evidence_actions 的白名单动作。
func (e *Engine) executeChecklist(ctx context.Context, rb *runbook.Runbook, m *Metrics) (*WorkflowResult, error) {
	tool, ok := e.Toolbox.Get(evidenceToolName)
	if !ok {
		return nil, fmt.Errorf("tool %q not registered", evidenceToolName)
	}
	wr := &WorkflowResult{Runbook: rb}
	for _, s := range rb.Steps {
		m.Steps.Add(1)
		if err := e.checkToolBudget(m); err != nil {
			return nil, err // A09:workflow 工具步骤受统一预算约束
		}
		m.ToolCalls.Add(1)
		sr := StepResult{Name: s.Name, Command: fmt.Sprintf("%s target=%s pattern=%q", s.Action, s.Target, s.Pattern)}
		evID, err := e.resolveEvidenceID(s.Target)
		if err != nil {
			sr.Err = err.Error()
			wr.Failed = true
			e.logf("  [step] %s -> %s\n", s.Name, oneLine(sr.Err))
			wr.Steps = append(wr.Steps, sr)
			continue
		}
		args, err := json.Marshal(s.ActionRequest(evID))
		if err != nil {
			sr.Err = err.Error()
			wr.Failed = true
			wr.Steps = append(wr.Steps, sr)
			continue
		}
		if err := e.Throttle(ctx); err != nil {
			return nil, err // 限流:工具执行前消耗令牌
		}
		out, err := tool.Execute(ctx, string(args))
		if err != nil {
			sr.Err = err.Error()
			wr.Failed = true
		} else {
			sr.Output = out
			sr.Evidence = collectEvidence(out, s.EvidenceRE())
		}
		e.logf("  [step] %s -> %s\n", s.Name, oneLine(sr.Output))
		wr.Steps = append(wr.Steps, sr)
	}
	return wr, nil
}

// collectEvidence 从步骤输出中提取匹配证据正则的行。
func collectEvidence(out string, re *regexp.Regexp) []string {
	if re == nil {
		return nil
	}
	var ev []string
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if line != "" && re.MatchString(line) {
			ev = append(ev, line)
		}
	}
	return ev
}

// synthesizeWorkflow 用一次 LLM 调用合成最终报告;返回草稿协议与有界原文(任务5)。
func (e *Engine) synthesizeWorkflow(ctx context.Context, alert Alert, rb *runbook.Runbook, wr *WorkflowResult, m *Metrics) (Report, *ReportDraft, string, error) {
	if err := e.checkBudget(m); err != nil {
		return Report{}, nil, "", err // A09:workflow 合成 LLM 受统一预算约束
	}
	m.LLMCalls.Add(1)
	var b strings.Builder
	b.WriteString(e.systemPrefix(synthesisPrompt()))
	b.WriteString("\n\n" + alert.prompt())
	fmt.Fprintf(&b, "\n\n[RUNBOOK %s] %s\n指引: %s", rb.ID, rb.Title, rb.Guidance)
	b.WriteString("\n\n[取证结果]")
	for _, sr := range wr.Steps {
		fmt.Fprintf(&b, "\n## %s (%s)\n%s", sr.Name, sr.Command, sr.Output)
		if sr.Err != "" {
			fmt.Fprintf(&b, "\n[错误] %s", sr.Err)
		}
		for _, ev := range sr.Evidence {
			fmt.Fprintf(&b, "\n[evidence] %s", ev)
		}
	}
	reply, err := e.LLM.Chat(ctx, []llm.Message{
		{Role: "system", Content: b.String()},
		{Role: "user", Content: "输出 JSON 诊断报告。"},
	}, nil)
	if err != nil {
		return Report{}, nil, "", err
	}
	rep := parseReport(reply.Content)
	rep.RunbookID = rb.ID
	draft := ParseReportDraft(reply.Content)
	if draft != nil {
		draft.RunbookID = rb.ID
	}
	return rep, draft, BoundText(reply.Content, 2000), nil
}
