package model_test

// F02:可见性账本按证据 ID + 行号记账 ——
// 同一快照内两处相同文本互不混用;截断未展示的行不入账。

import (
	"testing"

	"akira-reference/internal/model"
)

func TestReadLedgerGrepLineNumbers(t *testing.T) {
	l := model.NewReadLedger()
	l.RecordGrepLines("ev-1", "2:ERROR disk no space left on device\n3:WARN gc running")
	if !l.Covers("ev-1", 2, 2) || !l.Covers("ev-1", 3, 3) {
		t.Fatal("recorded line numbers must be citable")
	}
	if l.Covers("ev-1", 4, 4) {
		t.Fatal("unrecorded line must not be citable")
	}
	// file:N: 前缀(容器 grep 带路径)同样解析
	l.RecordGrepLines("ev-2", "app.log:5:hello world")
	if !l.Covers("ev-2", 5, 5) {
		t.Fatal("file:N: prefix must be parsed")
	}
	// 截断标记行无行号前缀,不入账
	l.RecordGrepLines("ev-3", "[line truncated: 999 bytes exceeded max]")
	if l.Len() != 3 {
		t.Fatalf("truncation marker must not be recorded, len=%d", l.Len())
	}
}

func TestReadLedgerTailRange(t *testing.T) {
	l := model.NewReadLedger()
	l.RecordTailRange("ev-1", 100, 3)
	if !l.Covers("ev-1", 98, 100) {
		t.Fatal("tail range must cover last n lines")
	}
	if l.Covers("ev-1", 97, 97) {
		t.Fatal("lines before tail range must not be visible")
	}
	// n 超过总行数 → 全文件
	l.RecordTailRange("ev-2", 2, 500)
	if !l.Covers("ev-2", 1, 2) {
		t.Fatal("oversized tail must cover whole file")
	}
}

func TestReadLedgerSameTextDifferentPositions(t *testing.T) {
	l := model.NewReadLedger()
	l.RecordGrepLines("ev-1", "2:same error text")
	// 同一文件另一处相同文本(第 7 行)未被读取 → 不可引用
	if l.Covers("ev-1", 7, 7) {
		t.Fatal("same text at another position must stay invisible")
	}
	if !l.Covers("ev-1", 2, 2) {
		t.Fatal("read position must stay citable")
	}
}

func TestReadLedgerPerTaskIsolation(t *testing.T) {
	a := model.NewReadLedger()
	b := model.NewReadLedger()
	a.RecordGrepLines("ev-1", "2:only in A")
	if a.Covers("ev-1", 2, 2) == false || b.Covers("ev-1", 2, 2) {
		t.Fatal("ledgers must be isolated per task")
	}
}

func TestReadLedgerRejectsEmptyRange(t *testing.T) {
	l := model.NewReadLedger()
	if l.Covers("ev-1", 0, 0) || l.Covers("ev-1", 5, 2) {
		t.Fatal("empty/invalid range must be rejected")
	}
	if l.Covers("unknown-id", 1, 1) {
		t.Fatal("unknown evidence id must be rejected")
	}
}
