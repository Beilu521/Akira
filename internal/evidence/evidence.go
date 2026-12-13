// Package evidence 是不可变证据快照服务:采集→哈希→原子发布清单→按 ID 解析→引用校验。
// 给模型的是相对路径与 evidence_id,不是宿主绝对路径(手册 §8.3/§8.5);
// 快照目录由本进程创建并拥有,防检查与打开之间的替换。
//
// 数据一致性约定(改进计划任务1):
//   - 行号统一为物理行:中间空行计入行号,末尾换行不产生虚构行;CRLF 规范化
//     只影响逐行展示,不改变保存字节与哈希。
//   - Verify 重算当前文件哈希,同时核对清单与引用 —— 两份元数据都过期也能发现。
//   - 复制阶段强制最多读 MaxSnapshotBytes+1 字节,越界中止并删除未发布目录;
//     不依赖采集前的一次 Stat(复制过程中源文件增长也绕不过去)。
package evidence

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"akira-reference/internal/metrics"
	"akira-reference/internal/model"
)

// MaxSnapshotBytes 单证据文件快照上限;超出拒绝采集(证据必须完整可验证)。
const MaxSnapshotBytes = 4 << 20

var idPattern = regexp.MustCompile(`^ev-[0-9a-f]{16}$`)

// Item 是清单中的一条证据:固定文件、哈希与行数;Source 仅用于程序审计,不给模型。
type Item struct {
	EvidenceID   string `json:"evidence_id"`
	RelativePath string `json:"relative_path"`
	SHA256       string `json:"sha256"`
	Bytes        int64  `json:"bytes"`
	Lines        int64  `json:"lines"`
	Source       string `json:"source,omitempty"`
}

// Set 是一次采集的不可变证据集:清单发布后只读。
type Set struct {
	ID    string
	Root  string // 快照集目录(<root>/<ID>)
	items []Item
}

// ManifestPath 清单文件位置。
func (s *Set) ManifestPath() string { return filepath.Join(s.Root, "manifest.json") }

// Items 返回清单副本。
func (s *Set) Items() []Item { return append([]Item(nil), s.items...) }

// CaptureSet 把源文件采集为不可变快照:有界复制(临时文件→原子改名)→哈希→原子发布清单。
func CaptureSet(sourcePath, rootDir string) (*Set, error) {
	src, err := os.Open(sourcePath)
	if err != nil {
		return nil, fmt.Errorf("打开证据源失败: %w", err)
	}
	defer src.Close()
	if st, err := src.Stat(); err == nil && st.Size() > MaxSnapshotBytes {
		return nil, fmt.Errorf("证据源过大: %d bytes (limit %d)", st.Size(), MaxSnapshotBytes)
	}

	snapID, setDir, err := newSetDir(rootDir)
	if err != nil {
		return nil, err
	}

	relName := sanitizeName(filepath.Base(sourcePath))
	finalPath := filepath.Join(setDir, relName)
	tmpPath := finalPath + ".tmp"
	if err := copyBounded(src, tmpPath, finalPath, MaxSnapshotBytes); err != nil {
		_ = os.RemoveAll(setDir)
		return nil, err
	}

	item, err := buildItemFromFile(finalPath, relName, "file:"+relName)
	if err != nil {
		_ = os.RemoveAll(setDir)
		return nil, err
	}
	set := &Set{ID: snapID, Root: setDir, items: []Item{item}}
	if err := set.publish(); err != nil {
		_ = os.RemoveAll(setDir)
		return nil, err
	}
	return set, nil
}

// LoadSet 从已发布清单恢复证据集(status/校验重启后使用);
// 空清单视为不完整发布,明确报错。
func LoadSet(rootDir, setID string) (*Set, error) {
	if !validSetID(setID) {
		return nil, fmt.Errorf("非法快照集 ID: %q", setID)
	}
	s := &Set{ID: setID, Root: filepath.Join(rootDir, setID)}
	b, err := os.ReadFile(s.ManifestPath())
	if err != nil {
		return nil, fmt.Errorf("读清单失败: %w", err)
	}
	if err := json.Unmarshal(b, &s.items); err != nil {
		return nil, fmt.Errorf("清单损坏: %w", err)
	}
	if len(s.items) == 0 {
		return nil, fmt.Errorf("清单为空(可能是不完整发布): %s", setID)
	}
	return s, nil
}

// Resolve 按 evidence_id 解析快照内的绝对路径;ID 不在清单中即拒绝(不自行创造文件名)。
func (s *Set) Resolve(evidenceID string) (string, Item, error) {
	for _, it := range s.items {
		if it.EvidenceID == evidenceID {
			p, err := SafeJoin(s.Root, it.RelativePath)
			if err != nil {
				return "", Item{}, err
			}
			return p, it, nil
		}
	}
	return "", Item{}, fmt.Errorf("未知证据 ID: %s", evidenceID)
}

// ResolveID 只返回路径的便捷形式(供 executor.EvidenceResolver 使用)。
func (s *Set) ResolveID(evidenceID string) (string, error) {
	p, _, err := s.Resolve(evidenceID)
	return p, err
}

// RelPath 返回快照内相对路径(正斜杠);Full 模式容器 /evidence/<rel> 映射依据。
// 仅接受程序清单中的 ID,拒绝模型指定的任意路径。
func (s *Set) RelPath(evidenceID string) (string, error) {
	for _, it := range s.items {
		if it.EvidenceID == evidenceID {
			return filepath.ToSlash(it.RelativePath), nil
		}
	}
	return "", fmt.Errorf("未知证据 ID: %s", evidenceID)
}

// LineCount 返回证据总行数(F02:tail_lines 记账依据;未知 ID 拒绝)。
func (s *Set) LineCount(evidenceID string) (int64, error) {
	for _, it := range s.items {
		if it.EvidenceID == evidenceID {
			return it.Lines, nil
		}
	}
	return 0, fmt.Errorf("未知证据 ID: %s", evidenceID)
}

// Verify 校验一条引用:属于本快照、清单哈希与当前文件实际哈希一致(改写可检测)、
// 范围有效、摘录与保存的真实范围匹配。
func (s *Set) Verify(ref model.EvidenceRef) error {
	if ref.SnapshotID != s.ID {
		return fmt.Errorf("引用不属于本快照: ref=%s set=%s", ref.SnapshotID, s.ID)
	}
	path, item, err := s.Resolve(ref.ID)
	if err != nil {
		return err
	}
	// 重新计算当前文件哈希:清单和引用都只是元数据,可能同时过期
	hash, lines, _, err := hashFile(path)
	if err != nil {
		return fmt.Errorf("读取快照失败: %w", err)
	}
	if hash != item.SHA256 {
		return fmt.Errorf("快照文件已被改写(实际哈希与清单不一致): %s", ref.ID)
	}
	if ref.SHA256 != item.SHA256 {
		return fmt.Errorf("引用哈希不一致: %s", ref.ID)
	}
	if ref.StartLine < 1 || ref.EndLine < ref.StartLine || ref.EndLine > lines {
		return fmt.Errorf("引用范围无效: %d-%d (文件共 %d 行)", ref.StartLine, ref.EndLine, lines)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("读取快照失败: %w", err)
	}
	disp := displayLines(raw)
	if int64(len(disp)) != lines {
		return fmt.Errorf("行数与哈希计量不一致: %s", ref.ID)
	}
	got := strings.Join(disp[ref.StartLine-1:ref.EndLine], "\n")
	if got != ref.Excerpt {
		return fmt.Errorf("摘录与快照不匹配: %s", ref.ID)
	}
	return nil
}

// MakeRef 从快照生成一条引用(程序构造,非模型)。
func (s *Set) MakeRef(evidenceID string, start, end int64) (model.EvidenceRef, error) {
	path, item, err := s.Resolve(evidenceID)
	if err != nil {
		return model.EvidenceRef{}, err
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return model.EvidenceRef{}, fmt.Errorf("读取快照失败: %w", err)
	}
	disp := displayLines(raw)
	if start < 1 || end < start || end > int64(len(disp)) {
		return model.EvidenceRef{}, fmt.Errorf("范围无效: %d-%d (文件共 %d 行)", start, end, len(disp))
	}
	if int64(len(disp)) != item.Lines {
		return model.EvidenceRef{}, fmt.Errorf("清单行数与文件不一致: %s", evidenceID)
	}
	return model.EvidenceRef{
		ID:           evidenceID,
		SnapshotID:   s.ID,
		RelativePath: item.RelativePath,
		StartLine:    start,
		EndLine:      end,
		SHA256:       item.SHA256,
		Excerpt:      strings.Join(disp[start-1:end], "\n"),
	}, nil
}

// SafeJoin 安全拼接:拒绝绝对路径/盘符/上级逃逸/设备路径/分隔符变体;
// 解析后必须仍位于 root 内(手册 §8.3)。
func SafeJoin(root, rel string) (string, error) {
	if rel == "" {
		return "", errors.New("空路径")
	}
	if filepath.IsAbs(rel) || strings.HasPrefix(rel, `/`) || strings.HasPrefix(rel, `\\`) {
		return "", fmt.Errorf("绝对路径被拒绝: %q", rel)
	}
	if len(rel) >= 2 && rel[1] == ':' { // Windows 盘符 C:
		return "", fmt.Errorf("盘符路径被拒绝: %q", rel)
	}
	if strings.Contains(rel, "..") {
		return "", fmt.Errorf("上级目录逃逸被拒绝: %q", rel)
	}
	if strings.ContainsAny(rel, `\/`) && strings.Contains(rel, ":") {
		return "", fmt.Errorf("非法设备/卷路径: %q", rel)
	}
	clean := filepath.Clean(rel)
	if filepath.IsAbs(clean) || strings.HasPrefix(clean, "..") {
		return "", fmt.Errorf("路径逃逸被拒绝: %q", rel)
	}
	joined := filepath.Join(root, clean)
	if !strings.HasPrefix(strings.ToLower(joined), strings.ToLower(root+string(filepath.Separator))) &&
		filepath.Clean(strings.ToLower(joined)) != filepath.Clean(strings.ToLower(root)) {
		return "", fmt.Errorf("解析后越界: %q -> %q", rel, joined)
	}
	return joined, nil
}

// ---------- 发布与内部工具 ----------

// publish 原子发布清单:临时文件→改名;发布前快照对 worker 不可见。
func (s *Set) publish() error {
	if len(s.items) == 0 {
		return errors.New("拒绝发布空清单")
	}
	b, err := json.MarshalIndent(s.items, "", "  ")
	if err != nil {
		return err
	}
	manifestTmp := s.ManifestPath() + ".tmp"
	if err := os.WriteFile(manifestTmp, b, 0o644); err != nil {
		return fmt.Errorf("写清单失败: %w", err)
	}
	if err := os.Rename(manifestTmp, s.ManifestPath()); err != nil {
		return fmt.Errorf("发布清单失败: %w", err)
	}
	return nil
}

func newSetDir(rootDir string) (string, string, error) {
	snapID, err := newSetID()
	if err != nil {
		return "", "", err
	}
	setDir := filepath.Join(rootDir, snapID)
	if err := os.MkdirAll(setDir, 0o755); err != nil {
		return "", "", fmt.Errorf("创建快照目录失败: %w", err)
	}
	return snapID, setDir, nil
}

// buildItemFromFile 从已落盘文件构建清单条目。
func buildItemFromFile(path, relName, source string) (Item, error) {
	hash, lines, size, err := hashFile(path)
	if err != nil {
		return Item{}, err
	}
	item := Item{
		EvidenceID:   "ev-" + hash[:16],
		RelativePath: relName,
		SHA256:       hash,
		Bytes:        size,
		Lines:        lines,
		Source:       source,
	}
	metrics.PlatformEvidenceSnapshotBytes.Add(float64(size))
	return item, nil
}

// copyBounded 有界复制:最多读 max+1 字节;超过 max 视为越界,中止并清理。
// 不依赖复制前的 Stat —— 复制过程中源文件增长也绕不过这个硬上限。
func copyBounded(src io.Reader, tmpPath, finalPath string, max int64) error {
	dst, err := os.OpenFile(tmpPath, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o644)
	if err != nil {
		return fmt.Errorf("创建快照临时文件失败: %w", err)
	}
	n, copyErr := io.Copy(dst, io.LimitReader(src, max+1))
	if copyErr == nil && n > max {
		copyErr = fmt.Errorf("证据源超过上限: >%d bytes", max)
	}
	if cerr := dst.Close(); cerr != nil && copyErr == nil {
		copyErr = cerr
	}
	if copyErr != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("采集证据失败: %w", copyErr)
	}
	if err := os.Rename(tmpPath, finalPath); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("原子发布快照失败: %w", err)
	}
	return nil
}

// hashFile 计算保存字节的 SHA256 与物理行数(中间空行计入,末尾换行不计)。
func hashFile(path string) (hash string, lines, size int64, err error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", 0, 0, err
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:]), physicalLines(b), int64(len(b)), nil
}

// physicalLines 物理行数:CRLF 先按字节级规范化为 LF 计数;
// 末尾换行不产生额外行;空文件 0 行;中间空行计入。
func physicalLines(b []byte) int64 {
	s := strings.ReplaceAll(string(b), "\r\n", "\n")
	s = strings.TrimSuffix(s, "\n")
	if s == "" {
		return 0
	}
	return int64(strings.Count(s, "\n") + 1)
}

// displayLines 逐行展示视图:与 physicalLines 同一计数口径;
// 返回的切片长度 == physicalLines(b)。
func displayLines(b []byte) []string {
	s := strings.ReplaceAll(string(b), "\r\n", "\n")
	s = strings.TrimSuffix(s, "\n")
	if s == "" {
		return nil
	}
	return strings.Split(s, "\n")
}

func newSetID() (string, error) {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("生成快照 ID 失败: %w", err)
	}
	return "evs-" + hex.EncodeToString(b[:]), nil
}

func validSetID(id string) bool {
	return regexp.MustCompile(`^evs-[0-9a-f]{16}$`).MatchString(id)
}

// sanitizeName 清理文件名:仅保留字母数字.-_;其余替换为 '_'。
func sanitizeName(name string) string {
	var b strings.Builder
	for _, r := range name {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9',
			r == '.', r == '-', r == '_':
			b.WriteRune(r)
		default:
			b.WriteRune('_')
		}
	}
	out := b.String()
	if out == "" || out == "." || out == ".." {
		out = "evidence.bin"
	}
	return out
}

// SortItems 稳定排序(ID 升序),清单输出可复现。
func SortItems(items []Item) {
	sort.Slice(items, func(i, j int) bool { return items[i].EvidenceID < items[j].EvidenceID })
}
