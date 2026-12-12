package app

// EvidenceService(改进计划任务2):按来源类型分派快照采集。
// 本地文件 → CaptureSet;k8s:// 来源 → 已收集文本 CaptureBytes(禁止 os.Open k8s 字符串)。
// 快照先发布、后提交任务:模型尚未调用时证据已固定;提交失败产生的孤立快照由
// cleanup 立即回收,进程崩溃遗留的由启动扫描回收。

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"akira-reference/internal/evidence"
)

// EvidenceService 持有快照根目录(data/evidence)。
type EvidenceService struct {
	Root string
}

// k8sSourcePattern 识别 K8s 来源标识(k8s://<namespace>)。
var k8sSourcePattern = regexp.MustCompile(`^k8s://`)

// IsK8sSource 判断来源是否为 K8s 采集文本(而非宿主文件路径)。
func IsK8sSource(sourceID string) bool { return k8sSourcePattern.MatchString(sourceID) }

// CaptureForSource 发布快照。recent 是该来源最近收集的文本行(仅 K8s 来源使用);
// 返回的 cleanup 供"快照未被任务使用"时立即回收。
func (s *EvidenceService) CaptureForSource(sourceID string, recent []string, anchorLine ...int64) (*evidence.Set, func(), error) {
	cleanup := func() {}
	if IsK8sSource(sourceID) {
		text := strings.Join(recent, "\n")
		if strings.TrimSpace(text) == "" {
			return nil, cleanup, fmt.Errorf("k8s 来源缺少已收集文本,拒绝发布空快照: %s", sourceID)
		}
		set, err := evidence.CaptureBytes(sourceID, "collected.txt", []byte(text), s.Root)
		if err != nil {
			return nil, cleanup, fmt.Errorf("发布 K8s 证据快照失败: %w", err)
		}
		return set, func() { _ = os.RemoveAll(set.Root) }, nil
	}

	// 本地文件来源:sourceID 即文件路径
	set, err := evidence.CaptureSet(sourceID, s.Root)
	if err != nil {
		// A07:超过整文件上限时降级为有界窗口采集,围绕触发行号读取,
		// 不再直接拒绝大日志;窗口边界与原始位置写入清单 Source 供审计。
		anchor := int64(0)
		if len(anchorLine) > 0 {
			anchor = anchorLine[0]
		}
		set, err = evidence.CaptureWindow(sourceID, s.Root, evidence.MaxSnapshotBytes, anchor)
		if err != nil {
			return nil, cleanup, fmt.Errorf("发布文件证据快照失败(整文件与窗口均失败): %w", err)
		}
	}
	return set, func() { _ = os.RemoveAll(set.Root) }, nil
}

// Load 按快照 ID 恢复证据集(worker 领取后使用)。
func (s *EvidenceService) Load(snapshotID string) (*evidence.Set, error) {
	return evidence.LoadSet(s.Root, snapshotID)
}

// CleanupOrphans 回收孤立快照:未被任何任务引用且修改时间早于保留期的 evs-* 目录。
// 仍被任务或报告引用的快照不删除。
func (s *EvidenceService) CleanupOrphans(inUse map[string]bool, olderThan time.Duration) int {
	entries, err := os.ReadDir(s.Root)
	if err != nil {
		return 0 // 根目录尚不存在 = 没有孤立快照
	}
	removed := 0
	cutoff := time.Now().Add(-olderThan)
	for _, e := range entries {
		if !e.IsDir() || !strings.HasPrefix(e.Name(), "evs-") {
			continue
		}
		if inUse[e.Name()] {
			continue
		}
		info, err := e.Info()
		if err != nil || info.ModTime().After(cutoff) {
			continue
		}
		if err := os.RemoveAll(filepath.Join(s.Root, e.Name())); err == nil {
			removed++
		}
	}
	return removed
}
