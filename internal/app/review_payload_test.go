package app_test

// F03 验收:复核载荷恒为可解析 JSON 且不超上限 ——
// 超长草稿(中文/引号/换行)+ 大量问题走真实调度入口,落库载荷始终结构完整。

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"akira-reference/internal/app"
	"akira-reference/internal/llm"
	"akira-reference/internal/model"
	"akira-reference/internal/storage"
)

// hugeDraftLLM 输出超长草稿:10k 中文字符 summary(含引号/换行)+ 20 条越界引用。
type hugeDraftLLM struct{}

func (hugeDraftLLM) Chat(ctx context.Context, msgs []llm.Message, tools []llm.ToolDefinition) (llm.LLMReply, error) {
	var ev strings.Builder
	for i := 0; i < 20; i++ {
		longID := strings.Repeat("长ID", 200) + "-" + string(rune('a'+i)) // 每条 ID 600+ 字节
		ev.WriteString(`{"id":"` + longID + `","start_line":1,"end_line":99},`)
	}
	seg := "很长的摘要,含转义引号\\\"和换行\\n。" // Go 层三层转义 → JSON 值中出现 \" 与 \n
	content := `{"summary":"` + strings.Repeat(seg, 300) +
		`","root_cause":"` + strings.Repeat("根因", 2000) +
		`","severity":"P2","evidence":[` + strings.TrimSuffix(ev.String(), ",") + `],"actions":["` +
		strings.Repeat("动作", 500) + `"]}`
	return llm.LLMReply{Content: content}, nil
}

func TestF03HugeDraftReviewPayloadStaysParsable(t *testing.T) {
	store, err := storage.OpenPlatform(filepath.Join(t.TempDir(), "p.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	eng := mustEngine(t)
	eng.LLM = hugeDraftLLM{}
	cfg := testSchedulerConfig(1, 4, 30*time.Second, 30*time.Millisecond)
	cfg.Mode = "react"
	s := app.NewScheduler(store, eng, cfg)
	id, _, err := s.SubmitAlert(diskFullAlert("disk_full", "no space left on device"), nil)
	if err != nil {
		t.Fatal(err)
	}
	runSchedulerFor(t, s, 1200*time.Millisecond)

	inc, _ := store.GetIncident(id)
	if inc.Status != model.IncidentNeedsReview {
		t.Fatalf("status=%q, want needs_review", inc.Status)
	}
	payload, err := store.LatestReportByIncident(id)
	if err != nil || payload == "" {
		t.Fatalf("payload empty err=%v", err)
	}
	// 1) 恒可解析
	var obj map[string]any
	if err := json.Unmarshal([]byte(payload), &obj); err != nil {
		t.Fatalf("review payload must stay parsable: %v\n%s", err, payload[:min(len(payload), 300)])
	}
	// 2) 不超上限(字节)
	if len(payload) > 4096 {
		t.Fatalf("payload %d bytes exceeds limit", len(payload))
	}
	// 3) 复核原因稳定可读(顶层字段)
	for _, key := range []string{"status", "reason", "summary", "root_cause"} {
		if _, ok := obj[key]; !ok {
			t.Fatalf("top-level %q missing after degradation: %s", key, payload)
		}
	}
	if obj["status"] != model.IncidentNeedsReview {
		t.Fatalf("status wrong: %v", obj["status"])
	}
	if reason, _ := obj["reason"].(string); reason != "report_validation_failed" {
		t.Fatalf("reason = %v", obj["reason"])
	}
}

func TestF03ShortPayloadKeepsDetails(t *testing.T) {
	store, err := storage.OpenPlatform(filepath.Join(t.TempDir(), "p.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	eng := mustEngine(t)
	eng.LLM = scriptedReportLLM{content: `{"summary":"x","root_cause":"y","severity":"P2",` +
		`"evidence":[{"id":"ev-00000000000000ff","start_line":1,"end_line":1}],"actions":["a"]}`}
	cfg := testSchedulerConfig(1, 4, 30*time.Second, 30*time.Millisecond)
	cfg.Mode = "react"
	s := app.NewScheduler(store, eng, cfg)
	id, _, err := s.SubmitAlert(diskFullAlert("disk_full", "no space left on device"), nil)
	if err != nil {
		t.Fatal(err)
	}
	runSchedulerFor(t, s, 1200*time.Millisecond)
	payload, _ := store.LatestReportByIncident(id)
	var obj map[string]any
	if err := json.Unmarshal([]byte(payload), &obj); err != nil {
		t.Fatalf("short payload must parse: %v", err)
	}
	// 短载荷保留 draft/issues 详情(降级只对超限载荷发生)
	if _, ok := obj["draft"]; !ok {
		t.Fatalf("short payload must keep draft: %s", payload)
	}
	if _, ok := obj["issues"]; !ok {
		t.Fatalf("short payload must keep issues: %s", payload)
	}
}
