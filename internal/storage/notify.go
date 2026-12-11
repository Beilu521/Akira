package storage

// 通知流水与审批台账(阶段7):通知由终态事件产生、发送器消费;
// 审批只记账,不自动执行任何修复动作。

import (
	"fmt"
	"time"

	"akira-reference/internal/model"
)

// Notification 是一条待发/已发通知记录。
type Notification struct {
	ID         int64
	IncidentID string
	JobID      string
	Channel    string
	Status     string // pending | sent | failed | suppressed
	Payload    string
	Error      string
	CreatedMS  int64
	SentMS     int64
}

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
	res, err := s.db.Exec(`INSERT INTO notifications
		(incident_id, job_id, channel, status, payload, created_ms)
		VALUES (?,?,?,?,?,?)`,
		incidentID, jobID, channel, NotifyPending, payload, model.UnixMS(time.Now()))
	if err != nil {
		return 0, fmt.Errorf("写通知失败: %w", err)
	}
	return res.LastInsertId()
}

// PendingNotifications 取待发通知(按创建时间序)。
func (s *SQLiteStore) PendingNotifications(limit int) ([]*Notification, error) {
	return s.queryNotifications(`SELECT id, incident_id, job_id, channel, status, payload, error,
		created_ms, sent_ms FROM notifications WHERE status = ? ORDER BY created_ms, id LIMIT ?`,
		NotifyPending, limit)
}

// RecentNotifications 最近通知(status 查询用)。
func (s *SQLiteStore) RecentNotifications(limit int) ([]*Notification, error) {
	return s.queryNotifications(`SELECT id, incident_id, job_id, channel, status, payload, error,
		created_ms, sent_ms FROM notifications ORDER BY created_ms DESC, id DESC LIMIT ?`, limit)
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
			&n.Payload, &n.Error, &n.CreatedMS, &n.SentMS); err != nil {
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

// GrantApproval 记录审批;同事件同动作唯一,重复审批报错(幂等拒绝,不静默)。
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
