package app

// D02:Runbook 候选的装配辅助 —— 把批准的候选转为检索可用条目;
// 误诊/缺证据/反思 → 候选(draft) → 人工批准(approved,并入检索) → 可退役(retired,回滚)。

import (
	"encoding/json"
	"fmt"

	"akira-reference/internal/runbook"
	"akira-reference/internal/storage"
)

// CandidateToRunbook 把存储里的候选转为 Runbook;steps_json 损坏返回错误。
// 空串视为纯知识条目(无步骤)。
func CandidateToRunbook(c *storage.RunbookCandidate) (*runbook.Runbook, error) {
	rb := &runbook.Runbook{ID: c.RbID, Title: c.Title, Keywords: c.Keywords, Guidance: c.Guidance}
	stepsSrc := c.StepsJSON
	if stepsSrc == "" {
		stepsSrc = "[]"
	}
	if err := json.Unmarshal([]byte(stepsSrc), &rb.Steps); err != nil {
		return nil, fmt.Errorf("候选 %s 的 steps_json 损坏: %w", c.RbID, err)
	}
	return rb, nil
}

// LoadApprovedRunbooks 读取全部 approved 候选并转为可装配条目(D02)。
// 返回错误列表而非中断:单个坏候选不影响其余,由调用方记录并继续。
func LoadApprovedRunbooks(store *storage.SQLiteStore, limit int) ([]*runbook.Runbook, []string) {
	candidates, err := store.ListRunbookCandidates(storage.RunbookApproved, limit)
	if err != nil {
		return nil, []string{fmt.Sprintf("读取候选失败: %v", err)}
	}
	var out []*runbook.Runbook
	var errs []string
	for _, c := range candidates {
		rb, err := CandidateToRunbook(c)
		if err != nil {
			errs = append(errs, err.Error())
			continue
		}
		if err := rb.CompileSteps(); err != nil {
			errs = append(errs, err.Error())
			continue
		}
		out = append(out, rb)
	}
	return out, errs
}

// ApproveCandidateWithGate 批准候选并可选跑标注集守门(迭代 D):
// 合并候选后 Top-1 相比内置语料基线下降即拒绝,防止"知识改善"变检索回退;
// --force 跳过守门。批准/评估结论都由调用方 CLI 输出。
func ApproveCandidateWithGate(store *storage.SQLiteStore, id int64, reviewer, evalCases string, force bool) (string, error) {
	list, err := store.ListRunbookCandidates("", 500)
	if err != nil {
		return "", err
	}
	var target *storage.RunbookCandidate
	for _, c := range list {
		if c.ID == id {
			target = c
			break
		}
	}
	if target == nil {
		return "", fmt.Errorf("候选 #%d 不存在", id)
	}
	summary := ""
	if evalCases != "" && !force {
		cases, err := LoadRetrievalCases(evalCases)
		if err != nil {
			return "", err
		}
		cand, err := CandidateToRunbook(target)
		if err != nil {
			return "", err
		}
		if err := cand.CompileSteps(); err != nil {
			return "", fmt.Errorf("候选正则非法,拒绝批准: %w", err)
		}
		base := runbook.Defaults()
		before := ScoreRetrieval(base, cases, 0.2)
		merged := append(append([]*runbook.Runbook(nil), base...), cand)
		after := ScoreRetrieval(merged, cases, 0.2)
		summary = fmt.Sprintf("评估(%d 条标注): 基线 Top-1=%d/%d → 合并后 Top-1=%d/%d",
			before.Labeled, before.Top1, before.Labeled, after.Top1, after.Labeled)
		if after.Top1 < before.Top1 {
			return summary, fmt.Errorf("候选使 Top-1 命中下降(%d → %d),拒绝批准;确认无误可用 --force", before.Top1, after.Top1)
		}
	}
	if err := store.SetRunbookCandidateStatus(id, storage.RunbookApproved, reviewer); err != nil {
		return summary, err
	}
	// 迭代 A:批准动作落审计台账
	if aerr := store.RecordAudit("runbook_approve", reviewer, "", target.BaseRunbookID, map[string]any{
		"rb_id": target.RbID, "version": target.Version}); aerr != nil {
		return summary, fmt.Errorf("候选已批准但审计落库失败: %w", aerr)
	}
	return summary, nil
}
