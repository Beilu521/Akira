package diagnosis

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"akira/internal/llm"
	"akira/internal/model"
)

const maxPlanSteps = 5

// planStep 是规划阶段的结构化产物:白名单动作(任务3),不再是自由命令。
type planStep struct {
	Name       string `json:"name"`
	Action     string `json:"action"`
	Target     string `json:"target,omitempty"`      // 证据相对名;由任务上下文解析为 evidence_id
	EvidenceID string `json:"evidence_id,omitempty"` // 模型直接引用清单 ID 时使用
	Pattern    string `json:"pattern,omitempty"`
	MaxLines   int    `json:"max_lines,omitempty"`
}

type plan struct {
	Steps []planStep `json:"steps"`
}

// actionRequest 校验并组装动作请求;EvidenceID 优先,其次经任务上下文解析 Target。
func (e *Engine) stepRequest(p planStep) (model.ActionRequest, error) {
	evID := p.EvidenceID
	if evID == "" {
		id, err := e.resolveEvidenceID(p.Target)
		if err != nil {
			return model.ActionRequest{}, err
		}
		evID = id
	}
	if p.MaxLines <= 0 {
		p.MaxLines = model.DefaultActionLines
	}
	req := model.ActionRequest{
		Action:     model.AllowedAction(p.Action),
		EvidenceID: evID,
		Pattern:    p.Pattern,
		MaxLines:   p.MaxLines,
	}
	args, err := json.Marshal(req)
	if err != nil {
		return model.ActionRequest{}, err
	}
	return model.ParseActionRequest(string(args))
}

// planStepResult 记录一个计划步骤的执行结果。
type planStepResult struct {
	name     string
	command  string
	output   string
	err      string
	infraErr bool // 运行器/基础设施失败(C01):交调度重试,不做语言反思补证
}

// runPlan 实现 Plan-Execute-Replan + 反思增强(任务9):
// 一次 LLM 调用生成白名单动作计划 → 顺序执行 → 确定性评估:
//   - 事实足够(有非空输出)→ 直接合成;
//   - 证据不足/全部失败 → 生成结构化 Reflection,下一轮规划必须读取反思,
//     再执行一次、再校验(默认最多一轮,预算共用,不绕过);
//   - 不可补充/预算耗尽 → 明确错误,交调度层 needs_review/失败。
func (e *Engine) runPlan(ctx context.Context, alert Alert) (Result, *Metrics, error) {
	m := &Metrics{}
	budget := e.Budget.withDefaults()
	if exceeded := budget.exceeded(m.LLMCalls.Load(), m.ToolCalls.Load()); exceeded != "" {
		return Result{}, m, fmt.Errorf("反思中止:%s", exceeded)
	}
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

	var reflection *Reflection
	used := false
	for round := 0; round < MaxReflectionRounds; round++ {
		refl := AssessRound(results)
		if refl == nil {
			break // 事实已足够,不额外反思
		}
		if refl.FailureKind == ReflectInfrastructure {
			// C01:基础设施失败不反思补证,交调度层按 B03 有限退避重试
			return Result{}, m, fmt.Errorf("基础设施失败,需调度重试: %s", strings.Join(refl.MissingEvidence, "; "))
		}
		if exceeded := budget.exceeded(m.LLMCalls.Load(), m.ToolCalls.Load()); exceeded != "" {
			return Result{}, m, fmt.Errorf("反思中止:%s", exceeded)
		}
		reflection = refl
		p2, pm2, err2 := e.planSteps(ctx, alert, hint, refl.PromptBlock())
		m.add(pm2)
		if err2 != nil {
			return Result{}, m, err2
		}
		used = true
		more, err2 := e.executePlan(ctx, p2, m)
		if err2 != nil {
			return Result{}, m, err2
		}
		results = append(results, more...)
	}

	rep, draft, raw, err := e.synthesizePlan(ctx, alert, results, hint, m)
	if err != nil {
		return Result{}, m, err
	}
	return Result{Mode: "plan", Report: rep, Draft: draft, RawReply: raw,
		Reflection: reflection, ReflectionUsed: used}, m, nil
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

// planSteps 调用规划器产出计划,校验动作合法性并钳制步数。
func (e *Engine) planSteps(ctx context.Context, alert Alert, hint, priorFailure string) (plan, *Metrics, error) {
	m := &Metrics{}
	m.LLMCalls.Add(1)
	// 任务9:预算检查(所有模式共用)
	if exceeded := e.Budget.withDefaults().exceeded(m.LLMCalls.Load(), m.ToolCalls.Load()); exceeded != "" {
		return plan{}, m, fmt.Errorf("预算中止:%s", exceeded)
	}

	var b strings.Builder
	b.WriteString(e.systemPrefix(planSystemPrompt()))
	b.WriteString("\n\n" + alert.prompt())
	if hint != "" {
		b.WriteString("\n\n[HINT 相似案例指引] " + hint)
	}
	if priorFailure != "" {
		b.WriteString("\n\n" + priorFailure + "\n请调整动作参数后重新规划。")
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
	// 规划即校验:白名单外的动作在执行前就拒绝,整份计划作废(不静默剔除)
	for _, s := range p.Steps {
		if _, err := e.stepRequest(s); err != nil {
			return plan{}, m, fmt.Errorf("计划步骤 %q 非法: %w", s.Name, err)
		}
	}
	return p, m, nil
}

// executePlan 顺序执行计划,每步都是本任务 evidence_actions 的白名单动作;
// 工具未注册直接报错,不允许 nil 调用。
func (e *Engine) executePlan(ctx context.Context, p plan, m *Metrics) ([]planStepResult, error) {
	tool, ok := e.Toolbox.Get(evidenceToolName)
	if !ok {
		return nil, fmt.Errorf("tool %q not registered", evidenceToolName)
	}
	// A09:工具预算只按工具次数判断,不被刚完成的 LLM 规划调用误挡
	if err := e.checkToolBudget(m); err != nil {
		return nil, err
	}
	var out []planStepResult
	for _, s := range p.Steps {
		m.Steps.Add(1)
		if err := e.checkToolBudget(m); err != nil {
			return nil, err // A09:每步前检查,不因步数多绕过预算
		}
		m.ToolCalls.Add(1)
		req, err := e.stepRequest(s)
		psr := planStepResult{name: s.Name, command: fmt.Sprintf("%s target=%s pattern=%q", s.Action, s.Target, s.Pattern)}
		if err == nil {
			var args []byte
			args, err = json.Marshal(req)
			if err == nil {
				var res string
				if err := e.Throttle(ctx); err != nil {
					return nil, err // 限流:工具执行前消耗令牌
				}
				res, err = tool.Execute(ctx, string(args))
				psr.output = res
			}
		}
		if err != nil {
			psr.err = err.Error()
			// 基础设施失败(Docker/镜像/运行器)不反思补证,交 B03 调度重试;
			// 证据层错误(未知 ID/无匹配)才进入反思。
			// 只有 RunnerFailureError 的固定文案才算基础设施失败;
			// 普通 "docker unavailable" 等运行器外错误仍走反思(B03 会分类处理)
			psr.infraErr = strings.Contains(psr.err, "sandbox runner failed (exit")
		}
		e.logf("  [step] %s -> %s\n", s.Name, oneLine(psr.output))
		out = append(out, psr)
	}
	return out, nil
}

// synthesizePlan 汇总全部步骤结果,一次调用合成报告;返回草稿协议与有界原文(任务5)。
func (e *Engine) synthesizePlan(ctx context.Context, alert Alert, results []planStepResult, hint string, m *Metrics) (Report, *ReportDraft, string, error) {
	m.LLMCalls.Add(1)
	if exceeded := e.Budget.withDefaults().exceeded(m.LLMCalls.Load(), m.ToolCalls.Load()); exceeded != "" {
		return Report{}, nil, "", fmt.Errorf("预算中止:%s", exceeded)
	}
	var b strings.Builder
	b.WriteString(e.systemPrefix(synthesisPrompt()))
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
		return Report{}, nil, "", err
	}
	return parseReport(reply.Content), ParseReportDraft(reply.Content), BoundText(reply.Content, 2000), nil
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
