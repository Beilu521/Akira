package evidence

// CaptureBytes 把已经采集的文本(K8s 事件、Pod 状态等,不来自宿主文件路径)
// 发布为与 CaptureSet 同一种快照:同一清单格式、同一校验入口。
// sourceID 只用于程序审计(如 "k8s://prod"),模型不获得宿主绝对路径。

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"

	"akira-reference/internal/metrics"
)

// CaptureBytes 将内存中的文本发布为不可变快照集。
func CaptureBytes(sourceID, name string, data []byte, rootDir string) (*Set, error) {
	if int64(len(data)) > MaxSnapshotBytes {
		return nil, fmt.Errorf("证据数据过大: %d bytes (limit %d)", len(data), MaxSnapshotBytes)
	}
	snapID, setDir, err := newSetDir(rootDir)
	if err != nil {
		return nil, err
	}

	relName := sanitizeName(name)
	item := buildItemFromBytes(data, relName, sourceID)
	set := &Set{ID: snapID, Root: setDir, items: []Item{item}}

	finalPath, err := SafeJoin(setDir, relName)
	if err != nil {
		_ = removeDir(setDir)
		return nil, err
	}
	tmpPath := finalPath + ".tmp"
	if err := writeBoundedAtomic(data, tmpPath, finalPath, MaxSnapshotBytes); err != nil {
		_ = removeDir(setDir)
		return nil, err
	}
	if err := set.publish(); err != nil {
		_ = removeDir(setDir)
		return nil, err
	}
	return set, nil
}

// buildItemFromBytes 直接从内存数据构建清单条目(不回读文件)。
func buildItemFromBytes(data []byte, relName, source string) Item {
	item := Item{
		EvidenceID:   "ev-" + sha256Hex(data)[:16],
		RelativePath: relName,
		SHA256:       sha256Hex(data),
		Bytes:        int64(len(data)),
		Lines:        physicalLines(data),
		Source:       source,
	}
	metrics.PlatformEvidenceSnapshotBytes.Add(float64(len(data)))
	return item
}

// writeBoundedAtomic 有界原子写:与 copyBounded 同样的上限与中止语义。
func writeBoundedAtomic(data []byte, tmpPath, finalPath string, max int64) error {
	if int64(len(data)) > max {
		return fmt.Errorf("证据数据超过上限: %d > %d bytes", len(data), max)
	}
	return copyBounded(bytesReader(data), tmpPath, finalPath, max)
}

func removeDir(dir string) error { return os.RemoveAll(dir) }

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func bytesReader(b []byte) *bytes.Reader { return bytes.NewReader(b) }
