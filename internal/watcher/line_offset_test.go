package watcher

// F01 验收:行的字节偏移准确(多块/CRLF/跨块半行/截断),供大日志窗口对准触发行。

import (
	"strings"
	"testing"
)

func TestSplitLinesPosOffsets(t *testing.T) {
	// "ab\n"(3 字节)+"cd\n"(3 字节):两行偏移 0 和 3
	e1, p1, o1 := splitLinesPos(0, "", "ab\ncd\n", 100)
	if len(e1) != 2 || e1[0].Offset != 0 || e1[1].Offset != 3 {
		t.Fatalf("events=%+v pending=%q off=%d", e1, p1, o1)
	}
	if p1 != "" || o1 != 6 {
		t.Fatalf("pending=%q off=%d, want empty/6", p1, o1)
	}
	// CRLF:行内容去 \r,偏移仍按原始字节推进
	e2, _, _ := splitLinesPos(0, "", "x\r\ny\r\n", 100)
	if e2[0].Text != "x" || e2[0].Offset != 0 || e2[1].Text != "y" || e2[1].Offset != 3 {
		t.Fatalf("CRLF: %+v", e2)
	}
	// 跨块半行:第一块 "hel",第二块 "lo\nworld\n" → "hello" 偏移 0,"world" 偏移 6
	evA, pend, pendOff := splitLinesPos(0, "", "hel", 100)
	if pend != "hel" || pendOff != 0 {
		t.Fatalf("half line: %+v %q %d", evA, pend, pendOff)
	}
	evB, pB, oB := splitLinesPos(pendOff, pend, "lo\nworld\n", 100)
	if len(evB) != 2 || evB[0].Text != "hello" || evB[0].Offset != 0 ||
		evB[1].Text != "world" || evB[1].Offset != 6 {
		t.Fatalf("joined: %+v pending=%q off=%d", evB, pB, oB)
	}
}

func TestSplitLinesPosTruncatedAdvancesByOriginal(t *testing.T) {
	long := strings.Repeat("x", 200)
	// 超长行被截断标记替换,但下一行偏移按原始长度推进
	evs, _, _ := splitLinesPos(0, "", long+"\nnext\n", 64)
	if len(evs) != 2 || !strings.Contains(evs[0].Text, "line truncated") {
		t.Fatalf("events=%+v", evs)
	}
	if evs[1].Text != "next" || evs[1].Offset != int64(len(long)+1) {
		t.Fatalf("next line offset must follow original bytes: %+v", evs[1])
	}
}

func TestSplitLinesPosTrailingHalf(t *testing.T) {
	// 无换行尾巴留作半行,偏移=行起始;下一轮补全时偏移不变
	evs, pend, off := splitLinesPos(0, "", "full\nhalf", 100)
	if len(evs) != 1 || evs[0].Offset != 0 || pend != "half" || off != 5 {
		t.Fatalf("events=%+v pending=%q off=%d", evs, pend, off)
	}
	evs2, p2, _ := splitLinesPos(off, pend, " line\n", 100)
	if len(evs2) != 1 || evs2[0].Text != "half line" || evs2[0].Offset != 5 {
		t.Fatalf("joined half: %+v", evs2)
	}
	_ = p2
}

func TestSplitLinesBehaviorUnchanged(t *testing.T) {
	// splitLines(文本版)在重组不变量上与带偏移版一致:行为不漂移
	lines, pend := splitLines("he", "llo\nwor", 100)
	if len(lines) != 1 || lines[0] != "hello" || pend != "wor" {
		t.Fatalf("compat broken: %v %q", lines, pend)
	}
}
