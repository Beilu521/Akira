package evidence_test

// F01 验收:CaptureWindowAt 围绕触发行字节偏移取窗口,覆盖判定显式。

import (
	"fmt"
	"os"
	"strings"
	"testing"

	"akira-reference/internal/evidence"
)

func bigLogAt(t *testing.T, lines int) (string, int64) {
	t.Helper()
	path := t.TempDir() + "/big.log"
	var b strings.Builder
	for i := 1; i <= lines; i++ {
		if i == 5 {
			b.WriteString("2026-12-13 09:00:05 ERROR [app] pod web-1 OOMKilled\n")
		} else {
			fmt.Fprintf(&b, "2026-12-13 09:00:%02d INFO [api] ok line-%06d\n", i%60, i)
		}
	}
	if err := os.WriteFile(path, []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	// 第 5 行的字节偏移:前 4 行各约 44 字节
	return path, int64(strings.Index(b.String(), "OOMKilled"))
}

func TestCaptureWindowAtCoversAnchor(t *testing.T) {
	path, anchor := bigLogAt(t, 5000)
	set, err := evidence.CaptureWindowAt(path, t.TempDir(), 512, anchor)
	if err != nil {
		t.Fatal(err)
	}
	w, ok := evidence.WindowMeta(set.Items()[0].Source)
	if !ok || w.AnchorByte != anchor || w.Covered != "yes" || w.Direction != "both" {
		t.Fatalf("meta wrong: %s", set.Items()[0].Source)
	}
	data, _ := os.ReadFile(set.Root + "/" + set.Items()[0].RelativePath)
	if !strings.Contains(string(data), "OOMKilled") {
		t.Fatal("window must contain the anchored trigger line")
	}
}

func TestCaptureWindowAtAnchorInvalid(t *testing.T) {
	path, _ := bigLogAt(t, 200)
	// 轮转/截断后文件变短:锚点超出 size → covered=no + 尾部窗口,不假装覆盖
	st, _ := os.Stat(path)
	set, err := evidence.CaptureWindowAt(path, t.TempDir(), 512, st.Size()+1024)
	if err != nil {
		t.Fatal(err)
	}
	w, ok := evidence.WindowMeta(set.Items()[0].Source)
	if !ok || w.Covered != "no" || w.Direction != "tail" {
		t.Fatalf("invalid anchor must be marked uncovered: %s", set.Items()[0].Source)
	}
}

func TestCaptureWindowAtSmallFileExact(t *testing.T) {
	path, anchor := bigLogAt(t, 20)
	set, err := evidence.CaptureWindowAt(path, t.TempDir(), evidence.MaxSnapshotBytes, anchor)
	if err != nil {
		t.Fatal(err)
	}
	w, ok := evidence.WindowMeta(set.Items()[0].Source)
	if !ok || w.Direction != "exact" || w.Covered != "yes" {
		t.Fatalf("small file must be exact: %s", set.Items()[0].Source)
	}
	// 全量快照引用可校验
	id := set.Items()[0].EvidenceID
	ref, err := set.MakeRef(id, 5, 5)
	if err != nil || !strings.Contains(ref.Excerpt, "OOMKilled") {
		t.Fatalf("ref = %+v err=%v", ref, err)
	}
	if err := set.Verify(ref); err != nil {
		t.Fatal(err)
	}
}
