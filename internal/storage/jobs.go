package storage

// Incident/Job 持久层:归并提交、条件领取、完成/失败写回、租约恢复。
// 事务边界(手册 §5.4):归并+建 Job 同事务;领取短事务;LLM/证据 IO 在事务外;
// 完成写回校验 owner/attempt 防迟到结果。单写连接(MaxOpenConns=1)串行化写竞争。

import (
	"database/sql"
	"errors"
	"fmt"
	"time"

	"akira/internal/model"
)

// ErrNoJob 当前没有到期可领取的任务。
var ErrNoJob = errors.New("no claimable job")

// ErrStaleResult 迟到/不匹配的结果提交(owner 或 attempt 不符),已拒绝写入。
var ErrStaleResult = errors.New("stale job result rejected")

// OpenPlatform 打开平台库:单写连接 + WAL/busy_timeout/foreign_keys pragma。
// MaxOpenConns(1) 保证 pragma 覆盖池内全部连接(池里只有这一条),并串行化写事务。
func OpenPlatform(path string) (*SQLiteStore, error) {
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, fmt.Errorf("打开平台库失败: %w", err)
	}
	db.SetMaxOpenConns(1)
	for _, pragma := range []string{
		`PRAGMA journal_mode=WAL`,
		`PRAGMA busy_timeout=5000`,
		`PRAGMA foreign_keys=ON`,
	} {
		if _, err := db.Exec(pragma); err != nil {
			db.Close()
			return nil, fmt.Errorf("设置 pragma 失败 (%s): %w", pragma, err)
		}
	}
	if err := applyMigrations(db); err != nil {
		db.Close()
		return nil, err
	}
	return &SQLiteStore{db: db}, nil
}

// SubmitIncident 旧链路兼容入口:等价于无快照绑定的新事件提交(合并语义保留)。
func (s *SQLiteStore) SubmitIncident(inc *model.Incident, jobID string, window time.Duration, now time.Time) (bool, error) {
	return s.submitIncident(inc, jobID, "", window, now)
}

// SubmitIncidentWithSnapshot 新事件 + 任务 + 快照绑定在同一事务提交(改进计划任务2)。
// 调用方保证快照已发布;数据库失败时由调用方清理孤立快照目录。
func (s *SQLiteStore) SubmitIncidentWithSnapshot(inc *model.Incident, jobID, snapshotID string,
	window time.Duration, now time.Time) (bool, error) {
	return s.submitIncident(inc, jobID, snapshotID, window, now)
}

// MergeIncident 窗口内归并:同指纹在聚合窗口内只累加计数,不建新任务;
// 返回被归并事件的 ID 与是否发生归并。
func (s *SQLiteStore) MergeIncident(fingerprint string, count int64, window time.Duration, now time.Time) (string, bool, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return "", false, fmt.Errorf("归并事件开事务失败: %w", err)
	}
	defer tx.Rollback()

	var id string
	var lastSeenMS int64
	err = tx.QueryRow(`SELECT id, last_seen_ms FROM incidents
		WHERE fingerprint = ? ORDER BY last_seen_ms DESC LIMIT 1`, fingerprint).
		Scan(&id, &lastSeenMS)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, tx.Commit()
	}
	if err != nil {
		return "", false, fmt.Errorf("查询事件指纹失败: %w", err)
	}
	nowMS := model.UnixMS(now)
	if nowMS-lastSeenMS > window.Milliseconds() {
		return "", false, tx.Commit()
	}
	if _, err := tx.Exec(`UPDATE incidents
		SET count = count + ?, last_seen_ms = ?, version = version + 1 WHERE id = ?`,
		count, nowMS, id); err != nil {
		return "", false, fmt.Errorf("归并事件失败: %w", err)
	}
	return id, true, tx.Commit()
}

// submitIncident 事件 + 任务(含 snapshot_id)在同一事务;窗口内归并语义仅旧入口保留。
func (s *SQLiteStore) submitIncident(inc *model.Incident, jobID, snapshotID string,
	window time.Duration, now time.Time) (bool, error) {
	start := time.Now()
	defer observeWrite("submit_incident", start)
	nowMS := model.UnixMS(now)
	windowMS := window.Milliseconds()
	tx, err := s.db.Begin()
	if err != nil {
		return false, fmt.Errorf("提交事件开事务失败: %w", err)
	}
	defer tx.Rollback()

	var (
		id             string
		count, version int64
		lastSeenMS     int64
	)
	err = tx.QueryRow(`SELECT id, count, version, last_seen_ms FROM incidents
		WHERE fingerprint = ? ORDER BY last_seen_ms DESC LIMIT 1`, inc.Fingerprint).
		Scan(&id, &count, &version, &lastSeenMS)
	switch {
	case err == nil && nowMS-lastSeenMS <= windowMS:
		// 窗口内归并:首个窗口开启计数,后续命中全部累加
		if _, err := tx.Exec(`UPDATE incidents
			SET count = count + ?, last_seen_ms = ?, version = version + 1 WHERE id = ?`,
			inc.Count, nowMS, id); err != nil {
			return false, fmt.Errorf("归并事件失败: %w", err)
		}
		inc.ID, inc.Count, inc.Version = id, count+inc.Count, version+1
		return true, tx.Commit()
	case err != nil && !errors.Is(err, sql.ErrNoRows):
		return false, fmt.Errorf("查询事件指纹失败: %w", err)
	}

	if _, err := tx.Exec(`INSERT INTO incidents
		(id, schema_version, source_id, rule_id, fingerprint, severity, title,
		 first_seen_ms, last_seen_ms, count, status, version)
		VALUES (?,?,?,?,?,?,?,?,?,?,?,?)`,
		inc.ID, inc.SchemaVersion, inc.SourceID, inc.RuleID, inc.Fingerprint, inc.Severity, inc.Title,
		nowMS, nowMS, inc.Count, model.IncidentQueued, 1); err != nil {
		return false, fmt.Errorf("写入事件失败: %w", err)
	}
	if _, err := tx.Exec(`INSERT INTO diagnosis_jobs
		(id, incident_id, snapshot_id, state, next_run_at_ms, lease_until_ms, owner, attempt, version,
		 last_error_code, created_ms, updated_ms)
		VALUES (?,?,?,?,?,?,?,?,?,?,?,?)`,
		jobID, inc.ID, snapshotID, model.JobQueued, nowMS, 0, "", 0, 1, "", nowMS, nowMS); err != nil {
		return false, fmt.Errorf("写入任务失败: %w", err)
	}
	return false, tx.Commit()
}

// ClaimJob 条件领取一个到期任务:候选 SELECT 定位 + 条件 UPDATE(带 state 守卫)+
// 受影响行数判断;竞态丢失时短暂重试,无到期任务返回 ErrNoJob。
// QueueStats 返回排队深度与最老待领任务的等待秒数(积压可观测,sweep 周期打点)。
// 指标含义:depth 持续偏高 = 处理不过来;oldestWait 持续增长 = 新任务在排队,
// 两者与通知投递延迟(histogram)共同回答"告警多久能到值班手里"。
func (s *SQLiteStore) QueueStats(now time.Time) (depth int, oldestWaitSec float64, err error) {
	var oldestCreatedMS int64
	if err = s.db.QueryRow(`SELECT COUNT(*), COALESCE(MIN(created_ms), 0) FROM diagnosis_jobs
		WHERE state IN (?, ?)`, model.JobQueued, model.JobRetryWait).Scan(&depth, &oldestCreatedMS); err != nil {
		return 0, 0, fmt.Errorf("查队列统计失败: %w", err)
	}
	if oldestCreatedMS > 0 && oldestCreatedMS < model.UnixMS(now) {
		oldestWaitSec = float64(model.UnixMS(now)-oldestCreatedMS) / 1000
	}
	return depth, oldestWaitSec, nil
}

func (s *SQLiteStore) ClaimJob(owner string, now time.Time, lease time.Duration) (*model.Job, error) {
	start := time.Now()
	defer observeWrite("claim_job", start)
	nowMS := model.UnixMS(now)
	for attempt := 0; attempt < 3; attempt++ {
		var jobID string
		// 严重程度优先:同样可领时 P0 > P1 > P2 > P3,严重故障不排在普通任务后面排队
		err := s.db.QueryRow(`SELECT j.id FROM diagnosis_jobs j
			JOIN incidents i ON i.id = j.incident_id
			WHERE j.state IN (?, ?) AND j.next_run_at_ms <= ?
			ORDER BY CASE i.severity WHEN 'P0' THEN 0 WHEN 'P1' THEN 1 WHEN 'P2' THEN 2 ELSE 3 END,
			         j.next_run_at_ms, j.id LIMIT 1`,
			model.JobQueued, model.JobRetryWait, nowMS).Scan(&jobID)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNoJob
		}
		if err != nil {
			return nil, fmt.Errorf("查询待领任务失败: %w", err)
		}
		res, err := s.db.Exec(`UPDATE diagnosis_jobs
			SET state = ?, owner = ?, lease_until_ms = ?, attempt = attempt + 1, version = version + 1,
			    updated_ms = ?
			WHERE id = ? AND state IN (?, ?)`,
			model.JobRunning, owner, nowMS+lease.Milliseconds(), nowMS, jobID,
			model.JobQueued, model.JobRetryWait)
		if err != nil {
			return nil, fmt.Errorf("领取任务失败: %w", err)
		}
		if n, _ := res.RowsAffected(); n == 0 {
			continue // 候选已被并发领取,重试取下一个
		}
		job, err := s.getJob(jobID)
		if err != nil {
			return nil, err
		}
		// 事件状态与任务同步进入 running(排队中/重试等待的事件仍在 queued/running)
		if _, err := s.db.Exec(`UPDATE incidents SET status = ?, version = version + 1
			WHERE id = ? AND status = ?`, model.IncidentRunning, job.IncidentID, model.IncidentQueued); err != nil {
			return nil, fmt.Errorf("更新事件状态失败: %w", err)
		}
		return job, nil
	}
	return nil, ErrNoJob
}

// getJob 读取任务行。
func (s *SQLiteStore) getJob(id string) (*model.Job, error) {
	j := &model.Job{}
	err := s.db.QueryRow(`SELECT id, incident_id, snapshot_id, state, attempt, version, owner,
		last_error_code, next_run_at_ms, lease_until_ms FROM diagnosis_jobs WHERE id = ?`, id).
		Scan(&j.ID, &j.IncidentID, &j.SnapshotID, &j.State, &j.Attempt, &j.Version, &j.Owner,
			&j.LastErrorCode, &j.NextRunAtMS, &j.LeaseUntilMS)
	if err != nil {
		return nil, fmt.Errorf("读取任务失败: %w", err)
	}
	return j, nil
}

// GetJob 按 ID 读取任务。
func (s *SQLiteStore) GetJob(id string) (*model.Job, error) { return s.getJob(id) }

// GetIncident 按 ID 读取事件。
func (s *SQLiteStore) GetIncident(id string) (*model.Incident, error) {
	i := &model.Incident{}
	err := s.db.QueryRow(`SELECT id, schema_version, source_id, rule_id, fingerprint,
		severity, title, first_seen_ms, last_seen_ms, count, status, version
		FROM incidents WHERE id = ?`, id).
		Scan(&i.ID, &i.SchemaVersion, &i.SourceID, &i.RuleID, &i.Fingerprint,
			&i.Severity, &i.Title, &i.FirstSeenMS, &i.LastSeenMS, &i.Count, &i.Status, &i.Version)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("incident %s not found", id)
	}
	if err != nil {
		return nil, fmt.Errorf("读取事件失败: %w", err)
	}
	return i, nil
}

// CountIncidentsByStatus 按状态统计事件数(status 命令与验收用)。
func (s *SQLiteStore) CountIncidentsByStatus() (map[string]int64, error) {
	rows, err := s.db.Query(`SELECT status, COUNT(*) FROM incidents GROUP BY status`)
	if err != nil {
		return nil, fmt.Errorf("统计事件状态失败: %w", err)
	}
	defer rows.Close()
	out := map[string]int64{}
	for rows.Next() {
		var st string
		var n int64
		if err := rows.Scan(&st, &n); err != nil {
			return nil, fmt.Errorf("读取状态统计失败: %w", err)
		}
		out[st] = n
	}
	return out, rows.Err()
}

// RecentIncidents 最近 limit 条事件(按 last_seen 倒序,status/重启后查历史用)。
func (s *SQLiteStore) RecentIncidents(limit int) ([]*model.Incident, error) {
	rows, err := s.db.Query(`SELECT id, schema_version, source_id, rule_id, fingerprint,
		severity, title, first_seen_ms, last_seen_ms, count, status, version
		FROM incidents ORDER BY last_seen_ms DESC, id DESC LIMIT ?`, limit)
	if err != nil {
		return nil, fmt.Errorf("查询最近事件失败: %w", err)
	}
	defer rows.Close()
	var out []*model.Incident
	for rows.Next() {
		i := &model.Incident{}
		if err := rows.Scan(&i.ID, &i.SchemaVersion, &i.SourceID, &i.RuleID, &i.Fingerprint,
			&i.Severity, &i.Title, &i.FirstSeenMS, &i.LastSeenMS, &i.Count, &i.Status, &i.Version); err != nil {
			return nil, fmt.Errorf("读取事件行失败: %w", err)
		}
		out = append(out, i)
	}
	return out, rows.Err()
}

// SnapshotIDsInUse 返回所有被任务引用的快照 ID(孤立快照回收用)。
func (s *SQLiteStore) SnapshotIDsInUse() (map[string]bool, error) {
	rows, err := s.db.Query(`SELECT DISTINCT snapshot_id FROM diagnosis_jobs WHERE snapshot_id != ''`)
	if err != nil {
		return nil, fmt.Errorf("查询任务快照失败: %w", err)
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("读取快照 ID 失败: %w", err)
		}
		out[id] = true
	}
	return out, rows.Err()
}

// LatestReportPayload 返回任务的最新报告载荷。
func (s *SQLiteStore) LatestReportPayload(jobID string) (string, error) {
	var payload string
	err := s.db.QueryRow(`SELECT payload FROM reports
		WHERE job_id = ? ORDER BY attempt_no DESC LIMIT 1`, jobID).Scan(&payload)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("读取报告失败: %w", err)
	}
	return payload, nil
}

// RecentJobs 最近 limit 条任务(仪表盘/状态查询)。
func (s *SQLiteStore) RecentJobs(limit int) ([]*model.Job, error) {
	rows, err := s.db.Query(`SELECT id, incident_id, snapshot_id, state, attempt, version, owner,
		last_error_code, next_run_at_ms, lease_until_ms FROM diagnosis_jobs
		ORDER BY updated_ms DESC, id DESC LIMIT ?`, limit)
	if err != nil {
		return nil, fmt.Errorf("查任务失败: %w", err)
	}
	defer rows.Close()
	var out []*model.Job
	for rows.Next() {
		j := &model.Job{}
		if err := rows.Scan(&j.ID, &j.IncidentID, &j.SnapshotID, &j.State, &j.Attempt, &j.Version, &j.Owner,
			&j.LastErrorCode, &j.NextRunAtMS, &j.LeaseUntilMS); err != nil {
			return nil, fmt.Errorf("读任务行失败: %w", err)
		}
		out = append(out, j)
	}
	return out, rows.Err()
}

// LatestReportByIncident 返回事件最后一个任务的最新报告载荷(status/查历史用)。
func (s *SQLiteStore) LatestReportByIncident(incidentID string) (string, error) {
	var payload string
	err := s.db.QueryRow(`SELECT r.payload FROM reports r
		JOIN diagnosis_jobs j ON j.id = r.job_id
		WHERE j.incident_id = ?
		ORDER BY r.created_ms DESC, r.attempt_no DESC LIMIT 1`, incidentID).Scan(&payload)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("读取事件报告失败: %w", err)
	}
	return payload, nil
}

// CompleteJob 成功写回:校验 owner/attempt/state 后写 report + attempt 记录,
// 任务 succeeded、事件 succeeded,同一事务提交。不匹配返回 ErrStaleResult,拒绝写入。
func (s *SQLiteStore) CompleteJob(jobID, owner string, attempt, schemaVersion int64, payload string) error {
	start := time.Now()
	defer observeWrite("complete_job", start)
	tx, err := s.db.Begin()
	if err != nil {
		return fmt.Errorf("完成任务开事务失败: %w", err)
	}
	defer tx.Rollback()

	var incidentID, state, jobOwner string
	var jobAttempt int64
	err = tx.QueryRow(`SELECT incident_id, state, owner, attempt FROM diagnosis_jobs WHERE id = ?`, jobID).
		Scan(&incidentID, &state, &jobOwner, &jobAttempt)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("%w: job %s not found", ErrStaleResult, jobID)
	}
	if err != nil {
		return fmt.Errorf("读取任务失败: %w", err)
	}
	if state != model.JobRunning || jobOwner != owner || jobAttempt != attempt {
		return fmt.Errorf("%w: job %s state=%s owner=%s attempt=%d (提交者 owner=%s attempt=%d)",
			ErrStaleResult, jobID, state, jobOwner, jobAttempt, owner, attempt)
	}

	nowMS := model.UnixMS(time.Now())
	if _, err := tx.Exec(`UPDATE diagnosis_jobs
		SET state = ?, lease_until_ms = 0, last_error_code = '', version = version + 1, updated_ms = ?
		WHERE id = ?`, model.JobSucceeded, nowMS, jobID); err != nil {
		return fmt.Errorf("更新任务状态失败: %w", err)
	}
	if _, err := tx.Exec(`INSERT INTO diagnosis_attempts (job_id, attempt_no, error_code, created_ms)
		VALUES (?,?,?,?)`, jobID, attempt, "", nowMS); err != nil {
		return fmt.Errorf("写入尝试记录失败: %w", err)
	}
	if _, err := tx.Exec(`INSERT INTO reports (job_id, attempt_no, schema_version, payload, validation, created_ms)
		VALUES (?,?,?,?,?,?)`, jobID, attempt, schemaVersion, payload, "", nowMS); err != nil {
		return fmt.Errorf("写入报告失败: %w", err)
	}
	if _, err := tx.Exec(`UPDATE incidents SET status = ?, version = version + 1 WHERE id = ?`,
		model.IncidentSucceeded, incidentID); err != nil {
		return fmt.Errorf("更新事件状态失败: %w", err)
	}
	return tx.Commit()
}

// FailJob 失败写回:可重试且未超最大尝试 → retry_wait(backoff 后再排);
// 否则 failed 终态,事件同步 failed。校验 owner/attempt,迟到结果拒绝。
func (s *SQLiteStore) FailJob(jobID, owner string, attempt int64, errCode string, retryable bool,
	backoff time.Duration, maxAttempts int64, now time.Time) error {
	start := time.Now()
	defer observeWrite("fail_job", start)
	tx, err := s.db.Begin()
	if err != nil {
		return fmt.Errorf("失败写回开事务失败: %w", err)
	}
	defer tx.Rollback()

	var incidentID, state, jobOwner string
	var jobAttempt int64
	err = tx.QueryRow(`SELECT incident_id, state, owner, attempt FROM diagnosis_jobs WHERE id = ?`, jobID).
		Scan(&incidentID, &state, &jobOwner, &jobAttempt)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("%w: job %s not found", ErrStaleResult, jobID)
	}
	if err != nil {
		return fmt.Errorf("读取任务失败: %w", err)
	}
	if state != model.JobRunning || jobOwner != owner || jobAttempt != attempt {
		return fmt.Errorf("%w: job %s state=%s owner=%s attempt=%d (提交者 owner=%s attempt=%d)",
			ErrStaleResult, jobID, state, jobOwner, jobAttempt, owner, attempt)
	}

	nowMS := model.UnixMS(now)
	nextState := model.JobFailed
	nextRun := nowMS
	if retryable && attempt < maxAttempts {
		nextState = model.JobRetryWait
		nextRun = nowMS + backoff.Milliseconds()
	}
	if _, err := tx.Exec(`UPDATE diagnosis_jobs
		SET state = ?, next_run_at_ms = ?, lease_until_ms = 0, last_error_code = ?,
		    version = version + 1, updated_ms = ?
		WHERE id = ?`, nextState, nextRun, errCode, nowMS, jobID); err != nil {
		return fmt.Errorf("更新任务状态失败: %w", err)
	}
	if _, err := tx.Exec(`INSERT INTO diagnosis_attempts (job_id, attempt_no, error_code, created_ms)
		VALUES (?,?,?,?)`, jobID, attempt, errCode, nowMS); err != nil {
		return fmt.Errorf("写入尝试记录失败: %w", err)
	}
	if nextState == model.JobFailed {
		if _, err := tx.Exec(`UPDATE incidents SET status = ?, version = version + 1 WHERE id = ?`,
			model.IncidentFailed, incidentID); err != nil {
			return fmt.Errorf("更新事件状态失败: %w", err)
		}
	}
	return tx.Commit()
}

// NeedsReviewJob 伪造/校验失败路径:报告保留受限副本 + validation 标记,
// 任务与事件进入 needs_review 终态,等待人工复核(手册 §8.5)。
func (s *SQLiteStore) NeedsReviewJob(jobID, owner string, attempt int64, payload, validation string) error {
	start := time.Now()
	defer observeWrite("needs_review", start)
	tx, err := s.db.Begin()
	if err != nil {
		return fmt.Errorf("needs_review 开事务失败: %w", err)
	}
	defer tx.Rollback()

	var incidentID, state, jobOwner string
	var jobAttempt int64
	err = tx.QueryRow(`SELECT incident_id, state, owner, attempt FROM diagnosis_jobs WHERE id = ?`, jobID).
		Scan(&incidentID, &state, &jobOwner, &jobAttempt)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("%w: job %s not found", ErrStaleResult, jobID)
	}
	if err != nil {
		return fmt.Errorf("读取任务失败: %w", err)
	}
	if state != model.JobRunning || jobOwner != owner || jobAttempt != attempt {
		return fmt.Errorf("%w: job %s state=%s owner=%s attempt=%d (提交者 owner=%s attempt=%d)",
			ErrStaleResult, jobID, state, jobOwner, jobAttempt, owner, attempt)
	}

	nowMS := model.UnixMS(time.Now())
	if _, err := tx.Exec(`UPDATE diagnosis_jobs
		SET state = ?, lease_until_ms = 0, last_error_code = 'report_validation_failed',
		    version = version + 1, updated_ms = ?
		WHERE id = ?`, model.JobNeedsReview, nowMS, jobID); err != nil {
		return fmt.Errorf("更新任务状态失败: %w", err)
	}
	if _, err := tx.Exec(`INSERT INTO diagnosis_attempts (job_id, attempt_no, error_code, created_ms)
		VALUES (?,?,?,?)`, jobID, attempt, "report_validation_failed", nowMS); err != nil {
		return fmt.Errorf("写入尝试记录失败: %w", err)
	}
	if _, err := tx.Exec(`INSERT INTO reports (job_id, attempt_no, schema_version, payload, validation, created_ms)
		VALUES (?,?,?,?,?,?)`, jobID, attempt, 1, payload, validation, nowMS); err != nil {
		return fmt.Errorf("写入受限报告副本失败: %w", err)
	}
	if _, err := tx.Exec(`UPDATE incidents SET status = ?, version = version + 1 WHERE id = ?`,
		model.IncidentNeedsReview, incidentID); err != nil {
		return fmt.Errorf("更新事件状态失败: %w", err)
	}
	return tx.Commit()
}

// RecoverExpiredLeases 回收过期租约:running 且 lease_until 已过的任务回到 queued。
// 重启与心跳超时共用此路径;返回回收数量。
func (s *SQLiteStore) RecoverExpiredLeases(now time.Time) (int64, error) {
	res, err := s.db.Exec(`UPDATE diagnosis_jobs
		SET state = ?, owner = '', lease_until_ms = 0, version = version + 1, updated_ms = ?
		WHERE state = ? AND lease_until_ms > 0 AND lease_until_ms < ?`,
		model.JobQueued, model.UnixMS(now), model.JobRunning, model.UnixMS(now))
	if err != nil {
		return 0, fmt.Errorf("回收过期租约失败: %w", err)
	}
	return res.RowsAffected()
}

// CancelOwnerJobs 取消指定 owner 的在途任务(本实例停机时调用),事件同步 canceled。
func (s *SQLiteStore) CancelOwnerJobs(owner string) (int64, error) {
	ids, err := s.db.Query(`SELECT incident_id FROM diagnosis_jobs WHERE state = ? AND owner = ?`,
		model.JobRunning, owner)
	if err != nil {
		return 0, fmt.Errorf("查询在途任务失败: %w", err)
	}
	var incidentIDs []string
	for ids.Next() {
		var id string
		if err := ids.Scan(&id); err != nil {
			ids.Close()
			return 0, fmt.Errorf("读取在途任务失败: %w", err)
		}
		incidentIDs = append(incidentIDs, id)
	}
	ids.Close()
	if err := ids.Err(); err != nil {
		return 0, fmt.Errorf("遍历在途任务失败: %w", err)
	}

	res, err := s.db.Exec(`UPDATE diagnosis_jobs
		SET state = ?, owner = '', lease_until_ms = 0, version = version + 1, updated_ms = ?
		WHERE state = ? AND owner = ?`,
		model.JobCanceled, model.UnixMS(time.Now()), model.JobRunning, owner)
	if err != nil {
		return 0, fmt.Errorf("取消在途任务失败: %w", err)
	}
	n, _ := res.RowsAffected()
	for _, id := range incidentIDs {
		if _, err := s.db.Exec(`UPDATE incidents SET status = ?, version = version + 1 WHERE id = ?`,
			model.IncidentCanceled, id); err != nil {
			return n, fmt.Errorf("更新取消事件状态失败: %w", err)
		}
	}
	return n, nil
}

// RetryJob 操作者复核后的重跑入口(B12):只允许 needs_review/failed/canceled 终态重排。
// newSnapshotID 为空 = 同快照重试(保留原证据版本);非空 = 重新采证(调用方已发布新快照)。
// 条件 UPDATE 保证并发重复点击只有一个生效;事件状态同步回 queued。
func (s *SQLiteStore) RetryJob(jobID, newSnapshotID string, now time.Time) error {
	start := time.Now()
	defer observeWrite("retry_job", start)
	tx, err := s.db.Begin()
	if err != nil {
		return fmt.Errorf("重试开事务失败: %w", err)
	}
	defer tx.Rollback()

	var incidentID, state, snapshotID string
	if err := tx.QueryRow(`SELECT incident_id, state, snapshot_id FROM diagnosis_jobs WHERE id = ?`, jobID).
		Scan(&incidentID, &state, &snapshotID); err != nil {
		return fmt.Errorf("读取任务失败: %w", err)
	}
	if state != model.JobNeedsReview && state != model.JobFailed && state != model.JobCanceled {
		return fmt.Errorf("任务 %s 当前状态 %s 不允许重试", jobID, state)
	}
	if newSnapshotID == "" {
		newSnapshotID = snapshotID // 同快照重试:保留原证据版本
	}
	res, err := tx.Exec(`UPDATE diagnosis_jobs
		SET state = ?, snapshot_id = ?, owner = '', lease_until_ms = 0,
		    next_run_at_ms = ?, last_error_code = '', version = version + 1, updated_ms = ?
		WHERE id = ? AND state = ?`,
		model.JobQueued, newSnapshotID, model.UnixMS(now), model.UnixMS(now), jobID, state)
	if err != nil {
		return fmt.Errorf("重排任务失败: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("任务 %s 已被并发重试,本次忽略", jobID)
	}
	if _, err := tx.Exec(`UPDATE incidents SET status = ?, version = version + 1 WHERE id = ?`,
		model.IncidentQueued, incidentID); err != nil {
		return fmt.Errorf("更新事件状态失败: %w", err)
	}
	return tx.Commit()
}
