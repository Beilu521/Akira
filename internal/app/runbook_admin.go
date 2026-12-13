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
