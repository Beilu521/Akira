// Package diagnosis 实现告警诊断的三种策略:ReAct 自由循环、Workflow 剧本路由、
// Plan-Execute-Replan 动态规划。LLM 与工具全部注入,本库不解析 flags、
// 不读取环境变量、不调用 os.Exit;装配入口在 internal/app,CLI 入口在 cmd/akira。
package diagnosis

import (
	"context"
	"fmt"
	"sync/atomic"

	"akira/internal/llm"
	"akira/internal/model"
	"akira/internal/runbook"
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

// Result 是单次诊断的产出。Draft/RawReply 为任务5草稿协议:
// Draft 非 nil 表示模型按新协议(evidence 为对象数组)输出,由调度器经
// ValidateReportForSet 生成 schema_version=2 报告;RawReply 为有界原文。
type Result struct {
	Mode      string // react | workflow | workflow->plan | plan
	RunbookID string // workflow 模式命中时非空
	Report    Report
	Draft     *ReportDraft
	RawReply  string
	// Reflection 反思记录(任务9):nil = 未触发;Used = 下一轮规划确实读取了该内容
	Reflection     *Reflection
	ReflectionUsed bool
}

// Engine 组装诊断策略:LLM 与沙箱工具注入,模式只决定"谁决定取证步骤"。
// 任务级上下文(任务3):ContextNote 注入可用证据清单;ResolveEvidence 把
// runbook/计划步骤的目标名解析为本任务 evidence_id —— 两者由 BuildJobEngine 注入,
// 缺失时 workflow/plan 直接报错,不静默降级。
type Engine struct {
	LLM        LLM
	Toolbox    *Toolbox
	Retriever  Retriever
	MaxSteps   int
	MatchScore float64
	// Logf 可选的过程日志(工具调用/步骤执行);nil 时库保持静默。
	Logf func(format string, args ...any)
	// ContextNote 每任务证据上下文(可用 evidence_id 清单),注入全部 system 提示。
	ContextNote string
	// ResolveEvidence 解析步骤目标名 → 本任务 evidence_id;nil = 无任务级证据上下文。
	ResolveEvidence func(target string) (string, error)
	// Budget 单次诊断调用预算(任务9):所有模式共用,重规划不能绕过。
	Budget  Budget
	Limiter *CallLimiter // 进程内令牌桶限流(可选,perSec<=0 不限)
	// ReadLedger 本任务"实际读过的证据行"账本(A02):报告引用必须落在其中。
	// 由 BuildJobEngine 在任务级工具箱创建时注入;nil 表示无账本(独立引擎)。
	ReadLedger *model.ReadLedger
}

func (e *Engine) logf(format string, args ...any) {
	if e.Logf != nil {
		e.Logf(format, args...)
	}
}

// throttle 在每次外部调用(LLM Chat / 工具执行 / 重试)前消耗一个限流令牌。
// 未配置限流(nil)时无操作;等待超过任务截止时间由 ctx 放弃。
func (e *Engine) Throttle(ctx context.Context) error {
	return e.Limiter.Wait(ctx)
}

// checkBudget 在每次外部调用(LLM 或工具)前统一检查单次尝试预算(A09)。
// 三模式(react/workflow/plan)与重规划都调用它,预算不因分支遗漏而绕过;
// 已用 llm 次时准备第 llm+1 次,达到上限即停止(刚好用完最后一次是允许的)。
func (e *Engine) checkBudget(m *Metrics) error {
	if reason := e.Budget.withDefaults().exceeded(m.LLMCalls.Load(), m.ToolCalls.Load()); reason != "" {
		return fmt.Errorf("预算中止:%s", reason)
	}
	return nil
}

// checkToolBudget 只检查工具预算(同一轮里 LLM 已计 1 次,工具不应被 LLM 上限误挡)。
func (e *Engine) checkToolBudget(m *Metrics) error {
	b := e.Budget.withDefaults()
	if tool := m.ToolCalls.Load(); tool >= b.MaxToolCalls {
		return fmt.Errorf("预算中止:工具调用预算用尽(%d/%d)", tool, b.MaxToolCalls)
	}
	return nil
}

// evidenceToolName 是三种模式统一使用的注册工具名(任务3:白名单动作)。
const evidenceToolName = "evidence_actions"

// resolveEvidenceID 解析步骤目标;无任务级上下文时明确报错。
func (e *Engine) resolveEvidenceID(target string) (string, error) {
	if e.ResolveEvidence == nil {
		return "", fmt.Errorf("engine 缺少任务级证据上下文(需要 job engine)")
	}
	return e.ResolveEvidence(target)
}

// systemPrefix 组装 system 提示的公共前缀:角色提示 + 证据清单注记。
func (e *Engine) systemPrefix(rolePrompt string) string {
	if e.ContextNote == "" {
		return rolePrompt
	}
	return rolePrompt + "\n\n" + e.ContextNote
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
