package app

// 审批服务(阶段7):报告建议动作的人工审批记账。
// 只记录授权事实,不自动执行任何修复动作 —— 执行决策永远在人。

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	"akira-reference/internal/diagnosis"
	"akira-reference/internal/storage"
)

// GrantApprovalCLI 为指定事件的第 actionIndex 条建议动作记录审批。
// 校验:事件存在、报告存在、动作下标有效、未重复审批。
func GrantApprovalCLI(dataDir, incidentID string, actionIndex int64, approver, note string) (string, error) {
	store, _, err := openStatusStore(dataDir)
	if err != nil {
		return "", err
	}
	defer store.Close()

	inc, err := store.GetIncident(incidentID)
	if err != nil {
		return "", err
	}
	payload, err := store.LatestReportByIncident(inc.ID)
	if err != nil {
		return "", err
	}
	if payload == "" {
		return "", fmt.Errorf("事件 %s 暂无报告,无可审批动作", incidentID)
	}
	var rep diagnosis.Report
	if err := json.Unmarshal([]byte(payload), &rep); err != nil {
		return "", fmt.Errorf("报告载荷损坏: %w", err)
	}
	if actionIndex < 0 || actionIndex >= int64(len(rep.Actions)) {
		return "", fmt.Errorf("action_index %d 越界(报告共 %d 条动作)", actionIndex, len(rep.Actions))
	}
	granted, err := store.HasApproval(inc.ID, actionIndex)
	if err != nil {
		return "", err
	}
	if granted {
		return "", fmt.Errorf("动作 #%d 已审批,拒绝重复记账", actionIndex)
	}
	actionText := rep.Actions[actionIndex]
	if err := store.GrantApproval(inc.ID, actionIndex, actionText, approver, note); err != nil {
		return "", err
	}
	return actionText, nil
}

// ListApprovalsCLI 查询审批台账(incidentID 为空查全部)。
func ListApprovalsCLI(dataDir, incidentID string, limit int) ([]*storage.Approval, error) {
	store, _, err := openStatusStore(dataDir)
	if err != nil {
		return nil, err
	}
	defer store.Close()
	return store.ListApprovals(incidentID, limit)
}

// openStatusStore 按 status 同样的规则定位平台库。
func openStatusStore(dataDir string) (*storage.SQLiteStore, string, error) {
	dbPath := filepath.Join(dataDir, "akira.db")
	if lock, err := ReadInstanceLock(dataDir); err == nil && lock.DbPath != "" {
		dbPath = lock.DbPath
	}
	if _, err := os.Stat(dbPath); os.IsNotExist(err) {
		return nil, "", fmt.Errorf("数据目录 %s 下没有平台库", dataDir)
	}
	store, err := storage.OpenPlatform(dbPath)
	if err != nil {
		return nil, "", err
	}
	return store, dbPath, nil
}
