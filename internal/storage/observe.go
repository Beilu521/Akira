package storage

// 写延迟观测(迭代 B):关键写事务按操作名打直方图。
// D04 触发条件 1(写延迟 P95 > 100ms)由此获得自动监测基础;
// 标签为有限操作名,不含任务 ID 等高基数信息。

import (
	"time"

	"akira-reference/internal/metrics"
)

func observeWrite(op string, start time.Time) {
	metrics.StorageWriteDuration.WithLabelValues(op).Observe(time.Since(start).Seconds())
}
