package storage

// 通知流水与审批台账(阶段7):通知由终态事件产生、发送器消费;
// 审批只记账,不自动执行任何修复动作。

import (
	"encoding/json"
	"fmt"
	"time"

	"akira-reference/internal/model"
)

// Notification 是一条待发/已发通知记录。
type Notification struct {
	ID          int64
	IncidentID  string
	JobID       string
	Channel     string
	Status      string // pending | sent | failed | suppressed
	Payload     string
	Error       string
	CreatedMS   int64
	SentMS      int64
	Attempts    int64 // 已尝试发送次数(B06)
	NextRetryMS int64 // 下次可重试时间(退避,B06)
}

const notificationColumns = `id, incident_id, job_id, channel, status, payload, error,
	created_ms, sent_ms, attempts, next_retry_ms`

// Approval 是一条人工审批记录。
type Approval struct {
	ID          int64
	IncidentID  string
	ActionIndex int64
	ActionText  string
	Approver    string
	Note        string
	Status      string // granted | revoked
	CreatedMS   int64
}

// Notification 状态常量。
const (
	NotifyPending    = "pending"
	NotifySent       = "sent"
	NotifyFailed     = "failed"
	NotifySuppressed = "suppressed"
)

// Approval 状态常量。
const (
	ApprovalGranted = "granted"
	ApprovalRevoked = "revoked"
)

// CreateNotification 终态事件产生通知;数据库不可写时返回错误,不静默。
func (s *SQLiteStore) CreateNotification(incidentID, jobID, channel, payload string) (int64, error) {
	// B06:稳定幂等键(incident_id, job_id, payload)——同一次终态重复提交不产生重复通知。
	res, err := s.db.Exec(`INSERT OR IGNORE INTO notifications
		(incident_id, job_id, channel, status, payload, created_ms)
		VALUES (?,?,?,?,?,?)`,
		incidentID, jobID, channel, NotifyPending, payload, model.UnixMS(time.Now()))
	if err != nil {
		return 0, fmt.Errorf("写通知失败: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil || id == 0 {
		// 幂等命中(已存在同键记录):返回既有 ID,不报错
		var existing int64
		if e := s.db.QueryRow(`SELECT id FROM notifications WHERE incident_id=? AND job_id=? AND payload=? ORDER BY id LIMIT 1`,
			incidentID, jobID, payload).Scan(&existing); e == nil {
			return existing, nil
		}
	}
	return id, nil
}

// PendingNotifications 取到期待发通知(退避未到的跳过),按创建时间序。
func (s *SQLiteStore) PendingNotifications(limit int) ([]*Notification, error) {
	return s.queryNotifications(`SELECT `+notificationColumns+` FROM notifications
		WHERE status = ? AND next_retry_ms <= ? ORDER BY created_ms, id LIMIT ?`,
		NotifyPending, model.UnixMS(time.Now()), limit)
}

// RecentNotifications 最近通知(status 查询用)。
func (s *SQLiteStore) RecentNotifications(limit int) ([]*Notification, error) {
	return s.queryNotifications(`SELECT `+notificationColumns+` FROM notifications ORDER BY created_ms DESC, id DESC LIMIT ?`, limit)
}

func (s *SQLiteStore) queryNotifications(query string, args ...any) ([]*Notification, error) {
	rows, err := s.db.Query(query, args...)
	if err != nil {
		return nil, fmt.Errorf("查通知失败: %w", err)
	}
	defer rows.Close()
	var out []*Notification
	for rows.Next() {
		n := &Notification{}
		if err := rows.Scan(&n.ID, &n.IncidentID, &n.JobID, &n.Channel, &n.Status,
			&n.Payload, &n.Error, &n.CreatedMS, &n.SentMS, &n.Attempts, &n.NextRetryMS); err != nil {
			return nil, fmt.Errorf("读通知行失败: %w", err)
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

// FinishNotification 写回发送结果;status 冲突改写只在 pending 状态下允许(条件更新)。
func (s *SQLiteStore) FinishNotification(id int64, status, errMsg string) error {
	res, err := s.db.Exec(`UPDATE notifications
		SET status = ?, error = ?, sent_ms = ?
		WHERE id = ? AND status = ?`,
		status, errMsg, model.UnixMS(time.Now()), id, NotifyPending)
	if err != nil {
		return fmt.Errorf("更新通知失败: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("notification %d not pending", id)
	}
	return nil
}

// RetryNotification 记录一次失败尝试(B06):未达上限则保持 pending 并设置退避时间,
// 达到上限则转 failed 终态;最后错误持久化,可审计。
func (s *SQLiteStore) RetryNotification(id int64, errMsg string, backoff time.Duration, maxAttempts int64) error {
	var attempts int64
	if err := s.db.QueryRow(`SELECT attempts FROM notifications WHERE id = ? AND status = ?`, id, NotifyPending).Scan(&attempts); err != nil {
		return fmt.Errorf("读取通知尝试次数失败: %w", err)
	}
	attempts++
	if attempts >= maxAttempts {
		if _, err := s.db.Exec(`UPDATE notifications SET attempts = ? WHERE id = ?`, attempts, id); err != nil {
			return fmt.Errorf("更新通知尝试次数失败: %w", err)
		}
		return s.FinishNotification(id, NotifyFailed, fmt.Sprintf("attempts=%d: %s", attempts, errMsg))
	}
	_, err := s.db.Exec(`UPDATE notifications
		SET attempts = ?, error = ?, next_retry_ms = ?
		WHERE id = ? AND status = ?`,
		attempts, fmt.Sprintf("attempts=%d: %s", attempts, errMsg),
		model.UnixMS(time.Now().Add(backoff)), id, NotifyPending)
	if err != nil {
		return fmt.Errorf("更新通知重试失败: %w", err)
	}
	return nil
}

// SaveReflection 记录一条反思台账(任务9):谁、第几轮、反思内容、是否被下一轮使用。
// 列表字段以 JSON 数组存储;跨任务复用必须人工确认,不在本接口内自动发生。
func (s *SQLiteStore) SaveReflection(jobID string, attempt int64, snapshotID string, round int,
	failureKind string, missingEvidence, nextChecks, avoidActions []string, usedByNext bool) error {
	mj := func(v []string) string {
		b, _ := json.Marshal(v)
		return string(b)
	}
	used := 0
	if usedByNext {
		used = 1
	}
	_, err := s.db.Exec(`INSERT INTO reflections
		(job_id, attempt_no, snapshot_id, round, failure_kind, missing_evidence, next_checks, avoid_actions, used_by_next, created_ms)
		VALUES (?,?,?,?,?,?,?,?,?,?)`,
		jobID, attempt, snapshotID, round, failureKind,
		mj(missingEvidence), mj(nextChecks), mj(avoidActions), used, model.UnixMS(time.Now()))
	if err != nil {
		return fmt.Errorf("写反思记录失败: %w", err)
	}
	return nil
}

// ListReflections 查询任务的反思台账(按时间倒序)。
func (s *SQLiteStore) ListReflections(jobID string, limit int) ([]map[string]any, error) {
	rows, err := s.db.Query(`SELECT job_id, attempt_no, snapshot_id, round, failure_kind,
		missing_evidence, next_checks, avoid_actions, used_by_next, created_ms
		FROM reflections WHERE job_id = ? ORDER BY created_ms DESC, id DESC LIMIT ?`, jobID, limit)
	if err != nil {
		return nil, fmt.Errorf("查反思记录失败: %w", err)
	}
	defer rows.Close()
	var out []map[string]any
	for rows.Next() {
		var jobID, snap, kind, missing, next, avoid string
		var attempt, round, used, created int64
		if err := rows.Scan(&jobID, &attempt, &snap, &round, &kind, &missing, &next, &avoid, &used, &created); err != nil {
			return nil, fmt.Errorf("读反思行失败: %w", err)
		}
		out = append(out, map[string]any{
			"job_id": jobID, "attempt": attempt, "snapshot_id": snap, "round": round,
			"failure_kind": kind, "missing_evidence": missing, "next_checks": next,
			"avoid_actions": avoid, "used_by_next": used == 1, "created_ms": created,
		})
	}
	return out, rows.Err()
}
func (s *SQLiteStore) GrantApproval(incidentID string, actionIndex int64, actionText, approver, note string) error {
	_, err := s.db.Exec(`INSERT INTO approvals
		(incident_id, action_index, action_text, approver, note, status, created_ms)
		VALUES (?,?,?,?,?,?,?)`,
		incidentID, actionIndex, actionText, approver, note, ApprovalGranted, model.UnixMS(time.Now()))
	if err != nil {
		// UNIQUE 冲突 → 已有审批,显式报错避免重复记账
		return fmt.Errorf("审批已存在或写入失败: %w", err)
	}
	return nil
}

// HasApproval 查询审批是否存在(granted 状态)。
func (s *SQLiteStore) HasApproval(incidentID string, actionIndex int64) (bool, error) {
	var n int
	err := s.db.QueryRow(`SELECT COUNT(*) FROM approvals
		WHERE incident_id = ? AND action_index = ? AND status = ?`,
		incidentID, actionIndex, ApprovalGranted).Scan(&n)
	if err != nil {
		return false, fmt.Errorf("查审批失败: %w", err)
	}
	return n > 0, nil
}

// ListApprovals 事件或全部审批(按时间倒序)。
func (s *SQLiteStore) ListApprovals(incidentID string, limit int) ([]*Approval, error) {
	q := `SELECT id, incident_id, action_index, action_text, approver, note, status, created_ms
		FROM approvals `
	var args []any
	if incidentID != "" {
		q += `WHERE incident_id = ? `
		args = append(args, incidentID)
	}
	q += `ORDER BY created_ms DESC, id DESC LIMIT ?`
	args = append(args, limit)
	rows, err := s.db.Query(q, args...)
	if err != nil {
		return nil, fmt.Errorf("查审批失败: %w", err)
	}
	defer rows.Close()
	var out []*Approval
	for rows.Next() {
		a := &Approval{}
		if err := rows.Scan(&a.ID, &a.IncidentID, &a.ActionIndex, &a.ActionText,
			&a.Approver, &a.Note, &a.Status, &a.CreatedMS); err != nil {
			return nil, fmt.Errorf("读审批行失败: %w", err)
		}
		out = append(out, a)
	}
	return out, rows.Err()
}
