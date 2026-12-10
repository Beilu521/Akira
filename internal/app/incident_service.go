package app

// IncidentService:旧 Alert → 新 Incident 的转换与提交(手册 §5.3 映射规则)。
// RuleID 保留,File 映射 SourceID,severity 明确映射 P0-P3(未知值落 P3,不无声升级),
// Line 进入归一化症状参与指纹;Count 至少 1。

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"time"

	"akira-reference/internal/metrics"
	"akira-reference/internal/model"
)

// AlertToIncident 把旧告警映射为新事件;symptom 用告警原文参与指纹(内部已归一化)。
func AlertToIncident(a model.Alert, now time.Time) *model.Incident {
	sourceID := a.File
	if sourceID == "" {
		sourceID = "unknown"
	}
	title := []rune(a.Line)
	if len(title) > 120 {
		title = title[:120]
	}
	return &model.Incident{
		ID:            newID("inc"),
		SchemaVersion: model.IncidentSchemaVersion,
		SourceID:      sourceID,
		RuleID:        a.RuleID,
		Fingerprint:   model.IncidentFingerprint(sourceID, a.RuleID, a.Line),
		Severity:      model.MapSeverity(a.Severity),
		Title:         string(title),
		FirstSeenMS:   model.UnixMS(now),
		LastSeenMS:    model.UnixMS(now),
		Count:         int64(max(1, a.Count)),
		Status:        model.IncidentQueued,
		Version:       1,
	}
}

// newID 生成 "前缀-随机hex" 的实体 ID。
func newID(prefix string) string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		// 随机源不可用是致命装配错误;回退到纳秒时钟,仍保证唯一性概率足够
		return fmt.Sprintf("%s-%016x", prefix, time.Now().UnixNano())
	}
	return prefix + "-" + hex.EncodeToString(b[:])
}

// SubmitAlert 转换并提交告警:归并窗口内的重复告警只累加事件计数,不重复建任务。
func (s *Scheduler) SubmitAlert(a model.Alert) (incidentID string, merged bool, err error) {
	inc := AlertToIncident(a, time.Now())
	jobID := newID("job")
	merged, err = s.store.SubmitIncident(inc, jobID, s.cfg.AggregateWindow, time.Now())
	if err != nil {
		return "", false, err // 数据库不可写时明确报错,不宣称任务已接收
	}
	if !merged {
		s.Wake()
		metrics.PlatformIncidentsTotal.WithLabelValues("queued").Inc()
	}
	return inc.ID, merged, nil
}
