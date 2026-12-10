package diagnosis

// 报告校验验收:必填/枚举/长度/证据存在性;伪造证据 → needs_review 问题清单。

import (
	"strings"
	"testing"
)

func validReport() Report {
	return Report{
		Summary:   "磁盘写满",
		RootCause: "应用写入持续报 no space",
		Severity:  "P2",
		Evidence:  []string{"ev-0000000000000001"},
		Actions:   []string{"清理过期数据"},
	}
}

func TestValidateReportPass(t *testing.T) {
	known := func(id string) bool { return id == "ev-0000000000000001" }
	if issues := ValidateReport(validReport(), known); len(issues) != 0 {
		t.Fatalf("unexpected issues: %v", issues)
	}
	if issues := ValidateReport(validReport(), nil); len(issues) != 0 {
		t.Fatalf("nil validator must skip existence check: %v", issues)
	}
}

func TestValidateReportForgedEvidence(t *testing.T) {
	r := validReport()
	r.Evidence = []string{"ev-forged0000000000"}
	issues := ValidateReport(r, func(id string) bool { return false })
	if len(issues) == 0 || !strings.Contains(strings.Join(issues, ";"), "未知证据") {
		t.Fatalf("forged evidence must be flagged: %v", issues)
	}
}

func TestValidateReportStructure(t *testing.T) {
	issues := ValidateReport(Report{Summary: "  "}, nil)
	joined := strings.Join(issues, ";")
	for _, want := range []string{"summary 为空", "root_cause 为空", "severity 非法"} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing issue %q in %v", want, issues)
		}
	}

	r := validReport()
	r.Severity = "critical"
	if issues := ValidateReport(r, nil); len(issues) == 0 {
		t.Fatal("non-enum severity must be flagged")
	}

	r = validReport()
	r.Summary = strings.Repeat("长", ReportLimits.Summary+1)
	if issues := ValidateReport(r, nil); len(issues) == 0 {
		t.Fatal("overlong summary must be flagged")
	}

	r = validReport()
	r.Evidence = []string{"", "ev-x"}
	issues = ValidateReport(r, nil)
	if len(issues) == 0 || !strings.Contains(strings.Join(issues, ";"), "evidence[0] 为空") {
		t.Fatalf("empty evidence entry must be flagged: %v", issues)
	}
}
