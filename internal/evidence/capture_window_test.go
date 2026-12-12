package evidence_test

// A07:大日志有界窗口采集 —— 不整读内存,记录偏移/锚点/截断方向。

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"akira-reference/internal/evidence"
)

func bigLog(t *testing.T, lines int, crlf bool) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "big.log")
	var b strings.Builder
	nl := "\n"
	if crlf {
		nl = "\r\n"
	}
	for i := 1; i <= lines; i++ {
		fmt.Fprintf(&b, "line-%06d ERROR no space left on device pad pad pad%s", i, nl)
	}
	if err := os.WriteFile(path, []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestCaptureWindowAroundAnchor(t *testing.T) {
	// 每行约 52 字节,窗 512 字节;锚点在第 2000 行 → 快照不含第 1 行
	path := bigLog(t, 5000, false)
	const window = 512
	set, err := evidence.CaptureWindow(path, t.TempDir(), window, 2000)
	if err != nil {
		t.Fatal(err)
	}
	item := set.Items()[0]
	if item.Bytes > window {
		t.Fatalf("window exceeded: %d > %d", item.Bytes, window)
	}
	offset, anchor, dir, ok := evidence.ItemSourceMeta(item.Source)
	if !ok || anchor != 2000 || offset <= 0 || dir != "both" {
		t.Fatalf("bad window meta: %s", item.Source)
	}
	data, _ := os.ReadFile(filepath.Join(set.Root, item.RelativePath))
	text := string(data)
	if strings.Contains(text, "line-000001 ") {
		t.Fatal("early line leaked into window around late anchor")
	}
	if !strings.Contains(text, "line-002000 ") {
		t.Fatal("anchor line missing from window")
	}
}

func TestCaptureWindowTailWhenNoAnchor(t *testing.T) {
	path := bigLog(t, 5000, false)
	set, err := evidence.CaptureWindow(path, t.TempDir(), 512, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, anchor, dir, ok := evidence.ItemSourceMeta(set.Items()[0].Source)
	if !ok || anchor != 0 || dir != "tail" {
		t.Fatalf("bad tail meta: %s", set.Items()[0].Source)
	}
	data, _ := os.ReadFile(filepath.Join(set.Root, set.Items()[0].RelativePath))
	if strings.Contains(string(data), "line-000001 ") {
		t.Fatal("tail window must not contain file head")
	}
}

func TestCaptureWindowCRLFAndExact(t *testing.T) {
	path := bigLog(t, 20, true)
	// 窗口大于文件 → 全量,dir=exact
	set, err := evidence.CaptureWindow(path, t.TempDir(), evidence.MaxSnapshotBytes, 5)
	if err != nil {
		t.Fatal(err)
	}
	_, _, dir, ok := evidence.ItemSourceMeta(set.Items()[0].Source)
	if !ok || dir != "exact" {
		t.Fatalf("small file should be exact: %s", set.Items()[0].Source)
	}
	// Verify 使用规范化行号,CRLF 不破坏引用
	id := set.Items()[0].EvidenceID
	ref, err := set.MakeRef(id, 5, 5)
	if err != nil || !strings.Contains(ref.Excerpt, "line-000005") {
		t.Fatalf("CRLF ref failed: %+v err=%v", ref, err)
	}
	if err := set.Verify(ref); err != nil {
		t.Fatalf("CRLF verify failed: %v", err)
	}
}

func TestItemSourceMetaRejectsNonWindow(t *testing.T) {
	if _, _, _, ok := evidence.ItemSourceMeta("file:app.log"); ok {
		t.Fatal("non-window source must not parse as window")
	}
}
