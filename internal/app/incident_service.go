package app

// IncidentService:旧 Alert → 新 Incident 的转换与提交(手册 §5.3 映射规则)。
// RuleID 保留,File 映射 SourceID,severity 明确映射 P0-P3(未知值落 P3,不无声升级),
// Line 进入归一化症状参与指纹;Count 至少 1。
//
// 提交流程(改进计划任务2):
//  1. 窗口内归并:只累加计数,不建新任务、不发布快照(重复告警零采集开销);
//  2. 新事件:先发布不可变快照 → 事件+任务+SnapshotID 同事务落库 → 唤醒;
//     数据库提交失败立即回收快照,绝不返回"已接收"。
// SourceID 保留原始路径用于程序审计;送入模型的来源字段在 scheduler 中映射为别名。

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"path/filepath"
	"time"

	"akira/internal/evidence"
	"akira/internal/metrics"
	"akira/internal/model"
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

// aliasSource 把来源映射为送入模型的稳定别名:宿主绝对路径不进模型上下文,
// 原路径只保留在数据库审计字段(SourceID)与快照审计标记中。
func aliasSource(sourceID string) string {
	if IsK8sSource(sourceID) {
		return sourceID // k8s://prod 本身不含宿主路径
	}
	return "file:" + filepath.Base(sourceID)
}

// SubmitAlert 转换并提交告警。recent 是该来源最近收集的文本行(仅 K8s 来源用于快照)。
func (s *Scheduler) SubmitAlert(a model.Alert, recent []string) (incidentID string, merged bool, err error) {
	inc := AlertToIncident(a, time.Now())
	// 1) 窗口内归并:不建任务、不发布快照
	id, merged, err := s.store.MergeIncident(inc.Fingerprint, inc.Count, s.cfg.AggregateWindow, time.Now())
	if err != nil {
		return "", false, err
	}
	if merged {
		return id, true, nil
	}
	// 2) 新事件:先固定证据,再提交任务(同一事务绑定 SnapshotID)
	if s.evidence == nil {
		return "", false, fmt.Errorf("evidence service not configured")
	}
	// F01:实时流带触发行字节偏移 → 窗口对准触发行;偏移未知退回旧行号/尾部逻辑
	var set *evidence.Set
	var cleanup func()
	var capErr error
	if a.ByteOffset > 0 {
		set, cleanup, capErr = s.evidence.CaptureForSourceAt(a.File, recent, a.ByteOffset)
	} else {
		set, cleanup, capErr = s.evidence.CaptureForSource(a.File, recent, int64(a.LineNo))
	}
	if capErr != nil {
		return "", false, capErr // 快照发布失败:事件未入库,明确报错(不宣称已接收)
	}
	jobID := newID("job")
	if _, err := s.store.SubmitIncidentWithSnapshot(inc, jobID, set.ID, s.cfg.AggregateWindow, time.Now()); err != nil {
		cleanup() // 提交失败 → 立即回收孤立快照
		return "", false, err
	}
	// 告警/诊断解耦:事件持久化成功即发"已检测"通知(与诊断终态通知用同一事件编号关联),
	// AI 排队/积压不影响值班人员第一时间知悉。默认关闭(notifications.alert_on_detect)。
	if s.alertOnDetect {
		payload := fmt.Sprintf("[告警] 事件 %s (%s): %s —— 已检测到异常,AI 正在排队诊断",
			inc.ID, inc.Severity, inc.Title)
		if _, err := s.store.CreateNotification(inc.ID, "detection", "webhook", payload); err != nil {
			s.log("[incident] 事件 %s 检测通知写入失败: %v", inc.ID, err) // 不影响诊断主链路
		}
	}
	s.Wake()
	metrics.PlatformIncidentsTotal.WithLabelValues("queued").Inc()
	return inc.ID, false, nil
}
