package diagnosis

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"akira-reference/internal/llm"
)

const maxPlanSteps = 5

// plan 是规划阶段的结构化产物:有序的沙箱取证命令列表。
type plan struct {
	Steps []struct {
		Name    string `json:"name"`
		Command string `json:"command"`
	} `json:"steps"`
}

// planStepResult 记录一个计划步骤的执行结果。
type planStepResult struct {
	name    string
	command string
	output  string
	err     string
}

// runPlan 实现 Plan-Execute-Replan:一次 LLM 调用生成计划,顺序执行,
// 全部失败时携带失败上下文重规划一次,最后合成报告。
func (e *Engine) runPlan(ctx context.Context, alert Alert) (Result, *Metrics, error) {
	m := &Metrics{}
	hint := e.planHint(alert.Title)

	p, pm, err := e.planSteps(ctx, alert, hint, "")
	m.add(pm)
	if err != nil {
		return Result{}, m, err
	}
	results, err := e.executePlan(ctx, p, m)
	if err != nil {
		return Result{}, m, err
	}

	if allFailed(results) {
		p2, pm2, err := e.planSteps(ctx, alert, hint, renderFailures(results))
		m.add(pm2)
		if err != nil {
			return Result{}, m, err
		}
		more, err := e.executePlan(ctx, p2, m)
		if err != nil {
			return Result{}, m, err
		}
		results = append(results, more...)
	}

	rep, err := e.synthesizePlan(ctx, alert, results, hint, m)
	if err != nil {
		return Result{}, m, err
	}
	return Result{Mode: "plan", Report: rep}, m, nil
}

// planHint 返回最相关知识条目的指引;检索即使无可用 workflow,
// 也能为动态规划提供先验。
func (e *Engine) planHint(query string) string {
	hits := e.Retriever.Search(query, 1)
	if len(hits) > 0 && hits[0].Score >= e.MatchScore {
		rb := hits[0].Runbook
		return fmt.Sprintf("runbook %s (%s): %s", rb.ID, rb.Title, rb.Guidance)
	}
	return ""
}

// planSteps 调用规划器产出计划,校验并钳制步数。
func (e *Engine) planSteps(ctx context.Context, alert Alert, hint, priorFailure string) (plan, *Metrics, error) {
	m := &Metrics{}
	m.LLMCalls.Add(1)

	var b strings.Builder
	b.WriteString(planSystemPrompt())
	b.WriteString("\n\n" + alert.prompt())
	if hint != "" {
		b.WriteString("\n\n[HINT 相似案例指引] " + hint)
	}
	if priorFailure != "" {
		b.WriteString("\n\n" + priorFailure + "\n请调整命令后重新规划。")
	}

	reply, err := e.LLM.Chat(ctx, []llm.Message{
		{Role: "system", Content: b.String()},
		{Role: "user", Content: "输出取证计划 JSON。"},
	}, nil)
	if err != nil {
		return plan{}, m, err
	}
	var p plan
	if err := json.Unmarshal([]byte(extractJSON(reply.Content)), &p); err != nil {
		return plan{}, m, fmt.Errorf("parse plan JSON: %w", err)
	}
	if len(p.Steps) == 0 {
		return plan{}, m, fmt.Errorf("empty plan")
	}
	if len(p.Steps) > maxPlanSteps {
		p.Steps = p.Steps[:maxPlanSteps]
	}
	return p, m, nil
}

// executePlan 顺序执行计划,每步走同一个沙箱工具;工具未注册直接报错,
// 不允许 nil 调用带崩整个诊断。
func (e *Engine) executePlan(ctx context.Context, p plan, m *Metrics) ([]planStepResult, error) {
	tool, ok := e.Toolbox.Get(sandboxToolName)
	if !ok {
		return nil, fmt.Errorf("tool %q not registered", sandboxToolName)
	}
	var out []planStepResult
	for _, s := range p.Steps {
		m.Steps.Add(1)
		m.ToolCalls.Add(1)
		res, err := tool.Execute(ctx, fmt.Sprintf(`{"command":%q}`, s.Command))
		psr := planStepResult{name: s.Name, command: s.Command, output: res}
		if err != nil {
			psr.err = err.Error()
		}
		e.logf("  [step] %s -> %s\n", s.Name, oneLine(psr.output))
		out = append(out, psr)
	}
	return out, nil
}

// synthesizePlan 汇总全部步骤结果,一次调用合成报告。
func (e *Engine) synthesizePlan(ctx context.Context, alert Alert, results []planStepResult, hint string, m *Metrics) (Report, error) {
	m.LLMCalls.Add(1)
	var b strings.Builder
	b.WriteString(synthesisPrompt())
	b.WriteString("\n\n" + alert.prompt())
	if hint != "" {
		b.WriteString("\n\n[相似案例指引] " + hint)
	}
	b.WriteString("\n\n[取证结果]")
	for _, r := range results {
		fmt.Fprintf(&b, "\n## %s (%s)\n%s", r.name, r.command, r.output)
		if r.err != "" {
			fmt.Fprintf(&b, "\n[错误] %s", r.err)
		}
	}
	reply, err := e.LLM.Chat(ctx, []llm.Message{
		{Role: "system", Content: b.String()},
		{Role: "user", Content: "输出 JSON 诊断报告。"},
	}, nil)
	if err != nil {
		return Report{}, err
	}
	return parseReport(reply.Content), nil
}

func renderFailures(rs []planStepResult) string {
	var b strings.Builder
	b.WriteString("[上一轮计划全部失败,已执行记录]")
	for _, r := range rs {
		fmt.Fprintf(&b, "\n- %s (%s) -> %s", r.name, r.command, oneLine(r.err))
	}
	return b.String()
}

func allFailed(rs []planStepResult) bool {
	if len(rs) == 0 {
		return false
	}
	for _, r := range rs {
		if r.err == "" {
			return false
		}
	}
	return true
}
