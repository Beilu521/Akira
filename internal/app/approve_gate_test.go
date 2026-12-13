package app_test

// 迭代 D:候选批准前评估守门 —— Top-1 下降拒绝,--force 显式放行,通过者落审计。

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"akira-reference/internal/app"
	"akira-reference/internal/storage"
)

func gateFixture(t *testing.T) *storage.SQLiteStore {
	t.Helper()
	store, err := storage.OpenPlatform(filepath.Join(t.TempDir(), "p.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	return store
}

func writeCases(t *testing.T, lines ...string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "cases.jsonl")
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestGateRejectsRegressiveCandidate(t *testing.T) {
	store := gateFixture(t)
	// 候选 keywords 含 "disk"/"space",会抢走 rb-disk-full 的命中
	c := &storage.RunbookCandidate{RbID: "rb-sneaky", Title: "磁盘候选", Keywords: []string{"disk", "no space"},
		Guidance: "g", Reason: "r"}
	if err := store.SaveRunbookCandidate(c); err != nil {
		t.Fatal(err)
	}
	cases := writeCases(t,
		`{"id":"c1","title":"disk full: no space left on device","expected_runbook":"rb-disk-full"}`,
		`{"id":"c2","title":"disk write failed, partition usage 97%","expected_runbook":"rb-disk-full"}`,
	)
	_, err := app.ApproveCandidateWithGate(store, c.ID, "beilu", cases, false)
	if err == nil || !strings.Contains(err.Error(), "Top-1") {
		t.Fatalf("regressive candidate must be rejected, got %v", err)
	}
	// --force 显式放行
	if _, err := app.ApproveCandidateWithGate(store, c.ID, "beilu", cases, true); err != nil {
		t.Fatalf("force must pass: %v", err)
	}
}

func TestGateAllowsHarmlessCandidateAndAudits(t *testing.T) {
	store := gateFixture(t)
	c := &storage.RunbookCandidate{RbID: "rb-gc-fs", Title: "inode 耗尽候选", Keywords: []string{"inode"},
		Guidance: "g", Reason: "r"}
	if err := store.SaveRunbookCandidate(c); err != nil {
		t.Fatal(err)
	}
	cases := writeCases(t,
		`{"id":"c1","title":"disk full: no space left on device","expected_runbook":"rb-disk-full"}`,
		`{"id":"c2","title":"inode exhausted on /var, no space","expected_runbook":"rb-gc-fs"}`,
	)
	summary, err := app.ApproveCandidateWithGate(store, c.ID, "beilu", cases, false)
	if err != nil {
		t.Fatalf("harmless candidate must pass: %v", err)
	}
	if !strings.Contains(summary, "Top-1") {
		t.Fatalf("summary missing scores: %s", summary)
	}
	// 批准落审计(迭代 A 账本)
	entries, err := store.ListAudit("runbook_approve", 10)
	if err != nil || len(entries) != 1 || entries[0].Actor != "beilu" {
		t.Fatalf("approve audit = %+v err=%v", entries, err)
	}
}

func TestGateMissingCandidateAndBadCases(t *testing.T) {
	store := gateFixture(t)
	if _, err := app.ApproveCandidateWithGate(store, 999, "x", "", false); err == nil {
		t.Fatal("missing candidate must fail")
	}
	bad := filepath.Join(t.TempDir(), "bad.jsonl")
	if err := os.WriteFile(bad, []byte("{broken\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := app.ApproveCandidateWithGate(store, 1, "x", bad, false); err == nil {
		t.Fatal("corrupt cases must fail")
	}
}
