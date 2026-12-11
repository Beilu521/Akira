package app

// PlatformService(任务10):HTTP 层背后的服务接口实现 —— stdlib 仪表盘与
// Gin 传输层共用同一业务实现,框架迁移不改变核心引擎与数据访问语义。

import (
	"encoding/json"
	"fmt"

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

// IncidentDetail 事件详情:事件 + 最新报告 + 审批记录。
type IncidentDetail struct {
	Incident  *model.Incident     `json:"incident"`
	Report    json.RawMessage     `json:"report"`
	Approvals []*storage.Approval `json:"approvals"`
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
	return &IncidentDetail{Incident: inc, Report: json.RawMessage(payload), Approvals: approvals}, nil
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
	return actionText, nil
}
