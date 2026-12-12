package diagnosis

// 报告 v2 协议(改进计划任务5):
//   - 模型只输出证据 ID 与起止行号(ReportDraft);
//   - 程序用当前快照生成规范引用(SnapshotID/SHA256/Excerpt 以 Set.MakeRef 为准);
//   - 校验失败保留有界原文并进入 needs_review;成功报告 schema_version=2。
// 确定性校验只证明"引用真实、属于本任务、格式有效",不证明因果正确。

import (
	"encoding/json"
	"fmt"
	"strings"

	"akira-reference/internal/model"
)

// EvidenceRequest 是模型给出的待验证引用请求。
type EvidenceRequest struct {
	ID        string `json:"id"`
	StartLine int64  `json:"start_line"`
	EndLine   int64  `json:"end_line"`
}

// ReportDraft 是模型输出的报告草稿(严格解析在 ParseReportDraft)。
type ReportDraft struct {
	Summary   string            `json:"summary"`
	RootCause string            `json:"root_cause"`
	Severity  string            `json:"severity"`
	Evidence  []EvidenceRequest `json:"evidence"`
	Actions   []string          `json:"actions"`
	RunbookID string            `json:"runbook_id,omitempty"`
}

// ReportV2 是通过校验后的最终报告载荷(schema_version=2)。
type ReportV2 struct {
	SchemaVersion int                 `json:"schema_version"`
	Summary       string              `json:"summary"`
	RootCause     string              `json:"root_cause"`
	Severity      string              `json:"severity"`
	Evidence      []model.EvidenceRef `json:"evidence"`
	Actions       []string            `json:"actions"`
	RunbookID     string              `json:"runbook_id,omitempty"`
}

// ParseReportDraft 从模型回复中解析草稿;仅当 evidence 为对象数组(新协议)时返回非 nil。
// 自由文本/旧格式(字符串数组)返回 nil —— 调用方按旧链路处理并标记 needs_review。
func ParseReportDraft(raw string) *ReportDraft {
	var probe struct {
		Evidence []json.RawMessage `json:"evidence"`
	}
	if err := json.Unmarshal([]byte(extractJSON(raw)), &probe); err != nil {
		return nil
	}
	if len(probe.Evidence) == 0 {
		return nil
	}
	for _, e := range probe.Evidence {
		var obj map[string]any
		if err := json.Unmarshal(e, &obj); err != nil {
			return nil // 字符串元素 = 旧格式
		}
		if _, ok := obj["id"]; !ok {
			return nil
		}
	}
	var d ReportDraft
	if err := json.Unmarshal([]byte(extractJSON(raw)), &d); err != nil {
		return nil
	}
	return &d
}

// ParseReportLoose 解析报告(旧字符串 evidence 与新对象 evidence 都接受),
// 供审批/仪表盘等服务读取报告动作清单。
func ParseReportLoose(raw string) (Report, error) {
	var shim struct {
		Summary   string            `json:"summary"`
		RootCause string            `json:"root_cause"`
		Severity  string            `json:"severity"`
		Evidence  []json.RawMessage `json:"evidence"`
		Actions   []string          `json:"actions"`
		RunbookID string            `json:"runbook_id"`
	}
	if err := json.Unmarshal([]byte(extractJSON(raw)), &shim); err != nil {
		return Report{}, err
	}
	r := Report{Summary: shim.Summary, RootCause: shim.RootCause, Severity: shim.Severity,
		Evidence: []string{}, Actions: shim.Actions, RunbookID: shim.RunbookID}
	for _, e := range shim.Evidence {
		var str string
		if json.Unmarshal(e, &str) == nil {
			r.Evidence = append(r.Evidence, str)
			continue
		}
		var ev struct {
			ID    string `json:"id"`
			Start int64  `json:"start_line"`
			End   int64  `json:"end_line"`
		}
		if json.Unmarshal(e, &ev) == nil {
			r.Evidence = append(r.Evidence, fmt.Sprintf("%s:%d-%d", ev.ID, ev.Start, ev.End))
		}
	}
	return r, nil
}

// ValidateDraftShape 结构校验:必填、枚举、长度、条数上限(引用存在性由 gate 校验)。
func ValidateDraftShape(d ReportDraft) []string {
	var issues []string
	add := func(f string, a ...any) { issues = append(issues, fmt.Sprintf(f, a...)) }
	if strings.TrimSpace(d.Summary) == "" {
		add("summary 为空")
	}
	if len([]rune(d.Summary)) > ReportLimits.Summary {
		add("summary 超长(%d > %d)", len([]rune(d.Summary)), ReportLimits.Summary)
	}
	if strings.TrimSpace(d.RootCause) == "" {
		add("root_cause 为空")
	}
	if len([]rune(d.RootCause)) > ReportLimits.RootCause {
		add("root_cause 超长(%d > %d)", len([]rune(d.RootCause)), ReportLimits.RootCause)
	}
	if !SeveritySet[d.Severity] {
		add("severity 非法: %q (允许 P0-P3)", d.Severity)
	}
	if len(d.Evidence) > ReportLimits.Evidence {
		add("evidence 条数超限(%d > %d)", len(d.Evidence), ReportLimits.Evidence)
	}
	for i, e := range d.Evidence {
		if e.ID == "" {
			add("evidence[%d] 缺少 id", i)
			continue
		}
		if e.StartLine < 1 || e.EndLine < e.StartLine {
			add("evidence[%d] 行号范围无效: %d-%d", i, e.StartLine, e.EndLine)
		}
	}
	if len(d.Actions) > ReportLimits.Actions {
		add("actions 条数超限(%d > %d)", len(d.Actions), ReportLimits.Actions)
	}
	for i, a := range d.Actions {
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

// NewReportV2 用规范引用组装最终报告(schema_version=2)。
func NewReportV2(d ReportDraft, refs []model.EvidenceRef) ReportV2 {
	if refs == nil {
		refs = []model.EvidenceRef{}
	}
	return ReportV2{
		SchemaVersion: 2,
		Summary:       d.Summary,
		RootCause:     d.RootCause,
		Severity:      d.Severity,
		Evidence:      refs,
		Actions:       d.Actions,
		RunbookID:     d.RunbookID,
	}
}

// BoundText 有界保留原文(用于 needs_review 排查,不超过 max 字符)。
func BoundText(s string, max int) string {
	if rs := []rune(s); len(rs) > max {
		return string(rs[:max]) + "...[truncated]"
	}
	return s
}

// ClassifyReportFailure 在报告未解析为草稿(Draft==nil)时给出稳定的失败原因码。
// 仅做结构判定,不接触证据;有界原文由调用方保存。
func ClassifyReportFailure(raw string) string {
	if strings.TrimSpace(raw) == "" {
		return "report_empty"
	}
	var probe struct {
		Summary  string            `json:"summary"`
		Evidence []json.RawMessage `json:"evidence"`
	}
	if err := json.Unmarshal([]byte(extractJSON(raw)), &probe); err != nil {
		return "report_invalid_json"
	}
	if strings.Contains(probe.Summary, "步数用尽") {
		return "report_steps_exhausted"
	}
	if len(probe.Evidence) == 0 {
		return "report_empty_evidence"
	}
	// evidence 有内容但不是"含 id 的对象数组" → 旧字符串引用格式
	for _, e := range probe.Evidence {
		var obj map[string]any
		if json.Unmarshal(e, &obj) != nil {
			return "report_legacy_evidence"
		}
		if _, ok := obj["id"]; !ok {
			return "report_legacy_evidence"
		}
	}
	return "report_draft_incomplete"
}
