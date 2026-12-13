package app_test

// D02:Runbook 候选状态机、批准并入检索、退役回滚、历史报告版本追溯。

import (
	"path/filepath"
	"testing"

	"akira-reference/internal/app"
	"akira-reference/internal/storage"
)

func candidateFixture(t *testing.T) *storage.SQLiteStore {
	t.Helper()
	store, err := storage.OpenPlatform(filepath.Join(t.TempDir(), "p.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	return store
}

func TestD02CandidateLifecycle(t *testing.T) {
	store := candidateFixture(t)
	c := &storage.RunbookCandidate{RbID: "rb-cand-1", BaseRunbookID: "rb-disk-full", Version: 1,
		Title: "磁盘复盘候选", Guidance: "先查 iostat 再扩容", Reason: "误诊:未确认增长源"}
	if err := store.SaveRunbookCandidate(c); err != nil {
		t.Fatal(err)
	}
	if c.ID == 0 || c.Status != storage.RunbookDraft {
		t.Fatalf("candidate = %+v", c)
	}
	// 重复 ID 拒绝
	if err := store.SaveRunbookCandidate(&storage.RunbookCandidate{RbID: "rb-cand-1", Title: "x"}); err == nil {
		t.Fatal("duplicate rb_id must be rejected")
	}
	// draft → approved(留审核人)
	if err := store.SetRunbookCandidateStatus(c.ID, storage.RunbookApproved, "beilu"); err != nil {
		t.Fatal(err)
	}
	// approved → retired(回滚)
	if err := store.SetRunbookCandidateStatus(c.ID, storage.RunbookRetired, "beilu"); err != nil {
		t.Fatal(err)
	}
	// retired 不允许复活/跳转
	if err := store.SetRunbookCandidateStatus(c.ID, storage.RunbookApproved, "x"); err == nil {
		t.Fatal("retired must not revive")
	}
	// draft 直接 retired 也拒绝(单向)
	c2 := &storage.RunbookCandidate{RbID: "rb-cand-2", Title: "y", Reason: "缺证据"}
	if err := store.SaveRunbookCandidate(c2); err != nil {
		t.Fatal(err)
	}
	if err := store.SetRunbookCandidateStatus(c2.ID, storage.RunbookRetired, "x"); err == nil {
		t.Fatal("draft must not jump to retired")
	}
}

func TestD02ApprovedCandidateJoinsRetrieval(t *testing.T) {
	dir := t.TempDir()
	store, err := storage.OpenPlatform(filepath.Join(dir, "p.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	c := &storage.RunbookCandidate{RbID: "rb-gc-fs", Title: "inode 耗尽候选", Keywords: []string{"inode", "no space"},
		Guidance: "df -i 区分 inode 与容量;清理会话碎片", Reason: "缺证据复盘"}
	if err := store.SaveRunbookCandidate(c); err != nil {
		t.Fatal(err)
	}
	if err := store.SetRunbookCandidateStatus(c.ID, storage.RunbookApproved, "beilu"); err != nil {
		t.Fatal(err)
	}
	approved, errs := app.LoadApprovedRunbooks(store, 100)
	if len(errs) != 0 || len(approved) != 1 {
		t.Fatalf("approved load: %d errs=%v", len(approved), errs)
	}
	// ExtraRunbooks 并入后可检索命中
	eng, _, err := app.Assemble(app.AssembleOptions{LLMMode: "mock", ExecMode: "mock", EvidenceDir: dir,
		ExtraRunbooks: approved})
	if err != nil {
		t.Fatal(err)
	}
	hits := eng.Retriever.Search("inode exhausted on /var, no space", 3)
	found := false
	for _, h := range hits {
		if h.Runbook.ID == "rb-gc-fs" {
			found = true
		}
	}
	if !found {
		t.Fatalf("approved candidate must be searchable: %+v", hits)
	}
}

func TestD02DraftCandidateNotSearchable(t *testing.T) {
	dir := t.TempDir()
	store, err := storage.OpenPlatform(filepath.Join(dir, "p.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.SaveRunbookCandidate(&storage.RunbookCandidate{RbID: "rb-draft-only",
		Title: "草稿", Guidance: "g", Reason: "r"}); err != nil {
		t.Fatal(err)
	}
	approved, errs := app.LoadApprovedRunbooks(store, 100)
	if len(approved) != 0 || len(errs) != 0 {
		t.Fatalf("draft must not load: %d errs=%v", len(approved), errs)
	}
	eng, _, err := app.Assemble(app.AssembleOptions{LLMMode: "mock", ExecMode: "mock", EvidenceDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	for _, h := range eng.Retriever.Search("草稿", 5) {
		if h.Runbook.ID == "rb-draft-only" {
			t.Fatal("draft candidate leaked into retrieval")
		}
	}
}

func TestD02BadStepsJSONRejected(t *testing.T) {
	dir := t.TempDir()
	store, err := storage.OpenPlatform(filepath.Join(dir, "p.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	c := &storage.RunbookCandidate{RbID: "rb-bad-steps", Title: "t", StepsJSON: `{not-json`, Reason: "r"}
	if err := store.SaveRunbookCandidate(c); err != nil {
		t.Fatal(err)
	}
	if err := store.SetRunbookCandidateStatus(c.ID, storage.RunbookApproved, "x"); err == nil {
		t.Fatal("corrupt steps_json must not be approvable")
	}
}
