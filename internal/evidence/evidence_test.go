package evidence

// 证据快照验收:采集原子发布、ID 解析拒绝未知、哈希/摘录校验、路径逃逸全拒绝。

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"akira-reference/internal/model"
)

func captureTestSet(t *testing.T, content string) (*Set, string) {
	t.Helper()
	root := t.TempDir()
	src := filepath.Join(t.TempDir(), "app.log")
	if err := os.WriteFile(src, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	set, err := CaptureSet(src, root)
	if err != nil {
		t.Fatalf("CaptureSet: %v", err)
	}
	return set, src
}

const evidenceLog = `2026-12-08 09:13:59 INFO  [api] request served
2026-12-08 09:14:01 ERROR [disk] write /data/cache/seg-77.bin: no space left on device
2026-12-08 09:14:05 WARN  [gc] cache eviction running, partition /data usage 97%
`

func TestCaptureAndResolve(t *testing.T) {
	set, src := captureTestSet(t, evidenceLog)
	items := set.Items()
	if len(items) != 1 {
		t.Fatalf("items = %d, want 1", len(items))
	}
	it := items[0]
	if it.Lines != 3 || it.Bytes == 0 || len(it.SHA256) != 64 || !strings.HasPrefix(it.EvidenceID, "ev-") {
		t.Fatalf("item meta wrong: %+v", it)
	}
	path, err := set.ResolveID(it.EvidenceID)
	if err != nil {
		t.Fatalf("ResolveID: %v", err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("resolved path missing: %v", err)
	}
	if _, err := set.ResolveID("ev-0000000000000000"); err == nil {
		t.Fatal("unknown evidence id must be rejected")
	}
	// 源文件被删后快照仍可读(不可变副本)
	_ = os.Remove(src)
	if _, err := os.Stat(path); err != nil {
		t.Fatal("snapshot must survive source removal")
	}
}

func TestVerifyRef(t *testing.T) {
	set, _ := captureTestSet(t, evidenceLog)
	id := set.Items()[0].EvidenceID

	ref, err := set.MakeRef(id, 2, 2)
	if err != nil {
		t.Fatalf("MakeRef: %v", err)
	}
	if !strings.Contains(ref.Excerpt, "no space left on device") {
		t.Fatalf("excerpt = %q", ref.Excerpt)
	}
	if err := set.Verify(ref); err != nil {
		t.Fatalf("Verify good ref: %v", err)
	}

	// 伪造哈希
	bad := ref
	bad.SHA256 = strings.Repeat("0", 64)
	if err := set.Verify(bad); err == nil {
		t.Fatal("forged hash must fail")
	}

	// 伪造摘录(证据与结论不一致)
	tampered := ref
	tampered.Excerpt = "everything is fine"
	if err := set.Verify(tampered); err == nil {
		t.Fatal("mismatched excerpt must fail")
	}

	// 范围越界
	if _, err := set.MakeRef(id, 1, 99); err == nil {
		t.Fatal("out-of-range must fail")
	}
	// 非本快照
	wrongSet := ref
	wrongSet.SnapshotID = "evs-0000000000000000"
	if err := set.Verify(wrongSet); err == nil {
		t.Fatal("foreign snapshot must fail")
	}
	_ = model.EvidenceRef{}
}

func TestLoadSetPersists(t *testing.T) {
	set, _ := captureTestSet(t, evidenceLog)
	loaded, err := LoadSet(filepath.Dir(set.Root), set.ID)
	if err != nil {
		t.Fatalf("LoadSet: %v", err)
	}
	if len(loaded.Items()) != 1 || loaded.Items()[0].EvidenceID != set.Items()[0].EvidenceID {
		t.Fatalf("manifest round-trip mismatch")
	}
	if err := set.Verify(mustRef(t, loaded)); err != nil {
		t.Fatalf("verify after reload: %v", err)
	}
}

func mustRef(t *testing.T, set *Set) model.EvidenceRef {
	t.Helper()
	ref, err := set.MakeRef(set.Items()[0].EvidenceID, 1, 1)
	if err != nil {
		t.Fatal(err)
	}
	return ref
}

// TestSafeJoinRejectsEscapes 路径逃逸全拒绝(手册 §8.3)。
func TestSafeJoinRejectsEscapes(t *testing.T) {
	root := t.TempDir()
	rejected := []string{
		`..`, `../x`, `a/../..`, `..\x`,
		`C:\Windows\system32`, `C:/x`, `D:x`,
		`\\.\PhysicalDrive0`, `\\server\share\x`,
		`/etc/passwd`,
		``,
	}
	for _, rel := range rejected {
		if p, err := SafeJoin(root, rel); err == nil {
			t.Fatalf("path %q accepted as %q", rel, p)
		}
	}
	accepted := []string{"app.log", "sub/app.log", "ev-abc123.txt"}
	for _, rel := range accepted {
		if _, err := SafeJoin(root, rel); err != nil {
			t.Fatalf("path %q must be accepted: %v", rel, err)
		}
	}
}

func TestCaptureOversizedRejected(t *testing.T) {
	root := t.TempDir()
	src := filepath.Join(t.TempDir(), "big.log")
	if err := os.WriteFile(src, []byte(strings.Repeat("x", MaxSnapshotBytes+1)), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := CaptureSet(src, root); err == nil {
		t.Fatal("oversized source must be rejected")
	}
}
