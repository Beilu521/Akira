package app

// PlatformService(任务10):HTTP 层背后的服务接口实现 —— stdlib 仪表盘与
// Gin 传输层共用同一业务实现,框架迁移不改变核心引擎与数据访问语义。

import (
	"encoding/json"
	"fmt"
	"time"

	"akira-reference/internal/diagnosis"
	"akira-reference/internal/model"
	"akira-reference/internal/storage"
)

// PlatformService 是仪表盘/HTTP API 的只读服务 + 审批记账。
type PlatformService struct {
	store *storage.SQLiteStore
}

func NewPlatformService(store *storage.SQLiteStore) *PlatformService {
	return &PlatformService{store: store}
}

// IncidentCounts 事件状态统计。
func (s *PlatformService) IncidentCounts() (map[string]int64, error) {
	return s.store.CountIncidentsByStatus()
}

// IncidentList 最近事件列表。
func (s *PlatformService) IncidentList(limit int) ([]*model.Incident, error) {
	return s.store.RecentIncidents(limit)
}

// IncidentListFiltered 按状态/级别/规则筛选事件(C08),保持 storage 的稳定排序
// (recent 按 last_seen 倒序),筛选在已排序结果上做,不破坏顺序。空条件 = 不过滤。
func (s *PlatformService) IncidentListFiltered(limit int, status, severity, ruleID string) ([]IncidentDTO, error) {
	incidents, err := s.store.RecentIncidents(limit * 4) // 多取一些再过滤,避免首页空
	if err != nil {
		return nil, err
	}
	out := make([]IncidentDTO, 0, limit)
	for _, inc := range incidents {
		if status != "" && inc.Status != status {
			continue
		}
		if severity != "" && inc.Severity != severity {
			continue
		}
		if ruleID != "" && inc.RuleID != ruleID {
			continue
		}
		out = append(out, PublicIncident(inc))
		if len(out) >= limit {
			break
		}
	}
	return out, nil
}

// ===== HTTP 边界 DTO(A05) =====
// 领域模型不带 json tag,直接序列化会泄漏 Go 字段名(ID/LastSeenMS/RuleID),
// 页面按 id/last_seen_ms/rule_id 读取会拿到空值。DTO 是唯一对外契约,
// 两个传输层(stdlib Dashboard 与 Gin)共用,保证合同一致。

type IncidentDTO struct {
	ID            string `json:"id"`
	SchemaVersion int    `json:"schema_version"`
	SourceID      string `json:"source_id"`
	RuleID        string `json:"rule_id"`
	Severity      string `json:"severity"`
	Title         string `json:"title"`
	FirstSeenMS   int64  `json:"first_seen_ms"`
	LastSeenMS    int64  `json:"last_seen_ms"`
	Count         int64  `json:"count"`
	Status        string `json:"status"`
	Version       int64  `json:"version"`
}

type JobDTO struct {
	ID            string `json:"id"`
	IncidentID    string `json:"incident_id"`
	SnapshotID    string `json:"snapshot_id"`
	State         string `json:"state"`
	Attempt       int64  `json:"attempt"`
	Version       int64  `json:"version"`
	Owner         string `json:"owner"`
	LastErrorCode string `json:"last_error_code"`
	NextRunAtMS   int64  `json:"next_run_at_ms"`
	LeaseUntilMS  int64  `json:"lease_until_ms"`
}

type NotificationDTO struct {
	ID         int64  `json:"id"`
	IncidentID string `json:"incident_id"`
	JobID      string `json:"job_id"`
	Channel    string `json:"channel"`
	Status     string `json:"status"`
	Payload    string `json:"payload"`
	Error      string `json:"error"`
	CreatedMS  int64  `json:"created_ms"`
	SentMS     int64  `json:"sent_ms"`
}

type ApprovalDTO struct {
	ID          int64  `json:"id"`
	IncidentID  string `json:"incident_id"`
	ActionIndex int64  `json:"action_index"`
	ActionText  string `json:"action_text"`
	Approver    string `json:"approver"`
	Note        string `json:"note"`
	Status      string `json:"status"`
	CreatedMS   int64  `json:"created_ms"`
}

func PublicIncident(i *model.Incident) IncidentDTO {
	return IncidentDTO{i.ID, i.SchemaVersion, i.SourceID, i.RuleID, i.Severity, i.Title,
		i.FirstSeenMS, i.LastSeenMS, i.Count, i.Status, i.Version}
}

func PublicIncidents(in []*model.Incident) []IncidentDTO {
	out := make([]IncidentDTO, 0, len(in))
	for _, i := range in {
		out = append(out, PublicIncident(i))
	}
	return out
}

func PublicJob(j *model.Job) JobDTO {
	return JobDTO{j.ID, j.IncidentID, j.SnapshotID, j.State, j.Attempt, j.Version,
		j.Owner, j.LastErrorCode, j.NextRunAtMS, j.LeaseUntilMS}
}

func PublicJobs(in []*model.Job) []JobDTO {
	out := make([]JobDTO, 0, len(in))
	for _, j := range in {
		out = append(out, PublicJob(j))
	}
	return out
}

func PublicNotification(n *storage.Notification) NotificationDTO {
	return NotificationDTO{n.ID, n.IncidentID, n.JobID, n.Channel, n.Status, n.Payload, n.Error, n.CreatedMS, n.SentMS}
}

func PublicNotifications(in []*storage.Notification) []NotificationDTO {
	out := make([]NotificationDTO, 0, len(in))
	for _, n := range in {
		out = append(out, PublicNotification(n))
	}
	return out
}

func PublicApproval(a *storage.Approval) ApprovalDTO {
	return ApprovalDTO{a.ID, a.IncidentID, a.ActionIndex, a.ActionText, a.Approver, a.Note, a.Status, a.CreatedMS}
}

func PublicApprovals(in []*storage.Approval) []ApprovalDTO {
	out := make([]ApprovalDTO, 0, len(in))
	for _, a := range in {
		out = append(out, PublicApproval(a))
	}
	return out
}

// IncidentDetail 事件详情:事件 + 最新报告 + 审批记录。
type IncidentDetail struct {
	Incident  IncidentDTO     `json:"incident"`
	Report    json.RawMessage `json:"report"`
	Approvals []ApprovalDTO   `json:"approvals"`
}

func (s *PlatformService) Incident(id string) (*IncidentDetail, error) {
	inc, err := s.store.GetIncident(id)
	if err != nil {
		return nil, err
	}
	payload, err := s.store.LatestReportByIncident(id)
	if err != nil {
		return nil, err
	}
	if payload == "" {
		payload = "null"
	}
	approvals, err := s.store.ListApprovals(id, 50)
	if err != nil {
		return nil, err
	}
	return &IncidentDetail{Incident: PublicIncident(inc), Report: json.RawMessage(payload), Approvals: PublicApprovals(approvals)}, nil
}

// JobList 最近任务。
func (s *PlatformService) JobList(limit int) ([]*model.Job, error) {
	return s.store.RecentJobs(limit)
}

// NotificationList 最近通知。
func (s *PlatformService) NotificationList(limit int) ([]*storage.Notification, error) {
	return s.store.RecentNotifications(limit)
}

// ApprovalList 审批台账(incidentID 为空查全部)。
func (s *PlatformService) ApprovalList(incidentID string, limit int) ([]*storage.Approval, error) {
	return s.store.ListApprovals(incidentID, limit)
}

// RetryIncident 操作者复核后的重跑(B12):从事件定位最新任务,
// newSnapshotID 为空走同快照重试,非空走重新采证(调用方负责先发布新快照)。
// actor 记入审计台账(迭代 A);审计失败不阻断重试,由 slog 兜底。
func (s *PlatformService) RetryIncident(incidentID, newSnapshotID, actor string) error {
	jobs, err := s.store.RecentJobs(500)
	if err != nil {
		return err
	}
	var target *model.Job
	for _, j := range jobs {
		if j.IncidentID == incidentID {
			target = j
			break
		}
	}
	if target == nil {
		return fmt.Errorf("事件 %s 没有可重试的任务", incidentID)
	}
	if err := s.store.RetryJob(target.ID, newSnapshotID, time.Now()); err != nil {
		return err
	}
	mode := "same_snapshot"
	if newSnapshotID != "" {
		mode = "recollect"
	}
	if aerr := s.store.RecordAudit("retry", actor, "", incidentID, map[string]any{
		"job_id": target.ID, "mode": mode, "snapshot_id": newSnapshotID}); aerr != nil {
		return fmt.Errorf("重试已生效但审计落库失败(需人工核对): %w", aerr)
	}
	return nil
}

// HealthReport 区分进程活跃与依赖就绪(B07/D03 迭代):liveness 看 Alive,
// readiness 看 DBReady;两者都通过 /api/health 暴露。
type HealthReport struct {
	Alive   bool `json:"alive"`
	DBReady bool `json:"db_ready"`
}

// ProbeHealth 只读探测,不修改运行态。
func (s *PlatformService) ProbeHealth() HealthReport {
	h := HealthReport{Alive: true}
	if _, err := s.store.CountIncidentsByStatus(); err == nil {
		h.DBReady = true
	}
	return h
}

// Approve 记录审批:校验事件存在、报告存在、动作下标有效、未重复审批。
// 仅记账,不执行修复动作。
func (s *PlatformService) Approve(incidentID string, actionIndex int64, approver, note string) (string, error) {
	if incidentID == "" || approver == "" || actionIndex < 0 {
		return "", fmt.Errorf("incident_id/action_index/approver required")
	}
	inc, err := s.store.GetIncident(incidentID)
	if err != nil {
		return "", err
	}
	payload, err := s.store.LatestReportByIncident(inc.ID)
	if err != nil || payload == "" {
		return "", fmt.Errorf("incident has no report to approve")
	}
	var rep diagnosis.Report
	if err := json.Unmarshal([]byte(payload), &rep); err != nil {
		// schema2 载荷的 evidence 是对象数组;用宽容解析读出动作清单
		var lerr error
		rep, lerr = diagnosis.ParseReportLoose(payload)
		if lerr != nil {
			return "", fmt.Errorf("report payload corrupted: %w", err)
		}
	}
	if actionIndex >= int64(len(rep.Actions)) {
		return "", fmt.Errorf("action_index %d out of range (report has %d actions)", actionIndex, len(rep.Actions))
	}
	granted, err := s.store.HasApproval(inc.ID, actionIndex)
	if err != nil {
		return "", err
	}
	if granted {
		return "", fmt.Errorf("action already approved")
	}
	actionText := rep.Actions[actionIndex]
	if err := s.store.GrantApproval(inc.ID, actionIndex, actionText, approver, note); err != nil {
		return "", err
	}
	// 迭代 A:审批写入审计台账;失败不撤销审批但必须显式报错,由调用方复核
	if aerr := s.store.RecordAudit("approve", approver, "", inc.ID, map[string]any{
		"action_index": actionIndex, "action": actionText, "note": note}); aerr != nil {
		return "", fmt.Errorf("审批已记账但审计落库失败(需人工核对): %w", aerr)
	}
	return actionText, nil
}
