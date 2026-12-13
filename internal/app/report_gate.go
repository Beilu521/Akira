package app

// ReportGate(改进计划任务5):在当前任务上下文校验报告草稿,
// 用当前快照生成规范引用 —— 不使用全局"当前证据"。
// 确定性校验只证明引用真实、属于本任务、格式有效;因果准确性交评估与人工复核。

import (
	"encoding/json"
	"fmt"
	"strings"

	"akira-reference/internal/diagnosis"
	"akira-reference/internal/evidence"
	"akira-reference/internal/model"
)

// ValidateReportForSet 校验草稿并生成 schema_version=2 报告;
// issues 非空时调用方必须进入 needs_review,不得标 succeeded。
func ValidateReportForSet(draft diagnosis.ReportDraft, set *evidence.Set) (diagnosis.ReportV2, []string) {
	issues := diagnosis.ValidateDraftShape(draft)
	var refs []model.EvidenceRef
	for i, r := range draft.Evidence {
		if r.ID == "" || r.StartLine < 1 || r.EndLine < r.StartLine {
			continue // 结构问题已由 ValidateDraftShape 记录
		}
		ref, err := set.MakeRef(r.ID, r.StartLine, r.EndLine)
		if err != nil {
			issues = append(issues, fmt.Sprintf("evidence[%d] 引用无效: %v", i, err))
			continue
		}
		if err := set.Verify(ref); err != nil {
			issues = append(issues, fmt.Sprintf("evidence[%d] 校验失败: %v", i, err))
			continue
		}
		refs = append(refs, ref)
	}
	if len(refs) == 0 {
		issues = append(issues, "报告没有任何有效证据引用")
	}
	return diagnosis.NewReportV2(draft, refs), issues
}

// PublishDecision 是平台任务报告发布的唯一判定结果。
// 只有 CanPublish=true 才能写 succeeded;其余一律进入 needs_review。
type PublishDecision struct {
	CanPublish    bool
	SchemaVersion int
	Reason        string // 稳定原因码,写入复核载荷的 reason 字段
	Issues        []string
	RefCount      int    // 可发布时通过校验的引用数
	Payload       string // 可发布时为 schema2 报告;需复核时为有界复核载荷
}

const reviewRawLimit = 2000

// reviewPayloadLimit 是复核载荷的最终字节上限(F03):
// 先限字段再序列化,超限按 draft → issues → raw 的顺序逐级降级,
// 任何情况下落库载荷都是可解析的完整 JSON —— 截断整个 JSON 会让复核原因不可读。
const reviewPayloadLimit = 4096

// buildReviewPayload 构造 needs_review 的有界载荷:顶层 status/reason/summary/root_cause
// 让 API 与页面无需解析嵌套即可显示复核原因;draft/issues/raw 保留有界原文供排查。
func buildReviewPayload(reason string, issues []string, raw string, draft *diagnosis.ReportDraft) string {
	summary := "报告未通过校验,需人工复核"
	rootCause := reason
	if len(issues) > 0 {
		rootCause = reason + ": " + strings.Join(issues, "; ")
	}
	m := map[string]any{
		"status":     model.IncidentNeedsReview,
		"reason":     reason,
		"summary":    summary,
		"root_cause": diagnosis.BoundText(rootCause, 500),
		"issues":     boundIssues(issues),
		"raw":        diagnosis.BoundText(raw, reviewRawLimit),
	}
	if draft != nil {
		m["draft"] = boundDraft(draft)
	}
	// F03:按最终字节数逐级降级,任何返回都保证是 ≤ 上限的可解析 JSON
	for _, drop := range []string{"", "draft", "issues", "raw"} {
		switch drop {
		case "draft":
			delete(m, "draft")
		case "issues":
			m["issues"] = []string{}
		case "raw":
			m["raw"] = diagnosis.BoundText(raw, 300)
		}
		b, _ := json.Marshal(m)
		if len(b) <= reviewPayloadLimit {
			return string(b)
		}
	}
	// 兜底:精简对象(字段全部有界,理论到不了这里)
	b, _ := json.Marshal(map[string]any{
		"status": model.IncidentNeedsReview, "reason": reason,
		"summary": summary, "root_cause": diagnosis.BoundText(rootCause, 200),
	})
	return string(b)
}

// boundIssues 限制问题条数与单条长度(F03):大量超长问题不再撑爆载荷。
func boundIssues(issues []string) []string {
	const maxIssues, issueLen = 10, 200
	out := make([]string, 0, len(issues))
	for i, s := range issues {
		if i >= maxIssues {
			out = append(out, fmt.Sprintf("…另有 %d 条问题省略", len(issues)-maxIssues))
			break
		}
		out = append(out, diagnosis.BoundText(s, issueLen))
	}
	return out
}

// boundDraft 对草稿字段逐项有界(F03):超长 summary/root_cause/actions/id 不再撑爆载荷。
func boundDraft(d *diagnosis.ReportDraft) map[string]any {
	actions := make([]string, 0, len(d.Actions))
	for i, a := range d.Actions {
		if i >= diagnosis.ReportLimits.Actions {
			break
		}
		actions = append(actions, diagnosis.BoundText(a, diagnosis.ReportLimits.ActionLen))
	}
	ids := make([]map[string]any, 0, len(d.Evidence))
	for i, e := range d.Evidence {
		if i >= diagnosis.ReportLimits.Evidence {
			break
		}
		ids = append(ids, map[string]any{
			"id": diagnosis.BoundText(e.ID, 64), "start_line": e.StartLine, "end_line": e.EndLine,
		})
	}
	return map[string]any{
		"summary":    diagnosis.BoundText(d.Summary, 200),
		"root_cause": diagnosis.BoundText(d.RootCause, 500),
		"severity":   diagnosis.BoundText(d.Severity, 8),
		"actions":    actions,
		"evidence":   ids,
	}
}

// ValidateReportForSetWithLedger 在 ValidateReportForSet 之上叠加 A02 可见性约束:
// 每条引用除属于本快照且摘录可重算外,其正文必须是本任务工具实际返回给模型的行。
func ValidateReportForSetWithLedger(draft diagnosis.ReportDraft, set *evidence.Set, ledger *model.ReadLedger) (diagnosis.ReportV2, []string) {
	v2, issues := ValidateReportForSet(draft, set)
	if ledger == nil {
		return v2, append(issues, "证据可见性账本缺失")
	}
	for i, ref := range v2.Evidence {
		if !ledger.Covers(ref.ID, ref.StartLine, ref.EndLine) {
			issues = append(issues, fmt.Sprintf("evidence[%d] 引用了模型未读取的行: %s:%d-%d", i, ref.ID, ref.StartLine, ref.EndLine))
		}
	}
	return v2, issues
}

// PublishReportForSet 是平台任务的唯一发布门槛:
// 草稿缺失(自由文本/旧格式/空引用/耗尽回退)与校验失败一律 needs_review;
// 只有合规草稿 + 通过当前快照校验的证据才产出 schema_version=2 报告。
func PublishReportForSet(res diagnosis.Result, set *evidence.Set, ledger ...*model.ReadLedger) PublishDecision {
	if res.Draft == nil {
		reason := diagnosis.ClassifyReportFailure(res.RawReply)
		return PublishDecision{
			Reason:  reason,
			Payload: buildReviewPayload(reason, []string{reason}, res.RawReply, nil),
		}
	}
	var v2 diagnosis.ReportV2
	var issues []string
	if len(ledger) > 0 && ledger[0] != nil {
		v2, issues = ValidateReportForSetWithLedger(*res.Draft, set, ledger[0])
	} else {
		v2, issues = ValidateReportForSet(*res.Draft, set)
	}
	if len(issues) > 0 {
		payload := buildReviewPayload("report_validation_failed", issues, res.RawReply, res.Draft)
		return PublishDecision{Reason: "report_validation_failed", Payload: payload}
	}
	b, _ := json.Marshal(v2)
	return PublishDecision{CanPublish: true, SchemaVersion: 2, RefCount: len(v2.Evidence), Payload: string(b)}
}
