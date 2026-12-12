package app

// 审批服务(阶段7):报告建议动作的人工审批记账。
// 只记录授权事实,不自动执行任何修复动作 —— 执行决策永远在人。

import (
	"fmt"
	"os"
	"path/filepath"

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

	// A08:CLI 与 HTTP 复用同一审批服务 —— 事件/报告存在、schema2 与 schema1
	// 的兼容读取、重复审批/越界/缺参业务语义全部由服务统一处理。
	return NewPlatformService(store).Approve(incidentID, actionIndex, approver, note)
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
