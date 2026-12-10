package metrics

// 平台链路指标(阶段6):Incident 状态流转、诊断耗时、LLM 调用、证据快照体积。
// 与旧链路指标并存;Lite 模式不启动 HTTP,指标在进程内存累积,
// serve/full+server.enabled 时经 /metrics 暴露。

import (
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

var (
	// PlatformIncidentsTotal 平台事件总数(按状态流转打点)
	PlatformIncidentsTotal = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "akira_platform_incidents_total",
		Help: "平台事件总数(按状态: queued/succeeded/failed/needs_review/canceled)",
	}, []string{"status"})

	// PlatformDiagnosisDuration 单次诊断耗时分布(按诊断模式与结果分维度)
	PlatformDiagnosisDuration = promauto.NewHistogramVec(prometheus.HistogramOpts{
		Name:    "akira_platform_diagnosis_duration_seconds",
		Help:    "单次诊断耗时分布(react/workflow/plan)",
		Buckets: []float64{0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30, 120},
	}, []string{"mode", "result"})

	// PlatformLLMCallsTotal 诊断期间的 LLM 调用总次数(按诊断模式分维度)
	PlatformLLMCallsTotal = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "akira_platform_llm_calls_total",
		Help: "诊断期间的 LLM 调用总次数",
	}, []string{"mode"})

	// PlatformEvidenceSnapshotBytes 采集的证据快照累计字节数
	PlatformEvidenceSnapshotBytes = promauto.NewCounter(prometheus.CounterOpts{
		Name: "akira_platform_evidence_snapshot_bytes_total",
		Help: "采集的证据快照累计字节数",
	})
)
