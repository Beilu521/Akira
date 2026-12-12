package model_test

// A02:可见行账本 —— 只有模型真正读过的正文行才算可引用。

import (
	"testing"

	"akira-reference/internal/model"
)

func TestReadLedgerCoversOnlyRecordedLines(t *testing.T) {
	l := model.NewReadLedger()
	// grep 带行号输出；tail 纯文本；同一行规范化到同一条目
	l.RecordOutput("2:ERROR disk no space left on device\n3:WARN gc running")
	l.RecordOutput("tail plain line")
	if !l.Covers("ERROR disk no space left on device") {
		t.Fatal("grep line should be visible")
	}
	if !l.Covers("tail plain line") {
		t.Fatal("tail line should be visible")
	}
	if l.Covers("ERROR certificate expired") {
		t.Fatal("unreturned line must not be visible")
	}
	if l.Covers("") {
		t.Fatal("empty excerpt must not count as covered")
	}
	if l.Len() != 3 {
		t.Fatalf("ledger len=%d, want 3", l.Len())
	}
}

func TestReadLedgerCRLFAndBlankLines(t *testing.T) {
	l := model.NewReadLedger()
	l.RecordOutput("first\r\n\r\nthird\r\n")
	if !l.Covers("first") || !l.Covers("third") {
		t.Fatal("CRLF lines should be visible")
	}
	if l.Len() != 2 {
		t.Fatalf("blank line must not be recorded, len=%d", l.Len())
	}
	// 多行引文:任一行不在账本即拒绝
	if l.Covers("first\nthird") == false {
		t.Fatal("multi-line excerpt all visible should pass")
	}
	if l.Covers("first\nunseen") {
		t.Fatal("multi-line excerpt with unseen line must fail")
	}
}

func TestReadLedgerPerTaskIsolation(t *testing.T) {
	a := model.NewReadLedger()
	b := model.NewReadLedger()
	a.RecordOutput("only in A")
	b.RecordOutput("only in B")
	if !a.Covers("only in A") || a.Covers("only in B") {
		t.Fatal("ledgers must be isolated per task")
	}
	if !b.Covers("only in B") || b.Covers("only in A") {
		t.Fatal("ledgers must be isolated per task")
	}
}
