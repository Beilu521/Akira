package evidence

// CaptureTail 受限尾部窗口采集(任务8):大日志不整读进内存,
// 只读文件末尾 maxBytes 字节并记录采集边界(原始偏移)。

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"strings"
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

// CaptureWindow 围绕触发行号取有界字节窗口(A07):大日志不整读进内存,
// 只保存锚点前后共 windowBytes 字节,并记录原始偏移/截断方向/锚点行号。
// anchorLine<=0 时退化为文件尾部窗口(等同 CaptureTail)。
// 清单 Source 形如 "window:offset=<起点>:anchor=<行>:dir=<head|tail|both|exact>"。
func CaptureWindow(sourcePath, rootDir string, windowBytes int64, anchorLine int64) (*Set, error) {
	st, err := os.Stat(sourcePath)
	if err != nil {
		return nil, fmt.Errorf("打开证据源失败: %w", err)
	}
	size := st.Size()
	if windowBytes <= 0 || windowBytes > MaxSnapshotBytes {
		windowBytes = MaxSnapshotBytes
	}
	anchorOffset, anchorOK := lineByteOffset(sourcePath, anchorLine)
	offset, direction := int64(0), "head"
	if anchorOK && windowBytes < size {
		// 锚点尽量居中:前半在锚点之前,后半从锚点开始
		before := windowBytes / 2
		offset = anchorOffset - before
		if offset < 0 {
			offset = 0
		}
		if anchorOffset+windowBytes-offset > size {
			offset = size - windowBytes
			if offset < 0 {
				offset = 0
			}
		}
		direction = "both"
	} else if windowBytes < size {
		offset = size - windowBytes // 无锚点:尾部窗口
		direction = "tail"
	} else {
		direction = "exact"
	}
	length := size - offset
	if length > windowBytes {
		length = windowBytes
	}

	f, err := os.Open(sourcePath)
	if err != nil {
		return nil, fmt.Errorf("打开证据源失败: %w", err)
	}
	defer f.Close()
	buf := make([]byte, length)
	if length > 0 {
		if _, err := f.ReadAt(buf, offset); err != nil && err.Error() != "EOF" {
			return nil, fmt.Errorf("读取窗口失败: %w", err)
		}
	}

	snapID, setDir, err := newSetDir(rootDir)
	if err != nil {
		return nil, err
	}
	relName := sanitizeName(filepath.Base(sourcePath))
	source := fmt.Sprintf("window:offset=%d:anchor=%d:dir=%s", offset, anchorLine, direction)
	item := buildItemFromBytes(buf, relName, source)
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

// lineByteOffset 返回第 line 行的起始字节偏移(1 基);行号不存在返回 false。
func lineByteOffset(path string, line int64) (int64, bool) {
	if line < 1 {
		return 0, false
	}
	f, err := os.Open(path)
	if err != nil {
		return 0, false
	}
	defer f.Close()
	br := bufio.NewReader(f)
	var offset int64
	for i := int64(1); ; i++ {
		text, err := br.ReadString('\n')
		if i == line {
			return offset, true
		}
		offset += int64(len(text))
		if err != nil {
			return 0, false
		}
	}
}

// ItemSourceMeta 解析窗口来源标记,供审计与展示(A07);非窗口来源返回 ok=false。
func ItemSourceMeta(source string) (offset, anchor int64, direction string, ok bool) {
	if !strings.HasPrefix(source, "window:") {
		return 0, 0, "", false
	}
	for _, part := range strings.Split(strings.TrimPrefix(source, "window:"), ":") {
		switch {
		case strings.HasPrefix(part, "offset="):
			fmt.Sscanf(part, "offset=%d", &offset)
		case strings.HasPrefix(part, "anchor="):
			fmt.Sscanf(part, "anchor=%d", &anchor)
		case strings.HasPrefix(part, "dir="):
			direction = strings.TrimPrefix(part, "dir=")
		}
	}
	return offset, anchor, direction, true
}
