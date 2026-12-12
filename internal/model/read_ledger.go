package model

import "strings"

// ReadLedger 记录任务执行中"模型实际看到的行" —— 证据存在与证据被读过是两件事。
// 只有 search_lines / tail_lines 这类返回证据正文的动作才写入;
// list_evidence / count_lines / 错误说明只是元信息,不构成可引用行。
//
// 不可变快照之上再叠一层可见性账本:报告引用必须落在账本可见行内,
// 未返回的行、被截断未展示的行、其它任务的引用都进不了账本。
type ReadLedger struct {
	lines map[string]bool
}

func NewReadLedger() *ReadLedger {
	return &ReadLedger{lines: map[string]bool{}}
}

// RecordOutput 记录一段实际返回给模型的正文(按行,去行号前缀与首尾空白)。
// 调用方应只传入已截断后的最终输出,确保"截断未展示"的行不会入账。
func (l *ReadLedger) RecordOutput(out string) {
	if l == nil {
		return
	}
	for _, raw := range splitLedgerLines(out) {
		line := normalizeLedgerLine(raw)
		if line != "" {
			l.lines[line] = true
		}
	}
}

// Covers 判断一条引文的全部非空行是否都在可见账本内(空引文不算覆盖)。
func (l *ReadLedger) Covers(excerpt string) bool {
	if l == nil {
		return false
	}
	any := false
	for _, raw := range splitLedgerLines(excerpt) {
		line := normalizeLedgerLine(raw)
		if line == "" {
			continue // 空行不是可引用证据
		}
		any = true
		if !l.lines[line] {
			return false
		}
	}
	return any
}

func (l *ReadLedger) Len() int {
	if l == nil {
		return 0
	}
	return len(l.lines)
}

func splitLedgerLines(s string) []string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	if s == "" {
		return nil
	}
	return strings.Split(s, "\n")
}

// normalizeLedgerLine 去掉 grep 的 "N:" / "file:N:" 行号前缀与首尾空白,
// 让 search_lines 与 tail_lines 的同一行规范化到同一条目。
func normalizeLedgerLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, ':'); i >= 0 {
		prefix := s[:i]
		rest := s[i+1:]
		if prefix != "" && allDigits(prefix) {
			s = rest
		} else if j := strings.IndexByte(rest, ':'); j >= 0 && allDigits(rest[:j]) {
			s = rest[j+1:] // file:N:content
		}
	}
	return strings.TrimSpace(s)
}

func allDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}
