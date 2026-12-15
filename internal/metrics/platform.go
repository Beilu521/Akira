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

	// B07:以下指标标签均为有限枚举,高基数 ID 留在受控日志,不进指标。

	// PlatformToolCallsTotal 白名单取证工具调用次数(按模式)
	PlatformToolCallsTotal = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "akira_platform_tool_calls_total",
		Help: "白名单取证工具调用次数",
	}, []string{"mode"})

	// PlatformRetriesTotal 调度重试次数(按错误类别:runner/llm/other,有限标签)
	PlatformRetriesTotal = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "akira_platform_retries_total",
		Help: "调度重试次数(按有限错误类别)",
	}, []string{"kind"})

	// PlatformNotificationsTotal 通知终态计数(按 status 有限枚举)
	PlatformNotificationsTotal = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "akira_platform_notifications_total",
		Help: "通知终态计数(pending/sent/failed/suppressed)",
	}, []string{"status"})

	// PlatformSnapshotReclaimBytes 快照回收释放字节数
	PlatformSnapshotReclaimBytes = promauto.NewCounter(prometheus.CounterOpts{
		Name: "akira_platform_snapshot_reclaim_bytes_total",
		Help: "快照回收释放的字节数",
	})

	// PlatformContainerCleanupTotal 容器清理结果(按有限类别:ok/failed/skipped)
	PlatformContainerCleanupTotal = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "akira_platform_container_cleanup_total",
		Help: "容器清理结果计数",
	}, []string{"result"})

	// PlatformQueueDepth 当前排队中的诊断任务数(sweep 周期打点)
	PlatformQueueDepth = promauto.NewGauge(prometheus.GaugeOpts{
		Name: "akira_platform_queue_depth",
		Help: "当前排队/待重试的诊断任务数",
	})
	// PlatformOldestJobWaitSeconds 最老待处理任务的等待时长(sweep 周期打点)
	PlatformOldestJobWaitSeconds = promauto.NewGauge(prometheus.GaugeOpts{
		Name: "akira_platform_oldest_job_wait_seconds",
		Help: "最早未领取任务已等待的秒数;持续增长 = 诊断积压",
	})
	// PlatformNotifyDeliverySeconds 通知投递延迟(通知创建→成功发出;histogram,分位数用 PromQL 算)
	PlatformNotifyDeliverySeconds = promauto.NewHistogram(prometheus.HistogramOpts{
		Name:    "akira_platform_notify_delivery_seconds",
		Help:    "从通知创建到成功投递的延迟",
		Buckets: []float64{0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30, 60},
	})
	// 处理速率不加新指标:PlatformIncidentsTotal 已是 counter,PromQL rate() 即吞吐
	// StorageWriteDuration 存储关键写事务耗时(按操作名,迭代 B):
	// D04 触发条件 1(写延迟 P95 > 100ms)的自动监测基础;标签为有限操作名。
	StorageWriteDuration = promauto.NewHistogramVec(prometheus.HistogramOpts{
		Name:    "akira_storage_write_seconds",
		Help:    "SQLite 关键写事务耗时(提交完成口径)",
		Buckets: []float64{0.0005, 0.001, 0.0025, 0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 1},
	}, []string{"op"})
)
