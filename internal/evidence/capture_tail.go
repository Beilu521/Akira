package evidence

// CaptureTail 受限尾部窗口采集(任务8):大日志不整读进内存,
// 只读文件末尾 maxBytes 字节并记录采集边界(原始偏移)。

import (
	"fmt"
	"os"
	"path/filepath"
)

// CaptureTail 采集源文件末尾 maxBytes 字节为快照;
// Item.Source 记录 "tail:offset=<起点>:size=<长度>",可追溯采集边界。
func CaptureTail(sourcePath, rootDir string, maxBytes int64) (*Set, error) {
	st, err := os.Stat(sourcePath)
	if err != nil {
		return nil, fmt.Errorf("打开证据源失败: %w", err)
	}
	size := st.Size()
	if maxBytes <= 0 {
		maxBytes = MaxSnapshotBytes
	}
	if maxBytes > MaxSnapshotBytes {
		maxBytes = MaxSnapshotBytes
	}
	offset := size - maxBytes
	if offset < 0 {
		offset = 0
	}
	f, err := os.Open(sourcePath)
	if err != nil {
		return nil, fmt.Errorf("打开证据源失败: %w", err)
	}
	defer f.Close()
	buf := make([]byte, size-offset)
	if _, err := f.ReadAt(buf, offset); err != nil && err.Error() != "EOF" {
		return nil, fmt.Errorf("读取尾部窗口失败: %w", err)
	}

	snapID, setDir, err := newSetDir(rootDir)
	if err != nil {
		return nil, err
	}
	relName := sanitizeName(filepath.Base(sourcePath))
	item := buildItemFromBytes(buf, relName, fmt.Sprintf("tail:offset=%d:size=%d", offset, len(buf)))
	set := &Set{ID: snapID, Root: setDir, items: []Item{item}}
	finalPath := filepath.Join(setDir, relName)
	if err := writeBoundedAtomic(buf, finalPath+".tmp", finalPath, MaxSnapshotBytes); err != nil {
		_ = removeDir(setDir)
		return nil, err
	}
	if err := set.publish(); err != nil {
		_ = removeDir(setDir)
		return nil, err
	}
	return set, nil
}
