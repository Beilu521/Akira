package app

// MCP 平台只读查询(阶段7):把 Incident 状态与报告暴露给 MCP 客户端。
// 只读:不暴露 stop/approve 等有副作用的操作 —— 工具暴露讲最小权限。

import (
	"encoding/json"
	"fmt"
)

// PlatformStatusMCP 实例状态 + 事件统计 + 最近事件(MCP platform_status 工具)。
func PlatformStatusMCP(dataDir string, limit int) (map[string]any, error) {
	if limit <= 0 {
		limit = 20
	}
	snap, err := LoadStatus(dataDir, limit)
	if err != nil {
		return nil, err
	}
	running := snap.Lock != nil
	out := map[string]any{
		"running":   running,
		"incidents": snap.Incidents,
		"recent":    snap.Recent,
	}
	if running {
		out["instance_id"] = snap.Lock.InstanceID
		out["pid"] = snap.Lock.PID
		out["lite"] = snap.Lock.Lite
	}
	return out, nil
}

// IncidentDetailMCP 事件详情 + 最新报告载荷(MCP platform_incident 工具)。
func IncidentDetailMCP(dataDir, incidentID string) (map[string]any, error) {
	if incidentID == "" {
		return nil, fmt.Errorf("incident_id required")
	}
	store, _, err := openStatusStore(dataDir)
	if err != nil {
		return nil, err
	}
	defer store.Close()
	inc, err := store.GetIncident(incidentID)
	if err != nil {
		return nil, err
	}
	payload, err := store.LatestReportByIncident(inc.ID)
	if err != nil {
		return nil, err
	}
	report := json.RawMessage("null")
	if payload != "" {
		report = json.RawMessage(payload)
	}
	return map[string]any{"incident": inc, "report": report}, nil
}
