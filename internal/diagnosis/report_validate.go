package diagnosis

// 报告校验(手册 §7.12):只输出证据可支撑的结论 ——
// 必填字段、枚举、长度上限、证据引用存在性;校验失败不阻断主链路,
// 由调度器写入 needs_review 并保留原始响应的受限副本供排障。

import (
	"fmt"
	"strings"
)

// ReportLimits 是报告字段的硬上限;超出即视为异常输出。
var ReportLimits = struct {
	Summary   int
	RootCause int
	Evidence  int
	Actions   int
	ActionLen int
}{Summary: 500, RootCause: 1000, Evidence: 20, Actions: 10, ActionLen: 200}

// SeveritySet 允许的严重级别集合。
var SeveritySet = map[string]bool{"P0": true, "P1": true, "P2": true, "P3": true}

// ValidateReport 校验报告结构与证据引用:
// evidenceKnown 为 nil 时跳过存在性校验(无证据协议的链路);
// 返回问题列表;非空即 needs_review。
func ValidateReport(r Report, evidenceKnown func(id string) bool) []string {
	var issues []string
	add := func(format string, args ...any) {
		issues = append(issues, fmt.Sprintf(format, args...))
	}
	if strings.TrimSpace(r.Summary) == "" {
		add("summary 为空")
	}
	if len([]rune(r.Summary)) > ReportLimits.Summary {
		add("summary 超长(%d > %d)", len([]rune(r.Summary)), ReportLimits.Summary)
	}
	if strings.TrimSpace(r.RootCause) == "" {
		add("root_cause 为空")
	}
	if len([]rune(r.RootCause)) > ReportLimits.RootCause {
		add("root_cause 超长(%d > %d)", len([]rune(r.RootCause)), ReportLimits.RootCause)
	}
	if !SeveritySet[r.Severity] {
		add("severity 非法: %q (允许 P0-P3)", r.Severity)
	}
	if len(r.Evidence) > ReportLimits.Evidence {
		add("evidence 条数超限(%d > %d)", len(r.Evidence), ReportLimits.Evidence)
	}
	for i, ev := range r.Evidence {
		if strings.TrimSpace(ev) == "" {
			add("evidence[%d] 为空", i)
			continue
		}
		if evidenceKnown != nil && !evidenceKnown(ev) {
			add("evidence[%d] 引用未知证据: %q", i, ev)
		}
	}
	if len(r.Actions) > ReportLimits.Actions {
		add("actions 条数超限(%d > %d)", len(r.Actions), ReportLimits.Actions)
	}
	for i, a := range r.Actions {
		if strings.TrimSpace(a) == "" {
			add("actions[%d] 为空", i)
			continue
		}
		if len([]rune(a)) > ReportLimits.ActionLen {
			add("actions[%d] 超长(%d > %d)", i, len([]rune(a)), ReportLimits.ActionLen)
		}
	}
	return issues
}
