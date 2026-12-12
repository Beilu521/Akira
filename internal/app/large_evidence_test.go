package app_test

// A07:平台入口的大日志有界采集 —— 超整文件上限时自动降级为窗口,不再拒绝。

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"akira-reference/internal/app"
	"akira-reference/internal/evidence"
)

func TestCaptureForSourceLargeFileFallsBackToWindow(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "huge.log")
	var b strings.Builder
	for i := 1; i <= 100000; i++ {
		fmt.Fprintf(&b, "2026-12-08 09:00:00 ERROR [disk] no space left on device pad-%06d\n", i)
	}
	if err := os.WriteFile(path, []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	svc := &app.EvidenceService{Root: filepath.Join(root, "snapshots")}
	// 锚点在第 90000 行:大文件应降级为围绕该行的有界窗口,而不是报"过大"
	set, cleanup, err := svc.CaptureForSource(path, nil, 90000)
	if err != nil {
		t.Fatalf("large file must fall back to window: %v", err)
	}
	defer cleanup()
	item := set.Items()[0]
	if item.Bytes > evidence.MaxSnapshotBytes {
		t.Fatalf("snapshot not bounded: %d", item.Bytes)
	}
	_, anchor, dir, ok := evidence.ItemSourceMeta(item.Source)
	if !ok || anchor != 90000 || dir != "both" {
		t.Fatalf("window meta wrong: %s", item.Source)
	}
	// 窗口围绕锚点:包含 90000 行附近,不含文件首行
	data, _ := os.ReadFile(filepath.Join(set.Root, item.RelativePath))
	text := string(data)
	if !strings.Contains(text, "pad-090000") {
		t.Fatal("anchor line missing from captured window")
	}
	if strings.Contains(text, "pad-000001") {
		t.Fatal("file head leaked into window")
	}
}
