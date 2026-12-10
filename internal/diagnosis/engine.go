// Package diagnosis 实现告警诊断的三种策略:ReAct 自由循环、Workflow 剧本路由、
// Plan-Execute-Replan 动态规划。LLM 与工具全部注入,本库不解析 flags、
// 不读取环境变量、不调用 os.Exit;装配入口在 internal/app,CLI 入口在 cmd/akira。
package diagnosis

import (
	"context"
	"fmt"
	"sync/atomic"

	"akira-reference/internal/llm"
	"akira-reference/internal/runbook"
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

// LLM 是诊断引擎依赖的对话接口;实现见 internal/llm(DiagnosisClient/DiagnosisMock)。
type LLM interface {
	Chat(ctx context.Context, msgs []llm.Message, tools []llm.ToolDefinition) (llm.LLMReply, error)
}

// Retriever 按 query 选出最相关的 runbook;实现见 internal/runbook。
type Retriever interface {
	Search(query string, topK int) []runbook.Match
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
	MaxSteps   int
	MatchScore float64
	// Logf 可选的过程日志(工具调用/步骤执行);nil 时库保持静默。
	Logf func(format string, args ...any)
}

func (e *Engine) logf(format string, args ...any) {
	if e.Logf != nil {
		e.Logf(format, args...)
	}
}

// sandboxToolName 是 workflow/plan 模式执行取证步骤所用的注册工具名。
const sandboxToolName = "sandbox_exec"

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
