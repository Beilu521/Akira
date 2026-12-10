package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// newTestTrayState 构造脱离环境变量的托盘测试态（MockLLM + MockExecutor 全链路）。
func newTestTrayState(t *testing.T) *trayState {
	t.Helper()
	// 屏蔽宿主环境里可能存在的真实 LLM 配置，保证测试零网络依赖
	for _, k := range []string{"OCAGENT_BASE_URL", "OCAGENT_API_KEY"} {
		old := os.Getenv(k)
		os.Unsetenv(k)
		t.Cleanup(func() { os.Setenv(k, old) })
	}
	eng, _, err := buildEngine("alpine:3.20", "examples/evidence", "mock", "mock", 0.2, 8)
	if err != nil {
		t.Fatalf("buildEngine: %v", err)
	}
	root := t.TempDir()
	for _, d := range []string{"alerts", "reports"} {
		if err := os.MkdirAll(filepath.Join(root, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return &trayState{
		cfg: trayConfig{
			Inbox:   filepath.Join(root, "alerts"),
			Reports: filepath.Join(root, "reports"),
			Mode:    "workflow",
		},
		eng:     eng,
		notify:  func(string, string) {},
		openDir: func(string) error { return nil },
		seen:    map[string]int64{},
	}
}

func TestProcessInboxOnce(t *testing.T) {
	st := newTestTrayState(t)
	if err := os.MkdirAll(st.cfg.Inbox, 0o755); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile("examples/alert.json")
	if err != nil {
		t.Fatal(err)
	}
	inboxFile := filepath.Join(st.cfg.Inbox, "a.json")
	if err := os.WriteFile(inboxFile, raw, 0o644); err != nil {
		t.Fatal(err)
	}

	var notes []string
	notify := func(title, msg string) { notes = append(notes, title+": "+msg) }

	done := st.processInboxOnce(notify)
	if len(done) != 1 {
		t.Fatalf("want 1 alert processed, got %d", len(done))
	}
	matches, _ := filepath.Glob(filepath.Join(st.cfg.Reports, "*-a.report.json"))
	if len(matches) != 1 {
		t.Fatalf("report file not written: %v", matches)
	}
	if len(notes) == 0 || notes[0][:12] != "诊断完成" {
		t.Fatalf("missing completion notify: %v", notes)
	}

	// 同一文件未变化 → 去重，零重复诊断
	if again := st.processInboxOnce(notify); len(again) != 0 {
		t.Fatalf("dedup failed: %v", again)
	}

	// 内容变化 → 重新处理
	var obj map[string]any
	if err := json.Unmarshal(raw, &obj); err != nil {
		t.Fatal(err)
	}
	obj["title"] = "disk again"
	mod, _ := json.Marshal(obj)
	time.Sleep(50 * time.Millisecond) // Windows mtime 精度兜底
	if err := os.WriteFile(inboxFile, mod, 0o644); err != nil {
		t.Fatal(err)
	}
	if again := st.processInboxOnce(notify); len(again) != 1 {
		t.Fatalf("changed file should be re-processed, got %d", len(again))
	}
}

func TestProcessInboxInvalidJSON(t *testing.T) {
	st := newTestTrayState(t)
	if err := os.MkdirAll(st.cfg.Inbox, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(st.cfg.Inbox, "bad.json"), []byte("{oops"), 0o644); err != nil {
		t.Fatal(err)
	}
	var notes []string
	notify := func(title, msg string) { notes = append(notes, title) }

	done := st.processInboxOnce(notify)
	if len(done) != 0 {
		t.Fatalf("invalid alert must not produce report: %v", done)
	}
	if len(notes) == 0 || notes[0] != "告警解析失败" {
		t.Fatalf("missing parse-failure notify: %v", notes)
	}
	// 失败文件标记已见，不再反复报错
	if again := st.processInboxOnce(notify); len(again) != 0 || len(notes) != 1 {
		t.Fatalf("failed file should not repeat: %v", notes)
	}
}
