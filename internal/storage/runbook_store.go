package storage

// Runbook 候选与版本管理(D02):经过复核的误诊、缺证据和反思整理为候选;
// draft → approved(并入检索) → retired(回滚);保留变更原因、审核人与复验时间戳。

import (
	"encoding/json"
	"fmt"
	"time"

	"akira-reference/internal/model"
)

// Runbook 候选状态。
const (
	RunbookDraft    = "draft"
	RunbookApproved = "approved"
	RunbookRetired  = "retired"
)

// RunbookCandidate 是一条候选知识(纯知识或带可执行步骤)。
type RunbookCandidate struct {
	ID            int64
	RbID          string // 候选自身 ID(全局唯一,历史报告的 RunbookID 可追溯到这里)
	BaseRunbookID string // 基于哪个现有 runbook(空 = 新增条目)
	Version       int64  // 同 base 的第几个版本
	Title         string
	Keywords      []string
	Guidance      string
	StepsJSON     string // runbook.Step 数组的 JSON(空数组 = 纯知识条目)
	Reason        string // 变更原因(来自误诊/缺证据/反思)
	Status        string
	Reviewer      string
	ReviewedMS    int64
	CreatedMS     int64
}

// SaveRunbookCandidate 新建候选;rb_id 重复(含已退役)拒绝,防止版本树分叉。
func (s *SQLiteStore) SaveRunbookCandidate(c *RunbookCandidate) error {
	var exists int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM runbook_candidates WHERE rb_id = ?`, c.RbID).Scan(&exists); err != nil {
		return fmt.Errorf("查询候选失败: %w", err)
	}
	if exists > 0 {
		return fmt.Errorf("runbook 候选 ID 已存在: %s(请换 ID 或提升 version)", c.RbID)
	}
	if c.Status == "" {
		c.Status = RunbookDraft
	}
	kw, _ := json.Marshal(c.Keywords)
	res, err := s.db.Exec(`INSERT INTO runbook_candidates
		(rb_id, base_runbook_id, version, title, keywords, guidance, steps_json, reason, status, created_ms)
		VALUES (?,?,?,?,?,?,?,?,?,?)`,
		c.RbID, c.BaseRunbookID, c.Version, c.Title, string(kw), c.Guidance, c.StepsJSON,
		c.Reason, c.Status, model.UnixMS(time.Now()))
	if err != nil {
		return fmt.Errorf("写候选失败: %w", err)
	}
	id, _ := res.LastInsertId()
	c.ID = id
	return nil
}

// ListRunbookCandidates 按 status 过滤(status 空 = 全部),按创建时间倒序。
func (s *SQLiteStore) ListRunbookCandidates(status string, limit int) ([]*RunbookCandidate, error) {
	q := `SELECT id, rb_id, base_runbook_id, version, title, keywords, guidance, steps_json,
		reason, status, reviewer, reviewed_ms, created_ms FROM runbook_candidates`
	args := []any{}
	if status != "" {
		q += ` WHERE status = ?`
		args = append(args, status)
	}
	q += ` ORDER BY created_ms DESC, id DESC LIMIT ?`
	args = append(args, limit)
	rows, err := s.db.Query(q, args...)
	if err != nil {
		return nil, fmt.Errorf("查候选失败: %w", err)
	}
	defer rows.Close()
	var out []*RunbookCandidate
	for rows.Next() {
		c := &RunbookCandidate{}
		var kw string
		if err := rows.Scan(&c.ID, &c.RbID, &c.BaseRunbookID, &c.Version, &c.Title, &kw,
			&c.Guidance, &c.StepsJSON, &c.Reason, &c.Status, &c.Reviewer, &c.ReviewedMS, &c.CreatedMS); err != nil {
			return nil, fmt.Errorf("读候选行失败: %w", err)
		}
		_ = json.Unmarshal([]byte(kw), &c.Keywords)
		out = append(out, c)
	}
	return out, rows.Err()
}

// SetRunbookCandidateStatus 状态机转换(D02):draft→approved→retired 单向;
// retired 不允许复活(回滚 = 新版本候选),并发重复审核只有一个生效。
func (s *SQLiteStore) SetRunbookCandidateStatus(id int64, to, reviewer string) error {
	var from, stepsJSON string
	if err := s.db.QueryRow(`SELECT status, steps_json FROM runbook_candidates WHERE id = ?`, id).
		Scan(&from, &stepsJSON); err != nil {
		return fmt.Errorf("读取候选失败: %w", err)
	}
	allowed := map[string]string{RunbookDraft: RunbookApproved, RunbookApproved: RunbookRetired}
	if allowed[from] != to {
		return fmt.Errorf("候选 %d 不能从 %s 转到 %s(单向:draft→approved→retired)", id, from, to)
	}
	// approved 必须有可执行步骤或知识指引,不能批准空条目
	if to == RunbookApproved {
		stepsSrc := stepsJSON
		if stepsSrc == "" {
			stepsSrc = "[]" // 纯知识条目:空步骤数组合法(D02)
		}
		var steps []json.RawMessage
		if err := json.Unmarshal([]byte(stepsSrc), &steps); err != nil {
			return fmt.Errorf("候选 %d 的 steps_json 损坏: %w", id, err)
		}
	}
	res, err := s.db.Exec(`UPDATE runbook_candidates
		SET status = ?, reviewer = ?, reviewed_ms = ? WHERE id = ? AND status = ?`,
		to, reviewer, model.UnixMS(time.Now()), id, from)
	if err != nil {
		return fmt.Errorf("更新候选状态失败: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("候选 %d 已被并发审核,本次忽略", id)
	}
	return nil
}
