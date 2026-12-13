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
	"sort"
	"strings"
	"time"

	"akira-reference/internal/evidence"
	"akira-reference/internal/metrics"
	"akira-reference/internal/storage"
)

// EvidenceService 持有快照根目录(data/evidence)。
type EvidenceService struct {
	Root string
}

// k8sSourcePattern 识别 K8s 来源标识(k8s://<namespace>)。
var k8sSourcePattern = regexp.MustCompile(`^k8s://`)

// IsK8sSource 判断来源是否为 K8s 采集文本(而非宿主文件路径)。
func IsK8sSource(sourceID string) bool { return k8sSourcePattern.MatchString(sourceID) }

// CaptureForSourceAt 与 CaptureForSource 相同,但本地文件用触发行字节偏移
// 作为窗口锚点(F01);k8s 来源忽略偏移走文本快照。
// 锚点失效(轮转/截断)时快照仍会发布但 covered=no,由诊断侧按计划走证据缺失/复核。
func (s *EvidenceService) CaptureForSourceAt(sourceID string, recent []string, byteOffset int64) (*evidence.Set, func(), error) {
	if IsK8sSource(sourceID) {
		return s.CaptureForSource(sourceID, recent)
	}
	set, err := evidence.CaptureWindowAt(sourceID, s.Root, evidence.MaxSnapshotBytes, byteOffset)
	if err != nil {
		return nil, func() {}, fmt.Errorf("发布文件证据快照失败(字节窗口): %w", err)
	}
	return set, func() { _ = os.RemoveAll(set.Root) }, nil
}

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

// OrphanInfo 描述一个可回收快照(B04):先预览再删除,失败原因可追溯。
type OrphanInfo struct {
	ID      string
	Bytes   int64
	ModTime time.Time
}

// PreviewOrphans 只列出"未被任务引用且早于保留期"的快照,不删除。
func (s *EvidenceService) PreviewOrphans(inUse map[string]bool, olderThan time.Duration) []OrphanInfo {
	entries, err := os.ReadDir(s.Root)
	if err != nil {
		return nil // 根目录尚不存在 = 没有孤立快照
	}
	cutoff := time.Now().Add(-olderThan)
	var out []OrphanInfo
	for _, e := range entries {
		if !e.IsDir() || !strings.HasPrefix(e.Name(), "evs-") || inUse[e.Name()] {
			continue
		}
		info, err := e.Info()
		if err != nil || info.ModTime().After(cutoff) {
			continue
		}
		out = append(out, OrphanInfo{ID: e.Name(), Bytes: dirSize(filepath.Join(s.Root, e.Name())), ModTime: info.ModTime()})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ModTime.Before(out[j].ModTime) }) // 最旧优先
	return out
}

// ReclaimOrphans 按预览列表删除并返回每个快照的删除结果(错误不静默丢失)。
func (s *EvidenceService) ReclaimOrphans(list []OrphanInfo) (removed int, freed int64, errs []string) {
	for _, o := range list {
		if err := os.RemoveAll(filepath.Join(s.Root, o.ID)); err != nil {
			errs = append(errs, fmt.Sprintf("%s: %v", o.ID, err))
			continue
		}
		removed++
		freed += o.Bytes
	}
	if freed > 0 {
		metrics.PlatformSnapshotReclaimBytes.Add(float64(freed))
	}
	return removed, freed, errs
}

// ReclaimToQuota 按容量高水位回收:总量超过 maxBytes 时,从最旧的可回收快照开始删,
// 直到降到水位内或没有可回收项。返回删除数/释放字节/失败原因。
func (s *EvidenceService) ReclaimToQuota(inUse map[string]bool, maxBytes int64) (int, int64, []string) {
	list := s.PreviewOrphans(inUse, 0) // 配额回收不受保留期限制,但受 inUse 保护
	if len(list) == 0 {
		return 0, 0, nil
	}
	total := int64(0)
	if entries, err := os.ReadDir(s.Root); err == nil {
		for _, e := range entries {
			if e.IsDir() && strings.HasPrefix(e.Name(), "evs-") {
				total += dirSize(filepath.Join(s.Root, e.Name()))
			}
		}
	}
	if total <= maxBytes {
		return 0, 0, nil
	}
	var plan []OrphanInfo
	for _, o := range list {
		if total <= maxBytes {
			break
		}
		plan = append(plan, o)
		total -= o.Bytes
	}
	return s.ReclaimOrphans(plan)
}

// CleanupOrphans 保留兼容入口:预览保留期快照后删除,返回成功删除数。
func (s *EvidenceService) CleanupOrphans(inUse map[string]bool, olderThan time.Duration) int {
	removed, _, _ := s.ReclaimOrphans(s.PreviewOrphans(inUse, olderThan))
	return removed
}

// BackupWorkspace 备份一个实例的数据目录到目标目录(B09):
// 数据库用 VACUUM INTO 生成一致副本,证据目录整体复制;目标已存在则拒绝覆盖。
func BackupWorkspace(dataDir, destDir string) error {
	if _, err := os.Stat(destDir); err == nil {
		return fmt.Errorf("备份目标已存在,拒绝覆盖: %s", destDir)
	}
	if err := os.MkdirAll(destDir, 0o755); err != nil {
		return fmt.Errorf("创建备份目录失败: %w", err)
	}
	srcDB := filepath.Join(dataDir, "akira.db")
	if lock, err := ReadInstanceLock(dataDir); err == nil && lock.DbPath != "" {
		srcDB = lock.DbPath
	}
	if err := storage.BackupPlatform(srcDB, filepath.Join(destDir, "akira.db")); err != nil {
		return err
	}
	srcEvidence := filepath.Join(dataDir, "evidence")
	if st, err := os.Stat(srcEvidence); err == nil && st.IsDir() {
		if err := copyTree(srcEvidence, filepath.Join(destDir, "evidence")); err != nil {
			return fmt.Errorf("备份证据目录失败: %w", err)
		}
	}
	return nil
}

// copyTree 递归复制目录(仅常规文件,保持相对路径)。
func copyTree(src, dst string) error {
	return filepath.Walk(src, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if info.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(target, data, info.Mode())
	})
}

// dirSize 递归统计目录字节数(回收规划用;读失败忽略该项)。
func dirSize(path string) int64 {
	var total int64
	filepath.Walk(path, func(_ string, info os.FileInfo, err error) error {
		if err == nil && !info.IsDir() {
			total += info.Size()
		}
		return nil
	})
	return total
}
