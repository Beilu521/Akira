package storage

// 编号迁移框架:版本写入 schema_migrations,禁止依赖 duplicate column 错误字符串判断列存在。
// 旧表(alerts/knowledge/stats)由 New() 的 IF NOT EXISTS 兼容创建,保留只读;
// 平台新表(Incident/Job/Attempt/Report)由编号迁移负责,后续版本递增追加。

import (
	"database/sql"
	"fmt"
	"time"
)

type migration struct {
	version int
	stmts   []string
}

// migrations 从 1 开始严格递增;已应用的最大版本之后的按序执行。
var migrations = []migration{
	{
		version: 1,
		stmts: []string{
			`CREATE TABLE IF NOT EXISTS incidents (
				id             TEXT PRIMARY KEY,
				schema_version INTEGER NOT NULL,
				source_id      TEXT NOT NULL DEFAULT '',
				rule_id        TEXT NOT NULL DEFAULT '',
				fingerprint    TEXT NOT NULL,
				severity       TEXT NOT NULL DEFAULT '',
				title          TEXT NOT NULL DEFAULT '',
				first_seen_ms  INTEGER NOT NULL,
				last_seen_ms   INTEGER NOT NULL,
				count          INTEGER NOT NULL DEFAULT 1,
				status         TEXT NOT NULL DEFAULT 'queued',
				version        INTEGER NOT NULL DEFAULT 1
			)`,
			`CREATE INDEX IF NOT EXISTS idx_incidents_fingerprint ON incidents(fingerprint)`,
			`CREATE INDEX IF NOT EXISTS idx_incidents_status ON incidents(status, last_seen_ms)`,
			`CREATE TABLE IF NOT EXISTS diagnosis_jobs (
				id             TEXT PRIMARY KEY,
				incident_id    TEXT NOT NULL REFERENCES incidents(id),
				state          TEXT NOT NULL DEFAULT 'queued',
				next_run_at_ms INTEGER NOT NULL DEFAULT 0,
				lease_until_ms INTEGER NOT NULL DEFAULT 0,
				owner          TEXT NOT NULL DEFAULT '',
				attempt        INTEGER NOT NULL DEFAULT 0,
				version        INTEGER NOT NULL DEFAULT 1,
				last_error_code TEXT NOT NULL DEFAULT '',
				created_ms     INTEGER NOT NULL,
				updated_ms     INTEGER NOT NULL
			)`,
			`CREATE INDEX IF NOT EXISTS idx_jobs_due ON diagnosis_jobs(state, next_run_at_ms)`,
			`CREATE TABLE IF NOT EXISTS diagnosis_attempts (
				id         INTEGER PRIMARY KEY AUTOINCREMENT,
				job_id     TEXT NOT NULL,
				attempt_no INTEGER NOT NULL,
				error_code TEXT NOT NULL DEFAULT '',
				created_ms INTEGER NOT NULL,
				UNIQUE(job_id, attempt_no)
			)`,
			`CREATE TABLE IF NOT EXISTS reports (
				id             INTEGER PRIMARY KEY AUTOINCREMENT,
				job_id         TEXT NOT NULL,
				attempt_no     INTEGER NOT NULL,
				schema_version INTEGER NOT NULL DEFAULT 1,
				payload        TEXT NOT NULL,
				validation     TEXT NOT NULL DEFAULT '',
				created_ms     INTEGER NOT NULL,
				UNIQUE(job_id, attempt_no)
			)`,
		},
	},
	{
		version: 2,
		stmts: []string{
			// 通知流水(阶段6/7):终态事件产生通知,发送器只在 Full 模式接入;Lite 记 suppressed
			`CREATE TABLE IF NOT EXISTS notifications (
				id          INTEGER PRIMARY KEY AUTOINCREMENT,
				incident_id TEXT NOT NULL,
				job_id      TEXT NOT NULL,
				channel     TEXT NOT NULL DEFAULT 'webhook',
				status      TEXT NOT NULL DEFAULT 'pending',
				payload     TEXT NOT NULL DEFAULT '',
				error       TEXT NOT NULL DEFAULT '',
				created_ms  INTEGER NOT NULL,
				sent_ms     INTEGER NOT NULL DEFAULT 0
			)`,
			`CREATE INDEX IF NOT EXISTS idx_notifications_pending ON notifications(status, created_ms)`,
			// 审批台账(阶段7):报告建议动作的人工审批记录;仅记账,不自动执行任何修复
			`CREATE TABLE IF NOT EXISTS approvals (
				id          INTEGER PRIMARY KEY AUTOINCREMENT,
				incident_id TEXT NOT NULL,
				action_index INTEGER NOT NULL,
				action_text TEXT NOT NULL DEFAULT '',
				approver    TEXT NOT NULL,
				note        TEXT NOT NULL DEFAULT '',
				status      TEXT NOT NULL DEFAULT 'granted',
				created_ms  INTEGER NOT NULL,
				UNIQUE(incident_id, action_index)
			)`,
		},
	},
	{
		version: 3,
		stmts: []string{
			// 任务绑定快照(改进计划任务2):空串表示迁移前的旧任务
			`ALTER TABLE diagnosis_jobs ADD COLUMN snapshot_id TEXT NOT NULL DEFAULT ''`,
			`CREATE INDEX IF NOT EXISTS idx_jobs_snapshot ON diagnosis_jobs(snapshot_id)`,
		},
	},
	{
		version: 4,
		stmts: []string{
			// 反思记录(任务9):评估-反思-下一轮使用的可追溯台账
			`CREATE TABLE IF NOT EXISTS reflections (
				id              INTEGER PRIMARY KEY AUTOINCREMENT,
				job_id          TEXT NOT NULL,
				attempt_no      INTEGER NOT NULL,
				snapshot_id     TEXT NOT NULL DEFAULT '',
				round           INTEGER NOT NULL DEFAULT 1,
				failure_kind    TEXT NOT NULL DEFAULT '',
				missing_evidence TEXT NOT NULL DEFAULT '',
				next_checks     TEXT NOT NULL DEFAULT '',
				avoid_actions   TEXT NOT NULL DEFAULT '',
				used_by_next    INTEGER NOT NULL DEFAULT 0,
				created_ms      INTEGER NOT NULL
			)`,
			`CREATE INDEX IF NOT EXISTS idx_reflections_job ON reflections(job_id, attempt_no)`,
		},
	},
	{
		version: 5,
		stmts: []string{
			// 通知可靠性(B06):有限重试计数与退避时间;稳定幂等键防重复投递
			`ALTER TABLE notifications ADD COLUMN attempts INTEGER NOT NULL DEFAULT 0`,
			`ALTER TABLE notifications ADD COLUMN next_retry_ms INTEGER NOT NULL DEFAULT 0`,
			`CREATE UNIQUE INDEX IF NOT EXISTS idx_notifications_idem ON notifications(incident_id, job_id, payload)`,
		},
	},
	{
		version: 6,
		stmts: []string{
			// Runbook 候选与版本管理(D02):误诊/缺证据/反思整理为候选,
			// draft(候选)→approved(正式,装配期并入检索)→retired(退役,可回滚)。
			`CREATE TABLE IF NOT EXISTS runbook_candidates (
				id              INTEGER PRIMARY KEY AUTOINCREMENT,
				rb_id           TEXT NOT NULL UNIQUE,
				base_runbook_id TEXT NOT NULL DEFAULT '',
				version         INTEGER NOT NULL DEFAULT 1,
				title           TEXT NOT NULL,
				keywords        TEXT NOT NULL DEFAULT '',
				guidance        TEXT NOT NULL DEFAULT '',
				steps_json      TEXT NOT NULL DEFAULT '[]',
				reason          TEXT NOT NULL DEFAULT '',
				status          TEXT NOT NULL DEFAULT 'draft',
				reviewer        TEXT NOT NULL DEFAULT '',
				reviewed_ms     INTEGER NOT NULL DEFAULT 0,
				created_ms      INTEGER NOT NULL
			)`,
			`CREATE INDEX IF NOT EXISTS idx_runbook_candidates_status ON runbook_candidates(status)`,
		},
	},
	{
		version: 7,
		stmts: []string{
			// 审计入库(D03 迭代):审批/重试等写操作的持久留痕,slog 之外的机器可查账本
			`CREATE TABLE IF NOT EXISTS audit_log (
				id          INTEGER PRIMARY KEY AUTOINCREMENT,
				action      TEXT NOT NULL,
				actor       TEXT NOT NULL DEFAULT '',
				role        TEXT NOT NULL DEFAULT '',
				incident_id TEXT NOT NULL DEFAULT '',
				detail      TEXT NOT NULL DEFAULT '',
				created_ms  INTEGER NOT NULL
			)`,
			`CREATE INDEX IF NOT EXISTS idx_audit_action ON audit_log(action, created_ms)`,
		},
	},
}

// applyMigrations 幂等应用全部未执行迁移;每个版本一个事务。
func applyMigrations(db *sql.DB) error {
	if _, err := db.Exec(`CREATE TABLE IF NOT EXISTS schema_migrations (
		version INTEGER PRIMARY KEY,
		applied_at TEXT NOT NULL
	)`); err != nil {
		return fmt.Errorf("建 schema_migrations 失败: %w", err)
	}
	var applied int
	if err := db.QueryRow(`SELECT COALESCE(MAX(version), 0) FROM schema_migrations`).Scan(&applied); err != nil {
		return fmt.Errorf("读取迁移版本失败: %w", err)
	}
	for _, m := range migrations {
		if m.version <= applied {
			continue
		}
		tx, err := db.Begin()
		if err != nil {
			return fmt.Errorf("迁移 %d 开事务失败: %w", m.version, err)
		}
		for _, stmt := range m.stmts {
			if _, err := tx.Exec(stmt); err != nil {
				tx.Rollback()
				return fmt.Errorf("迁移 %d 执行失败: %w", m.version, err)
			}
		}
		if _, err := tx.Exec(`INSERT INTO schema_migrations (version, applied_at) VALUES (?, ?)`,
			m.version, time.Now().UTC().Format(time.RFC3339)); err != nil {
			tx.Rollback()
			return fmt.Errorf("迁移 %d 记录版本失败: %w", m.version, err)
		}
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("迁移 %d 提交失败: %w", m.version, err)
		}
	}
	return nil
}
