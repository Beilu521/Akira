package evidence

// 任务8:受限尾部窗口采集与模型输入脱敏(脱敏在 app/redact_test.go)。

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCaptureTailWindow(t *testing.T) {
	root := t.TempDir()
	src := filepath.Join(t.TempDir(), "big.log")
	var b strings.Builder
	for i := 0; i < 1000; i++ {
		b.WriteString("line-")
		b.WriteString(strings.Repeat("x", 100))
		b.WriteString("\n")
	}
	if err := os.WriteFile(src, []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	full, _ := os.ReadFile(src)

	set, err := CaptureTail(src, root, 4096)
	if err != nil {
		t.Fatal(err)
	}
	item := set.Items()[0]
	if item.Bytes != 4096 {
		t.Fatalf("tail bytes = %d, want 4096", item.Bytes)
	}
	if !strings.HasPrefix(item.Source, "tail:offset=") {
		t.Fatalf("source boundary missing: %s", item.Source)
	}
	// 内容确实是文件末尾 4096 字节
	if got := tailOf(full, 4096); got != mustRead(t, set, item) {
		t.Fatal("tail content mismatch")
	}
	// 引用校验链路照常工作
	ref, err := set.MakeRef(item.EvidenceID, 1, 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := set.Verify(ref); err != nil {
		t.Fatal(err)
	}
}

func tailOf(b []byte, n int64) string {
	if int64(len(b)) <= n {
		return string(b)
	}
	return string(b[int64(len(b))-n:])
}

func mustRead(t *testing.T, set *Set, item Item) string {
	t.Helper()
	p, err := SafeJoin(set.Root, item.RelativePath)
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestCaptureTailSmallFile(t *testing.T) {
	root := t.TempDir()
	src := filepath.Join(t.TempDir(), "tiny.log")
	if err := os.WriteFile(src, []byte("short\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	set, err := CaptureTail(src, root, 4096)
	if err != nil {
		t.Fatal(err)
	}
	if set.Items()[0].Bytes != 6 {
		t.Fatalf("small file bytes = %d", set.Items()[0].Bytes)
	}
	if !strings.Contains(set.Items()[0].Source, "offset=0") {
		t.Fatalf("small file source = %s", set.Items()[0].Source)
	}
}
