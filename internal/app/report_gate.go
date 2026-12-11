package app

// ReportGate(改进计划任务5):在当前任务上下文校验报告草稿,
// 用当前快照生成规范引用 —— 不使用全局"当前证据"。
// 确定性校验只证明引用真实、属于本任务、格式有效;因果准确性交评估与人工复核。

import (
	"fmt"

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
