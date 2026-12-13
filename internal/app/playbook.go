package app

// D06:人工修复预案 —— 把 Runbook 建议整理为带依据、前置条件、影响范围与回滚的
// 人工预案输出。平台只诊断与记账,预案由运维者独立核对后人工执行。

import (
	"fmt"
	"strings"

	"akira-reference/internal/diagnosis"
	"akira-reference/internal/model"
	"akira-reference/internal/runbook"
)

// RenderPlaybook 按事件生成人工预案文本:
// 依据 = 报告的证据引用(可逐条核对),步骤 = 报告建议动作,
// 前置条件/影响范围/回滚 = 命中的 Runbook(D06);未命中 runbook 时以提示替代。
func RenderPlaybook(inc *model.Incident, payload string) (string, error) {
	rep, err := diagnosis.ParseReportLoose(payload)
	if err != nil {
		return "", fmt.Errorf("报告载荷损坏: %w", err)
	}
	var rb *runbook.Runbook
	if rep.RunbookID != "" {
		for _, r := range runbook.Defaults() {
			if r.ID == rep.RunbookID {
				rb = r
				break
			}
		}
	}
	var b strings.Builder
	fmt.Fprintf(&b, "=== 人工修复预案 事件 %s ===\n", inc.ID)
	fmt.Fprintf(&b, "状态: %s  级别: %s  规则: %s\n", inc.Status, inc.Severity, inc.RuleID)
	fmt.Fprintf(&b, "摘要: %s\n", rep.Summary)
	fmt.Fprintf(&b, "根因: %s\n\n", rep.RootCause)

	b.WriteString("[依据] 每条证据请逐条核对后继续:\n")
	if len(rep.Evidence) == 0 {
		b.WriteString("  (报告无证据引用 —— 请先复核,不要直接执行)\n")
	} else {
		for _, ev := range rep.Evidence {
			fmt.Fprintf(&b, "  - %s\n", ev)
		}
	}
	if rb != nil {
		fmt.Fprintf(&b, "\n[前置条件] (%s)\n  %s\n", rb.ID, nonEmpty(rb.Preconditions, "本预案未声明前置条件,请自行确认现场。"))
		fmt.Fprintf(&b, "\n[影响范围]\n  %s\n", nonEmpty(rb.Impact, "本预案未声明影响范围,请自行评估。"))
		fmt.Fprintf(&b, "\n[回滚步骤]\n  %s\n", nonEmpty(rb.Rollback, "本预案未声明回滚步骤,执行前请准备备份。"))
	} else {
		b.WriteString("\n[前置条件/影响范围/回滚] 未命中 Runbook,请按现场经验补充后再执行。\n")
	}
	b.WriteString("\n[建议动作] 平台不自动执行;每条动作由人工执行并在审批台账留痕:\n")
	if len(rep.Actions) == 0 {
		b.WriteString("  (无建议动作)\n")
	} else {
		for i, a := range rep.Actions {
			fmt.Fprintf(&b, "  #%d %s\n", i, a)
		}
	}
	return b.String(), nil
}

func nonEmpty(s, fallback string) string {
	if strings.TrimSpace(s) == "" {
		return fallback
	}
	return s
}
