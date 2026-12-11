package evidence

// 任务1 回归:物理行号一致性、Verify 重算哈希、有界复制、CaptureBytes、错误路径。

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"akira-reference/internal/model"
)

// 计划给定的空行回归用例:中间空行计入行号,末尾换行不虚构行。
func TestCaptureSetBlankLineRange(t *testing.T) {
	root := t.TempDir()
	src := filepath.Join(root, "input.log")
	if err := os.WriteFile(src, []byte("first\n\nthird\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	set, err := CaptureSet(src, filepath.Join(root, "snapshots"))
	if err != nil {
		t.Fatal(err)
	}
	item := set.Items()[0]
	if item.Lines != 3 {
		t.Fatalf("lines=%d, want 3", item.Lines)
	}
	ref, err := set.MakeRef(item.EvidenceID, 3, 3)
	if err != nil {
		t.Fatal(err)
	}
	if ref.Excerpt != "third" {
		t.Fatalf("excerpt=%q", ref.Excerpt)
	}
	if err := set.Verify(ref); err != nil {
		t.Fatal(err)
	}
	// 中间空行也是合法引用范围
	ref2, err := set.MakeRef(item.EvidenceID, 2, 2)
	if err != nil || ref2.Excerpt != "" {
		t.Fatalf("blank line ref: %v %q", err, ref2.Excerpt)
	}
}

// 发布后改写文件,Verify 必须失败 —— 清单与引用同时过期也能检测。
func TestVerifyDetectsFileTampering(t *testing.T) {
	set, _ := captureTestSet(t, evidenceLog)
	id := set.Items()[0].EvidenceID
	ref, err := set.MakeRef(id, 1, 1)
	if err != nil {
		t.Fatal(err)
	}
	path, _, err := set.Resolve(id)
	if err != nil {
		t.Fatal(err)
	}
	// 原文追加内容(同一引用范围仍"存在",但字节已变)
	if err := os.WriteFile(path, []byte(evidenceLog+"injected line\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	err = set.Verify(ref)
	if err == nil || !strings.Contains(err.Error(), "已被改写") {
		t.Fatalf("tampered file must fail verify, got %v", err)
	}
}

// 恰好上限可采集、上限加一拒绝。
func TestCaptureBoundaryBytes(t *testing.T) {
	root := t.TempDir()
	exact := filepath.Join(t.TempDir(), "exact.log")
	if err := os.WriteFile(exact, []byte(strings.Repeat("a", MaxSnapshotBytes)), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := CaptureSet(exact, root); err != nil {
		t.Fatalf("exact-limit capture must pass: %v", err)
	}
	over := filepath.Join(t.TempDir(), "over.log")
	if err := os.WriteFile(over, []byte(strings.Repeat("a", MaxSnapshotBytes+1)), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := CaptureSet(over, root); err == nil {
		t.Fatal("over-limit capture must be rejected")
	}
}

// CRLF 与空文件:行数口径一致,保存字节哈希不受展示规范化影响。
func TestCaptureCRLFAndEmpty(t *testing.T) {
	set, _ := captureTestSet(t, "alpha\r\nbeta\r\n")
	id := set.Items()[0].EvidenceID
	if set.Items()[0].Lines != 2 {
		t.Fatalf("CRLF lines=%d, want 2", set.Items()[0].Lines)
	}
	ref, err := set.MakeRef(id, 2, 2)
	if err != nil || ref.Excerpt != "beta" {
		t.Fatalf("CRLF excerpt: %v %q", err, ref.Excerpt)
	}

	empty, _ := captureTestSet(t, "")
	if empty.Items()[0].Lines != 0 {
		t.Fatalf("empty file lines=%d", empty.Items()[0].Lines)
	}
	if _, err := empty.MakeRef(empty.Items()[0].EvidenceID, 1, 1); err == nil {
		t.Fatal("empty file must reject any line range")
	}
}

// CaptureBytes 与 CaptureSet 同一校验入口;来源只做审计标记。
func TestCaptureBytesRoundTrip(t *testing.T) {
	root := t.TempDir()
	data := "K8S event pod-x OOMKilled\nK8S pod-y OutOfMemory\n"
	set, err := CaptureBytes("k8s://prod", "events.json", []byte(data), root)
	if err != nil {
		t.Fatal(err)
	}
	item := set.Items()[0]
	if item.Lines != 2 || item.Source != "k8s://prod" {
		t.Fatalf("item = %+v", item)
	}
	loaded, err := LoadSet(root, set.ID)
	if err != nil {
		t.Fatal(err)
	}
	ref, err := loaded.MakeRef(item.EvidenceID, 1, 1)
	if err != nil || !strings.Contains(ref.Excerpt, "OOMKilled") {
		t.Fatalf("ref = %+v err=%v", ref, err)
	}
	if err := loaded.Verify(ref); err != nil {
		t.Fatal(err)
	}
	// 超限拒绝
	if _, err := CaptureBytes("k8s://prod", "big.json", make([]byte, MaxSnapshotBytes+1), root); err == nil {
		t.Fatal("oversize CaptureBytes must be rejected")
	}
}

// 不完整发布与损坏清单:明确报错,不静默恢复。
func TestLoadSetRejectsIncomplete(t *testing.T) {
	root := t.TempDir()
	set, _ := captureTestSet(t, evidenceLog)
	_ = set
	// 只有 .tmp 没有正式清单
	incomplete := filepath.Join(root, "evs-0000000000000000")
	if err := os.MkdirAll(incomplete, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(incomplete, "manifest.json.tmp"), []byte("[]"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadSet(root, "evs-0000000000000000"); err == nil {
		t.Fatal("missing manifest must fail")
	}
	// 空条目清单
	broken := filepath.Join(root, "evs-1111111111111111")
	if err := os.MkdirAll(broken, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(broken, "manifest.json"), []byte("[]"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadSet(root, "evs-1111111111111111"); err == nil || !strings.Contains(err.Error(), "清单为空") {
		t.Fatalf("empty manifest must fail, got %v", err)
	}
	_ = model.EvidenceRef{}
}
