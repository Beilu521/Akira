package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"time"
)

// RetryableError 标记可重试的工具错误(上游抖动);
// 黑名单拦截/参数错误不包装,重试无意义。
type RetryableError struct{ Err error }

func (e *RetryableError) Error() string { return e.Err.Error() }
func (e *RetryableError) Unwrap() error { return e.Err }

// Metrics 统计单次诊断的调用开销。
type Metrics struct {
	LLMCalls  atomic.Int64
	ToolCalls atomic.Int64
	Steps     atomic.Int64
}

func (m *Metrics) add(o *Metrics) {
	m.LLMCalls.Add(o.LLMCalls.Load())
	m.ToolCalls.Add(o.ToolCalls.Load())
	m.Steps.Add(o.Steps.Load())
}

// Result 是单次诊断的产出。
type Result struct {
	Mode      string // react | workflow | workflow->plan | plan
	RunbookID string // workflow 模式命中时非空
	Report    Report
}

// Engine 组装诊断策略:LLM 与沙箱工具注入,模式只决定"谁决定取证步骤"。
type Engine struct {
	LLM        LLM
	Toolbox    *Toolbox
	Retriever  Retriever
	Runbooks   []*Runbook
	MaxSteps   int
	MatchScore float64
}

// Diagnose 按模式分发。
func (e *Engine) Diagnose(ctx context.Context, mode string, alert Alert) (Result, *Metrics, error) {
	switch mode {
	case "react":
		return e.runReact(ctx, alert)
	case "workflow":
		return e.runWorkflow(ctx, alert)
	case "plan":
		return e.runPlan(ctx, alert)
	default:
		return Result{}, &Metrics{}, fmt.Errorf("unknown mode %q (react|workflow|plan)", mode)
	}
}

// runReact 自由 ReAct 循环:模型自主决定每一步取证。
func (e *Engine) runReact(ctx context.Context, alert Alert) (Result, *Metrics, error) {
	m := &Metrics{}
	msgs := []Msg{
		{Role: "system", Content: reactSystemPrompt() + "\n\n" + alert.prompt()},
		{Role: "user", Content: "诊断这条告警:先取证,再输出 JSON 报告。"},
	}
	final := ""
	for step := 1; step <= e.MaxSteps; step++ {
		if err := ctx.Err(); err != nil {
			return Result{}, m, err
		}
		m.Steps.Add(1)
		m.LLMCalls.Add(1)
		reply, err := e.LLM.Chat(ctx, msgs, e.Toolbox.Defs())
		if err != nil {
			return Result{}, m, fmt.Errorf("LLM call: %w", err)
		}
		if reply.ToolName == "" {
			final = reply.Content
			break
		}
		t, ok := e.Toolbox.Get(reply.ToolName)
		if !ok {
			msgs = append(msgs,
				Msg{Role: "assistant", Content: "调用工具 " + reply.ToolName},
				Msg{Role: "tool", Content: "错误:未知工具 " + reply.ToolName})
			continue
		}
		m.ToolCalls.Add(1)
		out, err := e.execTool(ctx, t, reply.ToolArgs)
		if err != nil {
			out = "工具出错:" + err.Error() // 错误原文回灌对话,由模型自行纠正
		}
		fmt.Printf("  [tool] %s(%s)\n  [out] %s\n", reply.ToolName, oneLine(reply.ToolArgs), oneLine(out))
		msgs = append(msgs,
			Msg{Role: "assistant", Content: "调用工具 " + reply.ToolName},
			Msg{Role: "tool", Content: out})
	}
	if final == "" {
		final = fallbackReportJSON
	}
	return Result{Mode: "react", Report: parseReport(final)}, m, nil
}

// execTool 对可重试错误做指数退避;其余错误原样上抛。
func (e *Engine) execTool(ctx context.Context, t Tool, args string) (string, error) {
	for attempt := 0; ; attempt++ {
		out, err := t.Execute(ctx, args)
		if err == nil {
			return out, nil
		}
		var re *RetryableError
		if attempt < 2 && errors.As(err, &re) {
			backoff := 100 * time.Millisecond << attempt
			select {
			case <-ctx.Done():
				return "", ctx.Err()
			case <-time.After(backoff):
			}
			continue
		}
		return "", err
	}
}

const fallbackReportJSON = `{"summary":"步数用尽,未产出结论","root_cause":"未知","severity":"P3","evidence":[],"actions":["人工介入排查"],"runbook_id":""}`

func reactSystemPrompt() string {
	return "你是运维诊断 Agent。\n" +
		"只能通过 sandbox_exec 对 /evidence 下的证据文件取证,禁止臆测。\n" +
		"结论必须引用取证输出原文。\n" +
		"最终回答必须只输出一个 JSON 对象:\n" +
		`{"summary":"...","root_cause":"...","severity":"P0~P3","evidence":["..."],"actions":["..."],"runbook_id":""}`
}

func synthesisPrompt() string {
	return "ROLE: synthesis\n你是运维诊断 Agent。基于告警与取证结果输出结论。\n" +
		"结论必须引用取证输出原文;最终回答必须只输出一个 JSON 对象:\n" +
		`{"summary":"...","root_cause":"...","severity":"P0~P3","evidence":["..."],"actions":["..."],"runbook_id":""}`
}

func planSystemPrompt() string {
	return "ROLE: planner\n你是运维取证规划器。为给定告警设计最多 5 条只读取证命令," +
		"命令将在无网络的一次性容器内对 /evidence 执行。\n" +
		"最终回答必须只输出一个 JSON 对象:\n" +
		`{"steps":[{"name":"...","command":"..."}]}`
}

// Report 是强制结构化的诊断报告;解析失败时降级包装,链路不死在 schema 上。
type Report struct {
	Summary   string   `json:"summary"`
	RootCause string   `json:"root_cause"`
	Severity  string   `json:"severity"`
	Evidence  []string `json:"evidence"`
	Actions   []string `json:"actions"`
	RunbookID string   `json:"runbook_id,omitempty"`
}

func parseReport(s string) Report {
	var r Report
	if err := json.Unmarshal([]byte(extractJSON(s)), &r); err != nil {
		return Report{Summary: oneLine(s), RootCause: "(未按 JSON Schema 输出,降级展示原文)"}
	}
	return r
}

// extractJSON 截取回复中的第一个 JSON 对象。
func extractJSON(s string) string {
	start := strings.Index(s, "{")
	end := strings.LastIndex(s, "}")
	if start >= 0 && end > start {
		return s[start : end+1]
	}
	return s
}

func oneLine(s string) string {
	s = strings.ReplaceAll(s, "\n", " ")
	if rs := []rune(s); len(rs) > 80 {
		s = string(rs[:80]) + "..."
	}
	return s
}
