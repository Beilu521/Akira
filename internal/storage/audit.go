package storage

// 审计台账(迭代 A,D03 遗留收敛):审批/重试等写操作的持久留痕。
// slog 记录运维日志,本表是机器可查、可导出的正式账本。

import (
	"encoding/json"
	"fmt"
	"time"

	"akira-reference/internal/model"
)

// AuditEntry 是一条写操作审计记录。
type AuditEntry struct {
	ID         int64
	Action     string // approve | retry
	Actor      string // 操作者(审批人/复核人)
	Role       string // operator | viewer(经 HTTP 时填,CLI 为空)
	IncidentID string
	Detail     string // JSON 细节(动作下标/快照 ID 等)
	CreatedMS  int64
}

// RecordAudit 写一条审计;失败返回错误由调用方决定是否阻断写操作。
func (s *SQLiteStore) RecordAudit(action, actor, role, incidentID string, detail map[string]any) error {
	b := "{}"
	if len(detail) > 0 {
		if raw, err := json.Marshal(detail); err == nil {
			b = string(raw)
		}
	}
	if _, err := s.db.Exec(`INSERT INTO audit_log (action, actor, role, incident_id, detail, created_ms)
		VALUES (?,?,?,?,?,?)`,
		action, actor, role, incidentID, b, model.UnixMS(time.Now())); err != nil {
		return fmt.Errorf("写审计失败: %w", err)
	}
	return nil
}

// ListAudit 查询审计(按时间倒序);action 空 = 全部。
func (s *SQLiteStore) ListAudit(action string, limit int) ([]*AuditEntry, error) {
	q := `SELECT id, action, actor, role, incident_id, detail, created_ms FROM audit_log`
	args := []any{}
	if action != "" {
		q += ` WHERE action = ?`
		args = append(args, action)
	}
	q += ` ORDER BY created_ms DESC, id DESC LIMIT ?`
	args = append(args, limit)
	rows, err := s.db.Query(q, args...)
	if err != nil {
		return nil, fmt.Errorf("查审计失败: %w", err)
	}
	defer rows.Close()
	var out []*AuditEntry
	for rows.Next() {
		e := &AuditEntry{}
		if err := rows.Scan(&e.ID, &e.Action, &e.Actor, &e.Role, &e.IncidentID, &e.Detail, &e.CreatedMS); err != nil {
			return nil, fmt.Errorf("读审计行失败: %w", err)
		}
		out = append(out, e)
	}
	return out, rows.Err()
}
