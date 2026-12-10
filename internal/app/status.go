package app

// status 快照:实例锁 + 事件统计 + 最近事件;stop/status 都以数据目录定位实例。

import (
	"fmt"
	"os"
	"path/filepath"

	"akira-reference/internal/model"
	"akira-reference/internal/storage"
)

// StatusSnapshot 是 status 命令的数据源;Lock 为 nil 表示实例未运行。
type StatusSnapshot struct {
	DataDir   string
	Lock      *InstanceInfo
	Incidents map[string]int64
	Recent    []*model.Incident
}

// LoadStatus 读取实例状态;数据库不存在时统计为空(首次启动前的查询也是合法状态)。
func LoadStatus(dataDir string, limit int) (*StatusSnapshot, error) {
	snap := &StatusSnapshot{
		DataDir:   dataDir,
		Incidents: map[string]int64{},
	}
	lock, err := ReadInstanceLock(dataDir)
	switch {
	case err == nil:
		snap.Lock = lock
	case os.IsNotExist(err):
		// 未运行:继续读历史
	default:
		return nil, fmt.Errorf("读取实例锁失败: %w", err)
	}

	dbPath := ""
	if snap.Lock != nil && snap.Lock.DbPath != "" {
		dbPath = snap.Lock.DbPath
	} else {
		dbPath = filepath.Join(dataDir, "akira.db")
	}
	if _, err := os.Stat(dbPath); os.IsNotExist(err) {
		return snap, nil
	}
	store, err := storage.OpenPlatform(dbPath)
	if err != nil {
		return nil, fmt.Errorf("打开平台库失败: %w", err)
	}
	defer store.Close()

	if snap.Incidents, err = store.CountIncidentsByStatus(); err != nil {
		return nil, err
	}
	if snap.Recent, err = store.RecentIncidents(limit); err != nil {
		return nil, err
	}
	return snap, nil
}

// LatestReport 查询指定事件的最新报告载荷(status/diagnose 查历史用)。
func LatestReport(dataDir string, incidentID string) (string, error) {
	dbPath := filepath.Join(dataDir, "akira.db")
	if lock, err := ReadInstanceLock(dataDir); err == nil && lock.DbPath != "" {
		dbPath = lock.DbPath
	}
	if _, err := os.Stat(dbPath); os.IsNotExist(err) {
		return "", nil
	}
	store, err := storage.OpenPlatform(dbPath)
	if err != nil {
		return "", err
	}
	defer store.Close()
	inc, err := store.GetIncident(incidentID)
	if err != nil {
		return "", err
	}
	// 事件当前没有活跃 Job(已终态)时,取该事件最后一个 Job 的报告
	return store.LatestReportByIncident(inc.ID)
}
