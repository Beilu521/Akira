package app_test

// F02 验收:发布门槛以"证据 ID + 行号"核对模型实际读取范围 ——
// 快照存在但未读过的行、截断未展示的行、别的任务读过的行都不能引用。

import (
	"context"
	"strings"
	"testing"

	"akira-reference/internal/app"
	"akira-reference/internal/diagnosis"
	"akira-reference/internal/executor"
)

// scriptedExecutor 返回固定正文,模拟工具实际返回给模型的行。
type scriptedExecutor struct{ out string }

func (s scriptedExecutor) Run(ctx context.Context, argv []string) (string, error) { return s.out, nil }

const ledgerLog = `line-1 ok
line-2 ERROR no space left on device
line-3 ok
line-4 ERROR certificate expired
`

func ledgerTool(t *testing.T, returned string, maxOut int) (*executor.EvidenceActionsTool, string) {
	t.Helper()
	set := gateSet(t, ledgerLog)
	id := set.Items()[0].EvidenceID
	tool := executor.NewEvidenceActionsTool(scriptedExecutor{out: returned}, set, set.Root, "")
	if maxOut > 0 {
		tool.SetMaxOutput(maxOut)
	}
	_, err := tool.Execute(context.Background(),
		`{"action":"search_lines","evidence_id":"`+id+`","pattern":"ERROR","max_lines":10}`)
	if err != nil {
		t.Fatal(err)
	}
	return tool, id
}

func draftRef(id string, line int64) diagnosis.ReportDraft {
	return diagnosis.ReportDraft{
		Summary: "结论", RootCause: "根因", Severity: "P2",
		Evidence: []diagnosis.EvidenceRequest{{ID: id, StartLine: line, EndLine: line}},
		Actions:  []string{"处理"},
	}
}

func TestLedgerGateAllowsOnlyReadLines(t *testing.T) {
	set := gateSet(t, ledgerLog)
	id := set.Items()[0].EvidenceID
	tool := executor.NewEvidenceActionsTool(
		scriptedExecutor{out: "2:line-2 ERROR no space left on device"}, set, set.Root, "")
	if _, err := tool.Execute(context.Background(),
		`{"action":"search_lines","evidence_id":"`+id+`","pattern":"no space","max_lines":10}`); err != nil {
		t.Fatal(err)
	}
	if _, issues := app.ValidateReportForSetWithLedger(draftRef(id, 2), set, tool.Ledger()); len(issues) != 0 {
		t.Fatalf("read line should be citable: %v", issues)
	}
	if _, issues := app.ValidateReportForSetWithLedger(draftRef(id, 4), set, tool.Ledger()); len(issues) == 0 {
		t.Fatal("unread line must be rejected")
	}
}

func TestLedgerGateSameTextAtTwoPositions(t *testing.T) {
	// 快照里两处相同文本:只读第 2 行时,第 4 行的相同文本仍不可引用
	set := gateSet(t, "line-1 ok\nsame text A\nline-3 ok\nsame text A\n")
	id := set.Items()[0].EvidenceID
	tool := executor.NewEvidenceActionsTool(
		scriptedExecutor{out: "2:same text A"}, set, set.Root, "")
	if _, err := tool.Execute(context.Background(),
		`{"action":"search_lines","evidence_id":"`+id+`","pattern":"same text A","max_lines":1}`); err != nil {
		t.Fatal(err)
	}
	if _, issues := app.ValidateReportForSetWithLedger(draftRef(id, 2), set, tool.Ledger()); len(issues) != 0 {
		t.Fatalf("read position citable: %v", issues)
	}
	if _, issues := app.ValidateReportForSetWithLedger(draftRef(id, 4), set, tool.Ledger()); len(issues) == 0 {
		t.Fatal("same text at unread position must be rejected")
	}
}

func TestLedgerGateTruncatedLineNotVisible(t *testing.T) {
	set := gateSet(t, ledgerLog)
	id := set.Items()[0].EvidenceID
	tool := executor.NewEvidenceActionsTool(
		scriptedExecutor{out: "2:line-2 ERROR no space left on device\n4:line-4 ERROR certificate expired"},
		set, set.Root, "")
	tool.SetMaxOutput(40) // 截断到只含第一行
	if _, err := tool.Execute(context.Background(),
		`{"action":"search_lines","evidence_id":"`+id+`","pattern":"ERROR","max_lines":10}`); err != nil {
		t.Fatal(err)
	}
	if _, issues := app.ValidateReportForSetWithLedger(draftRef(id, 4), set, tool.Ledger()); len(issues) == 0 {
		t.Fatal("truncated-unshown line must not be citable")
	}
}

func TestLedgerGateCrossTaskIsolation(t *testing.T) {
	set := gateSet(t, ledgerLog)
	id := set.Items()[0].EvidenceID
	args := `{"action":"search_lines","evidence_id":"` + id + `","pattern":"ERROR","max_lines":10}`
	toolA := executor.NewEvidenceActionsTool(scriptedExecutor{out: "2:line-2 ERROR no space left on device"}, set, set.Root, "")
	toolB := executor.NewEvidenceActionsTool(scriptedExecutor{out: "4:line-4 ERROR certificate expired"}, set, set.Root, "")
	if _, err := toolA.Execute(context.Background(), args); err != nil {
		t.Fatal(err)
	}
	if _, err := toolB.Execute(context.Background(), args); err != nil {
		t.Fatal(err)
	}
	if _, issues := app.ValidateReportForSetWithLedger(draftRef(id, 2), set, toolB.Ledger()); len(issues) == 0 {
		t.Fatal("task A's line must not be citable from task B's ledger")
	}
	if _, issues := app.ValidateReportForSetWithLedger(draftRef(id, 4), set, toolB.Ledger()); len(issues) != 0 {
		t.Fatalf("task B's own line should be citable: %v", issues)
	}
}

func TestLedgerGateMetaActionsNotRecorded(t *testing.T) {
	set := gateSet(t, ledgerLog)
	id := set.Items()[0].EvidenceID
	tool := executor.NewEvidenceActionsTool(
		scriptedExecutor{out: "app.log\nmanifest.json"}, set, set.Root, "")
	if _, err := tool.Execute(context.Background(), `{"action":"list_evidence"}`); err != nil {
		t.Fatal(err)
	}
	if tool.Ledger().Len() != 0 {
		t.Fatal("meta action must not record evidence lines")
	}
	if _, issues := app.ValidateReportForSetWithLedger(draftRef(id, 2), set, tool.Ledger()); len(issues) == 0 {
		t.Fatal("line only seen via list_evidence must not be citable")
	}
}

func TestPublishGateRejectsUnreadReferenceOnMainPath(t *testing.T) {
	set := gateSet(t, ledgerLog)
	id := set.Items()[0].EvidenceID
	tool := executor.NewEvidenceActionsTool(scriptedExecutor{out: "1:line-1 ok"}, set, set.Root, "")
	if _, err := tool.Execute(context.Background(),
		`{"action":"search_lines","evidence_id":"`+id+`","pattern":"ok","max_lines":10}`); err != nil {
		t.Fatal(err)
	}
	res := diagnosis.Result{Draft: ptrDraft(draftRef(id, 4)), RawReply: "raw"}
	decision := app.PublishReportForSet(res, set, tool.Ledger())
	if decision.CanPublish {
		t.Fatal("unread reference must not publish")
	}
	if !strings.Contains(decision.Payload, "未读取") {
		t.Fatalf("review payload missing reason: %s", decision.Payload)
	}
}

func ptrDraft(d diagnosis.ReportDraft) *diagnosis.ReportDraft { return &d }
