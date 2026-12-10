// Package evidence 是不可变证据快照服务:采集→哈希→原子发布清单→按 ID 解析→引用校验。
// 给模型的是相对路径与 evidence_id,不是宿主绝对路径(手册 §8.3/§8.5);
// 快照目录由本进程创建并拥有,防检查与打开之间的替换。
package evidence

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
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

// Item 是清单中的一条证据:固定文件、哈希与行数。
type Item struct {
	EvidenceID   string `json:"evidence_id"`
	RelativePath string `json:"relative_path"`
	SHA256       string `json:"sha256"`
	Bytes        int64  `json:"bytes"`
	Lines        int64  `json:"lines"`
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

// CaptureSet 把源文件采集为不可变快照:复制(临时文件→原子改名)→哈希→原子发布清单。
func CaptureSet(sourcePath, rootDir string) (*Set, error) {
	src, err := os.Open(sourcePath)
	if err != nil {
		return nil, fmt.Errorf("打开证据源失败: %w", err)
	}
	defer src.Close()
	st, err := src.Stat()
	if err != nil {
		return nil, fmt.Errorf("证据源状态失败: %w", err)
	}
	if st.Size() > MaxSnapshotBytes {
		return nil, fmt.Errorf("证据源过大: %d bytes (limit %d)", st.Size(), MaxSnapshotBytes)
	}

	snapID, err := newSetID()
	if err != nil {
		return nil, err
	}
	setDir := filepath.Join(rootDir, snapID)
	if err := os.MkdirAll(setDir, 0o755); err != nil {
		return nil, fmt.Errorf("创建快照目录失败: %w", err)
	}

	relName := sanitizeName(filepath.Base(sourcePath))
	finalPath := filepath.Join(setDir, relName)
	tmpPath := finalPath + ".tmp"
	if err := copyFileAtomic(src, tmpPath, finalPath); err != nil {
		_ = os.RemoveAll(setDir)
		return nil, err
	}

	hash, lines, size, err := hashFile(finalPath)
	if err != nil {
		_ = os.RemoveAll(setDir)
		return nil, err
	}
	item := Item{
		EvidenceID:   "ev-" + hash[:16],
		RelativePath: relName,
		SHA256:       hash,
		Bytes:        size,
		Lines:        lines,
	}
	metrics.PlatformEvidenceSnapshotBytes.Add(float64(size))

	set := &Set{ID: snapID, Root: setDir, items: []Item{item}}
	// 原子发布清单:先写临时文件,校验完成后改名 —— 临时快照不会被 worker 读取
	manifestTmp := set.ManifestPath() + ".tmp"
	b, err := json.MarshalIndent(set.items, "", "  ")
	if err != nil {
		_ = os.RemoveAll(setDir)
		return nil, err
	}
	if err := os.WriteFile(manifestTmp, b, 0o644); err != nil {
		_ = os.RemoveAll(setDir)
		return nil, fmt.Errorf("写清单失败: %w", err)
	}
	if err := os.Rename(manifestTmp, set.ManifestPath()); err != nil {
		_ = os.RemoveAll(setDir)
		return nil, fmt.Errorf("发布清单失败: %w", err)
	}
	return set, nil
}

// LoadSet 从已发布清单恢复证据集(status/校验重启后使用)。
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

// Verify 校验一条引用:属于本快照、哈希一致、范围有效、摘录与保存的真实范围匹配。
func (s *Set) Verify(ref model.EvidenceRef) error {
	if ref.SnapshotID != s.ID {
		return fmt.Errorf("引用不属于本快照: ref=%s set=%s", ref.SnapshotID, s.ID)
	}
	path, item, err := s.Resolve(ref.ID)
	if err != nil {
		return err
	}
	if ref.SHA256 != item.SHA256 {
		return fmt.Errorf("引用哈希不一致: %s", ref.ID)
	}
	if ref.StartLine < 1 || ref.EndLine < ref.StartLine || ref.EndLine > item.Lines {
		return fmt.Errorf("引用范围无效: %d-%d (文件共 %d 行)", ref.StartLine, ref.EndLine, item.Lines)
	}
	lines, err := readLines(path)
	if err != nil {
		return err
	}
	got := strings.Join(lines[ref.StartLine-1:ref.EndLine], "\n")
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
	lines, err := readLines(path)
	if err != nil {
		return model.EvidenceRef{}, err
	}
	if start < 1 || end < start || end > item.Lines {
		return model.EvidenceRef{}, fmt.Errorf("范围无效: %d-%d", start, end)
	}
	return model.EvidenceRef{
		ID:           evidenceID,
		SnapshotID:   s.ID,
		RelativePath: item.RelativePath,
		StartLine:    start,
		EndLine:      end,
		SHA256:       item.SHA256,
		Excerpt:      strings.Join(lines[start-1:end], "\n"),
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

// ---------- 内部工具 ----------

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

func copyFileAtomic(src *os.File, tmpPath, finalPath string) error {
	dst, err := os.OpenFile(tmpPath, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o644)
	if err != nil {
		return fmt.Errorf("创建快照临时文件失败: %w", err)
	}
	if _, err := dst.ReadFrom(src); err != nil {
		dst.Close()
		_ = os.Remove(tmpPath)
		return fmt.Errorf("复制证据失败: %w", err)
	}
	if err := dst.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	if err := os.Rename(tmpPath, finalPath); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("原子发布快照失败: %w", err)
	}
	return nil
}

func hashFile(path string) (hash string, lines, size int64, err error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", 0, 0, err
	}
	sum := sha256.Sum256(b)
	n := int64(0)
	for _, line := range strings.Split(string(b), "\n") {
		if line != "" {
			n++
		}
	}
	lines = n
	size = int64(len(b))
	return hex.EncodeToString(sum[:]), lines, size, nil
}

// readLines 按行读快照文件(去 \r;结尾空行不计)。
func readLines(path string) ([]string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	s := strings.ReplaceAll(string(b), "\r\n", "\n")
	s = strings.TrimSuffix(s, "\n")
	if s == "" {
		return nil, nil
	}
	return strings.Split(s, "\n"), nil
}

// SortItems 稳定排序(ID 升序),清单输出可复现。
func SortItems(items []Item) {
	sort.Slice(items, func(i, j int) bool { return items[i].EvidenceID < items[j].EvidenceID })
}
