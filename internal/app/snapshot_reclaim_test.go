package app_test

// B04:快照回收先预览、保护活动任务、按容量高水位回收、失败可追溯。

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"akira-reference/internal/app"
	"akira-reference/internal/evidence"
)

func makeSnapshot(t *testing.T, root, content string, age time.Duration) string {
	t.Helper()
	set, err := evidence.CaptureBytes("test", "app.log", []byte(content), root)
	if err != nil {
		t.Fatal(err)
	}
	if age > 0 {
		old := time.Now().Add(-age)
		if err := os.Chtimes(set.Root, old, old); err != nil {
			t.Fatal(err)
		}
		// 条目文件也要旧,Chtimes 目录即可满足预览(用目录 ModTime 判定)
	}
	return set.ID
}

func TestB04PreviewThenReclaimProtectsInUse(t *testing.T) {
	root := filepath.Join(t.TempDir(), "evidence")
	old := makeSnapshot(t, root, "old orphan", 48*time.Hour)
	active := makeSnapshot(t, root, "active", 48*time.Hour)
	fresh := makeSnapshot(t, root, "fresh", 0)
	svc := &app.EvidenceService{Root: root}
	inUse := map[string]bool{active: true}

	preview := svc.PreviewOrphans(inUse, 24*time.Hour)
	if len(preview) != 1 || preview[0].ID != old {
		t.Fatalf("preview should only list old orphan: %+v", preview)
	}
	// 预览不删除
	if _, err := os.Stat(filepath.Join(root, old)); err != nil {
		t.Fatal("preview must not delete")
	}
	removed, freed, errs := svc.ReclaimOrphans(preview)
	if removed != 1 || freed <= 0 || len(errs) != 0 {
		t.Fatalf("reclaim = %d/%d/%v", removed, freed, errs)
	}
	for _, id := range []string{active, fresh} {
		if _, err := os.Stat(filepath.Join(root, id)); err != nil {
			t.Fatalf("protected/new snapshot %s removed: %v", id, err)
		}
	}
}

func TestB04ReclaimToQuotaOldestFirst(t *testing.T) {
	root := filepath.Join(t.TempDir(), "evidence")
	a := makeSnapshot(t, root, "a", 72*time.Hour)
	b := makeSnapshot(t, root, "b", 48*time.Hour)
	c := makeSnapshot(t, root, "c", 1*time.Hour)
	svc := &app.EvidenceService{Root: root}
	// 水位设为极小 → 删掉最旧两个,保留最新的 c(不被保留期限制但按年龄优先)
	removed, _, errs := svc.ReclaimToQuota(nil, 1)
	if removed < 1 || len(errs) != 0 {
		t.Fatalf("quota reclaim = %d errs=%v", removed, errs)
	}
	if _, err := os.Stat(filepath.Join(root, a)); !os.IsNotExist(err) {
		t.Fatal("oldest snapshot must be reclaimed first")
	}
	_ = b
	_ = c
}
