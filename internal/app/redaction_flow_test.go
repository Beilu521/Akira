package app_test

// B05:敏感信息出站边界 —— 模型输入、通知载荷统一脱敏,原始证据仍在快照/报告可核对。

import (
	"context"
	"strings"
	"testing"

	"akira-reference/internal/app"
	"akira-reference/internal/executor"
)

type redactExec struct{ out string }

func (r redactExec) Run(ctx context.Context, argv []string) (string, error) { return r.out, nil }

func TestB05ModelInputRedactedButLedgerKeepsOriginal(t *testing.T) {
	set := gateSet(t, "user alice@example.com from 10.2.3.4 api_key=sk-secret123 ok\n")
	id := set.Items()[0].EvidenceID
	tool := executor.NewEvidenceActionsTool(redactExec{out: "1:user alice@example.com from 10.2.3.4 api_key=sk-secret123 ok"}, set, set.Root, "")
	shown, err := tool.Execute(context.Background(), `{"action":"search_lines","evidence_id":"`+id+`","pattern":"user","max_lines":5}`)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"alice@example.com", "10.2.3.4", "sk-secret123"} {
		if strings.Contains(shown, secret) {
			t.Fatalf("model output leaked %q: %s", secret, shown)
		}
	}
	// 账本记原文(与快照 excerpt 同口径),引用校验仍通过
	_, issues := app.ValidateReportForSetWithLedger(draftRef(id, 1), set, tool.Ledger())
	if len(issues) != 0 {
		t.Fatalf("original excerpt must remain citable via ledger: %v", issues)
	}
}

func TestB05NotificationPayloadRedacted(t *testing.T) {
	// 通知落库前经 notifyTerminal -> RedactForModel;这里验证共享规则对真实报告载荷生效,
	// 且脱敏只改敏感值、保留证据定位字段供排障。
	payload := `{"schema_version":2,"summary":"联系 alice@example.com 10.2.3.4","root_cause":"api_key=sk-secret123",` +
		`"evidence":[{"id":"ev-00000000000000aa","start_line":2,"end_line":2}],"actions":[]}`
	safe := app.RedactForModel(payload)
	for _, secret := range []string{"alice@example.com", "10.2.3.4", "sk-secret123"} {
		if strings.Contains(safe, secret) {
			t.Fatalf("notification payload leaked %q: %s", secret, safe)
		}
	}
	for _, keep := range []string{"schema_version", "evidence", "start_line", "ev-00000000000000aa"} {
		if !strings.Contains(safe, keep) {
			t.Fatalf("redaction destroyed evidence locator %q: %s", keep, safe)
		}
	}
}
