package app_test

// 任务5 验收:报告成功建立在本任务证据上(ValidateReportForSet + 草稿协议)。

import (
	"os"
	"strings"
	"sync"
	"testing"

	"akira-reference/internal/app"
	"akira-reference/internal/diagnosis"
	"akira-reference/internal/evidence"
)

func gateSet(t *testing.T, content string) *evidence.Set {
	t.Helper()
	set, err := evidence.CaptureBytes("test", "app.log", []byte(content), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return set
}

const gateLog = `line-1 ok
line-2 write failed: no space left on device
line-3 ok
`

func validDraft(id string) diagnosis.ReportDraft {
	return diagnosis.ReportDraft{
		Summary: "磁盘写满", RootCause: "写入持续失败", Severity: "P2",
		Evidence: []diagnosis.EvidenceRequest{{ID: id, StartLine: 2, EndLine: 2}},
		Actions:  []string{"清理过期数据"},
	}
}

func TestGateValidDraftProducesVerifiedRef(t *testing.T) {
	set := gateSet(t, gateLog)
	id := set.Items()[0].EvidenceID
	v2, issues := app.ValidateReportForSet(validDraft(id), set)
	if len(issues) != 0 {
		t.Fatalf("unexpected issues: %v", issues)
	}
	if v2.SchemaVersion != 2 || len(v2.Evidence) != 1 {
		t.Fatalf("v2 = %+v", v2)
	}
	ref := v2.Evidence[0]
	if ref.SnapshotID != set.ID || !strings.Contains(ref.Excerpt, "no space") {
		t.Fatalf("ref = %+v", ref)
	}
	// 摘录可由保存字节重新生成
	if err := set.Verify(ref); err != nil {
		t.Fatalf("ref not reproducible: %v", err)
	}
}

func TestGateRejectsBadReferences(t *testing.T) {
	setA := gateSet(t, gateLog)
	setB := gateSet(t, gateLog+"\nextra line to differ\n")
	idA := setA.Items()[0].EvidenceID

	cases := []struct {
		name string
		d    diagnosis.ReportDraft
	}{
		{"未知ID", diagnosis.ReportDraft{Summary: "x", RootCause: "y", Severity: "P2",
			Evidence: []diagnosis.EvidenceRequest{{ID: "ev-00000000000000ff", StartLine: 1, EndLine: 1}}, Actions: []string{"a"}}},
		{"其他快照ID", diagnosis.ReportDraft{Summary: "x", RootCause: "y", Severity: "P2",
			Evidence: []diagnosis.EvidenceRequest{{ID: setB.Items()[0].EvidenceID, StartLine: 1, EndLine: 1}}, Actions: []string{"a"}}},
		{"越界行号", diagnosis.ReportDraft{Summary: "x", RootCause: "y", Severity: "P2",
			Evidence: []diagnosis.EvidenceRequest{{ID: idA, StartLine: 1, EndLine: 99}}, Actions: []string{"a"}}},
		{"空证据", diagnosis.ReportDraft{Summary: "x", RootCause: "y", Severity: "P2", Actions: []string{"a"}}},
		{"非法severity", diagnosis.ReportDraft{Summary: "x", RootCause: "y", Severity: "critical",
			Evidence: []diagnosis.EvidenceRequest{{ID: idA, StartLine: 2, EndLine: 2}}, Actions: []string{"a"}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, issues := app.ValidateReportForSet(tc.d, setA)
			if len(issues) == 0 {
				t.Fatalf("%s must produce issues", tc.name)
			}
		})
	}

	// 篡改快照内容后,原本有效的引用必须失败
	ref, err := setA.MakeRef(idA, 2, 2)
	if err != nil {
		t.Fatal(err)
	}
	path, _, _ := setA.Resolve(idA)
	if err := os.WriteFile(path, []byte("tampered\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	v2, issues := app.ValidateReportForSet(validDraft(idA), setA)
	_ = v2
	if len(issues) == 0 {
		t.Fatal("tampered snapshot must fail validation")
	}
	_ = ref
}

// TestGateInvalidJSONNotDraft 无效 JSON / 自由文本:不产出草稿,走旧链路 needs_review。
func TestGateInvalidJSONNotDraft(t *testing.T) {
	for _, raw := range []string{"我觉得是磁盘满了", `{"summary":"x","evidence":["string-evidence"]}`, `{`} {
		if d := diagnosis.ParseReportDraft(raw); d != nil {
			t.Fatalf("input %q must not parse as draft", raw)
		}
	}
	// 有效草稿可解析
	if d := diagnosis.ParseReportDraft(`{"summary":"s","evidence":[{"id":"ev-00000000000000aa","start_line":1,"end_line":1}]}`); d == nil {
		t.Fatal("valid draft must parse")
	}
}

// TestGateConcurrency 并发校验互不影响。
func TestGateConcurrency(t *testing.T) {
	sets := make([]*evidence.Set, 8)
	for i := range sets {
		sets[i] = gateSet(t, gateLog)
	}
	var wg sync.WaitGroup
	errCh := make(chan error, len(sets))
	for _, s := range sets {
		s := s
		wg.Add(1)
		go func() {
			defer wg.Done()
			v2, issues := app.ValidateReportForSet(validDraft(s.Items()[0].EvidenceID), s)
			if len(issues) != 0 || v2.SchemaVersion != 2 {
				errCh <- os.ErrInvalid
			}
		}()
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		if err != nil {
			t.Fatal(err)
		}
	}
}
