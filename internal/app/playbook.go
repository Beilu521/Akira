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

	// 迭代 E:演练核对清单 —— 每条动作给出"执行后如何确认有效"的核对方法,
	// 来源是命中 Runbook 的证据正则;无 Runbook 时给通用核对,保证预案可独立演练。
	b.WriteString("\n[演练核对] 每条动作执行后,按以下方式 dry-run 确认效果:\n")
	if rb != nil && len(rb.Steps) > 0 {
		for _, st := range rb.Steps {
			if st.Evidence != "" {
				fmt.Fprintf(&b, "  - 再次取证后,证据正则 `%s` 对新日志不再命中(或命中量显著下降)即视为生效\n", st.Evidence)
			}
		}
	} else if rb != nil {
		fmt.Fprintf(&b, "  - 按知识指引复核: %s\n", rb.Guidance)
	} else {
		b.WriteString("  - 通用核对:向原日志追加同类故障行,确认不再产生新事件或级别下降\n")
	}
	return b.String(), nil
}

// CheckPlaybook 校验预案完整性(迭代 E,playbook --check):
// 返回缺失项列表;空列表 = 预案可直接用于演练。
func CheckPlaybook(inc *model.Incident, payload string) []string {
	var missing []string
	rep, err := diagnosis.ParseReportLoose(payload)
	if err != nil {
		return []string{"报告载荷损坏,无法生成预案"}
	}
	if strings.TrimSpace(rep.Summary) == "" {
		missing = append(missing, "报告缺 summary")
	}
	if len(rep.Evidence) == 0 {
		missing = append(missing, "报告无证据引用(依据不可核对)")
	}
	if len(rep.Actions) == 0 {
		missing = append(missing, "报告无建议动作")
	}
	if rep.RunbookID == "" {
		missing = append(missing, "未命中 Runbook(缺前置条件/影响范围/回滚)")
	} else {
		for _, r := range runbook.Defaults() {
			if r.ID != rep.RunbookID {
				continue
			}
			if strings.TrimSpace(r.Preconditions) == "" {
				missing = append(missing, "Runbook "+r.ID+" 缺前置条件")
			}
			if strings.TrimSpace(r.Impact) == "" {
				missing = append(missing, "Runbook "+r.ID+" 缺影响范围")
			}
			if strings.TrimSpace(r.Rollback) == "" {
				missing = append(missing, "Runbook "+r.ID+" 缺回滚步骤")
			}
			break
		}
	}
	return missing
}

func nonEmpty(s, fallback string) string {
	if strings.TrimSpace(s) == "" {
		return fallback
	}
	return s
}
