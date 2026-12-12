package diagnosis

// 反思增强规划(改进计划任务9):评估 -> 反思 -> 下一次尝试读取反思。
// 反思由确定性规则产生(缺失证据/无匹配/工具失败/引用异常),
// 不由模型一句"没有问题"绕过;动作仍来自白名单;默认最多一次补充取证。

import (
	"fmt"
	"strings"
)

// Reflection 是一轮评估后的结构化反思记录。
type Reflection struct {
	FailureKind     string   // evidence_missing | no_match | tool_error
	MissingEvidence []string // 缺失的症状/证据描述
	NextChecks      []string // 建议的下一步核查(白名单动作意图)
	AvoidActions    []string // 上一轮已证明无效的动作摘要
}

// 反思失败类别常量。
const (
	ReflectEvidenceMissing = "evidence_missing"
	ReflectNoMatch         = "no_match"
	ReflectToolError       = "tool_error"
	// ReflectInfrastructure 表示运行器/基础设施失败(C01):不可通过补证解决,
	// 不生成语言反思,直接交调度层按 B03 重试。
	ReflectInfrastructure = "infrastructure"
)

// MaxReflectionRounds 默认最多一次补充取证(保持任务总 deadline)。
const MaxReflectionRounds = 1

// AssessRound 用确定性规则评估一轮执行结果;
// 返回 nil 表示事实已足够(有非空输出),不需要反思。
func AssessRound(results []planStepResult) *Reflection {
	if len(results) == 0 {
		return nil
	}
	var toolErrs, infraErrs, empty, nonEmpty int
	var avoid []string
	for _, r := range results {
		if r.err != "" {
			if r.infraErr {
				infraErrs++
			} else {
				toolErrs++
			}
			avoid = append(avoid, fmt.Sprintf("%s(%s)", r.name, oneLine(r.command)))
			continue
		}
		if strings.TrimSpace(r.output) == "" {
			empty++
			avoid = append(avoid, fmt.Sprintf("%s(%s)", r.name, oneLine(r.command)))
			continue
		}
		nonEmpty++
	}
	if nonEmpty > 0 {
		return nil // 有真实输出:交给合成与引用校验,不额外反思
	}
	if infraErrs == len(results) {
		// 全部是基础设施失败:补证无法解决,不生成语言反思(C01)
		return &Reflection{
			FailureKind:     ReflectInfrastructure,
			MissingEvidence: []string{"运行器/基础设施不可用,证据未采集"},
			NextChecks:      []string{"交调度层重试,不新增取证动作"},
			AvoidActions:    avoid,
		}
	}
	if toolErrs == len(results) {
		return &Reflection{
			FailureKind:     ReflectToolError,
			MissingEvidence: []string{"工具层失败,未取得任何输出"},
			NextChecks:      []string{"检查证据 ID 与清单是否匹配后重试 list_evidence"},
			AvoidActions:    avoid,
		}
	}
	return &Reflection{
		FailureKind:     ReflectNoMatch,
		MissingEvidence: []string{"取证输出为空,未找到与告警症状相关的行"},
		NextChecks:      []string{"用更宽的 pattern 重新 search_lines,或 tail_lines 查看最新日志尾部"},
		AvoidActions:    avoid,
	}
}

// PromptBlock 把反思渲染进下一轮规划提示(明确标注,便于测试断言被使用)。
func (r *Reflection) PromptBlock() string {
	if r == nil {
		return ""
	}
	var b strings.Builder
	b.WriteString("[REFLECTION 上一轮反思]\n")
	fmt.Fprintf(&b, "- 失败类别: %s\n", r.FailureKind)
	if len(r.MissingEvidence) > 0 {
		fmt.Fprintf(&b, "- 缺失证据: %s\n", strings.Join(r.MissingEvidence, "; "))
	}
	if len(r.NextChecks) > 0 {
		fmt.Fprintf(&b, "- 下一步建议: %s\n", strings.Join(r.NextChecks, "; "))
	}
	if len(r.AvoidActions) > 0 {
		fmt.Fprintf(&b, "- 避免重复: %s\n", strings.Join(r.AvoidActions, "; "))
	}
	b.WriteString("下一轮计划必须回应以上反思;动作仍仅限白名单。")
	return b.String()
}

// Budget 是单次诊断的调用预算(所有模式共用,重规划不能绕过)。
type Budget struct {
	MaxLLMCalls  int64
	MaxToolCalls int64
}

// DefaultBudget 预算默认值。
var DefaultBudget = Budget{MaxLLMCalls: 8, MaxToolCalls: 16}

func (b Budget) withDefaults() Budget {
	if b.MaxLLMCalls <= 0 {
		b.MaxLLMCalls = DefaultBudget.MaxLLMCalls
	}
	if b.MaxToolCalls <= 0 {
		b.MaxToolCalls = DefaultBudget.MaxToolCalls
	}
	return b
}

// budgetExceeded 返回超出预算的描述;空串表示未超。
func (b Budget) exceeded(llm, tool int64) string {
	if llm >= b.MaxLLMCalls {
		return fmt.Sprintf("llm 调用预算用尽(%d/%d)", llm, b.MaxLLMCalls)
	}
	if tool >= b.MaxToolCalls {
		return fmt.Sprintf("工具调用预算用尽(%d/%d)", tool, b.MaxToolCalls)
	}
	return ""
}
