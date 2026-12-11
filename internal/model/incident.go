package model

import (
	"crypto/sha256"
	"encoding/hex"
	"regexp"
	"strings"
	"time"
)

// Incident 是新事件模型的身份与归并单元;Evidence 契约见手册 §5.3。
// ID 是事件身份,Fingerprint 是归并依据:输入为稳定 source_id、rule_id、归一化症状,
// 不含动态 request_id 等易变内容,否则无法收敛。
type Incident struct {
	ID            string
	SchemaVersion int
	SourceID      string
	RuleID        string
	Fingerprint   string
	Severity      string
	Title         string
	FirstSeenMS   int64
	LastSeenMS    int64
	Count         int64
	Status        string
	Version       int64
}

// Job 是一次诊断任务的持久状态;领取用条件更新,禁止先 SELECT 再无条件 UPDATE。
// SnapshotID 绑定本任务专属的不可变证据快照(改进计划任务2):空串表示旧任务/证据缺失。
type Job struct {
	ID            string
	IncidentID    string
	SnapshotID    string
	State         string
	Attempt       int64
	Version       int64
	Owner         string
	LastErrorCode string
	NextRunAtMS   int64
	LeaseUntilMS  int64
}

// Incident 状态机(手册 §5.4):detected → queued → running → succeeded;
// retry_wait → queued;needs_review/failed/canceled 为终态。
// succeeded 表示诊断产生有效报告,不是故障已修复;resolved 是独立的恢复状态,需人工确认。
const (
	IncidentQueued      = "queued"
	IncidentRunning     = "running"
	IncidentSucceeded   = "succeeded"
	IncidentNeedsReview = "needs_review"
	IncidentFailed      = "failed"
	IncidentCanceled    = "canceled"
)

// Job 状态机:queued → running → succeeded / retry_wait → queued / failed / canceled。
const (
	JobQueued      = "queued"
	JobRunning     = "running"
	JobRetryWait   = "retry_wait"
	JobSucceeded   = "succeeded"
	JobFailed      = "failed"
	JobNeedsReview = "needs_review"
	JobCanceled    = "canceled"
)

// IncidentSchemaVersion 是 Incident/报告载荷的当前 schema 版本。
const IncidentSchemaVersion = 1

var symptomDigits = regexp.MustCompile(`\d+`)

// NormalizeSymptom 归一化症状文本:小写、数字段替换为 '#'、空白折叠。
// 使 seg-77 与 seg-78、不同 request_id 归并为同一症状,避免指纹无法收敛。
func NormalizeSymptom(s string) string {
	s = strings.ToLower(s)
	s = symptomDigits.ReplaceAllString(s, "#")
	fields := strings.Fields(s)
	return strings.Join(fields, " ")
}

// IncidentFingerprint 稳定指纹:sha256(source_id|rule_id|归一化症状) 的十六进制前 32 位。
func IncidentFingerprint(sourceID, ruleID, symptom string) string {
	sum := sha256.Sum256([]byte(sourceID + "|" + ruleID + "|" + NormalizeSymptom(symptom)))
	return hex.EncodeToString(sum[:])[:32]
}

// MapSeverity 把旧 Alert 的严重级别映射为 P0-P3;
// 旧版词面值有明确映射(critical→P1,warning→P2,info→P3);
// 未知值不无声升级,统一落最低档 P3(调用方可据此记录)。
func MapSeverity(s string) string {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "p0":
		return "P0"
	case "p1":
		return "P1"
	case "p2":
		return "P2"
	case "p3":
		return "P3"
	case "critical", "fatal", "error":
		return "P1"
	case "warning", "warn":
		return "P2"
	default:
		return "P3"
	}
}

// UnixMS 时间转 UTC 毫秒时间戳。
func UnixMS(t time.Time) int64 {
	return t.UTC().UnixMilli()
}
