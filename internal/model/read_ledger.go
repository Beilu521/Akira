package model

// ReadLedger 记录任务执行中"模型实际读到的证据位置"(F02):
// 按 evidence_id + 行号记账,同一快照内两处相同文本互不混用 ——
// 读完一处只让对应行号可引用,另一处仍需实际读取。
// search_lines 从输出解析行号;tail_lines 按尾部区间记账(输出无行号,见执行记录限制)。
// 截断未展示的行、截断标记行、列表/计数/错误说明均不入账。

import (
	"regexp"
	"strings"
)

func splitLedgerLines(s string) []string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	if s == "" {
		return nil
	}
	return strings.Split(s, "\n")
}

// grepLinePattern 匹配 grep 输出的行号前缀:`N:` 或 `path:N:`(单文件 grep 通常无前缀,
// 容器内带路径时有;两种都认,取最后一个纯数字段)。
var grepLinePattern = regexp.MustCompile(`^(?:(?P<file>[^:\s]+):)?(?P<no>\d+):`)

type ReadLedger struct {
	lines map[string]map[int64]bool
}

func NewReadLedger() *ReadLedger {
	return &ReadLedger{lines: map[string]map[int64]bool{}}
}

// RecordGrepLines 解析 search_lines 的输出(按行取行号)并记账。
// 无行号前缀的行(截断标记/错误说明)自动跳过;输入应为截断后的最终展示文本。
func (l *ReadLedger) RecordGrepLines(evidenceID, out string) {
	if l == nil {
		return
	}
	for _, raw := range splitLedgerLines(out) {
		m := grepLinePattern.FindStringSubmatch(strings.TrimSpace(raw))
		if m == nil {
			continue
		}
		var n int64
		for i := 0; i < len(m[2]); i++ {
			n = n*10 + int64(m[2][i]-'0')
		}
		if n < 1 {
			continue
		}
		l.record(evidenceID, n)
	}
}

// RecordTailRange 记 tail_lines 的尾部区间(输出无行号,按"文件最后 n 行"记账)。
func (l *ReadLedger) RecordTailRange(evidenceID string, totalLines, n int64) {
	if l == nil {
		return
	}
	if totalLines <= 0 || n <= 0 {
		return
	}
	if n > totalLines {
		n = totalLines
	}
	for ln := totalLines - n + 1; ln <= totalLines; ln++ {
		l.record(evidenceID, ln)
	}
}

func (l *ReadLedger) record(evidenceID string, n int64) {
	set := l.lines[evidenceID]
	if set == nil {
		set = map[int64]bool{}
		l.lines[evidenceID] = set
	}
	set[n] = true
}

// Covers 判断引用(ID + 行区间)的每一行是否都被实际读取过;
// 空区间或任一行未读取即拒绝。
func (l *ReadLedger) Covers(evidenceID string, start, end int64) bool {
	if l == nil || start < 1 || end < start {
		return false
	}
	set := l.lines[evidenceID]
	if set == nil {
		return false
	}
	for ln := start; ln <= end; ln++ {
		if !set[ln] {
			return false
		}
	}
	return true
}

// Len 返回记账的总行数(测试与观测用)。
func (l *ReadLedger) Len() int {
	if l == nil {
		return 0
	}
	total := 0
	for _, set := range l.lines {
		total += len(set)
	}
	return total
}
