package runbook

// C03:运行前校验知识提示与可执行 Runbook 语料。

import (
	"strings"
	"testing"

	"akira-reference/internal/model"
)

func TestC03DefaultsPassValidation(t *testing.T) {
	if issues := Validate(Defaults()); len(issues) != 0 {
		t.Fatalf("built-in runbooks must be valid: %v", issues)
	}
}

func TestC03ValidationRules(t *testing.T) {
	cases := []struct {
		name string
		rbs  []*Runbook
		want string
	}{
		{"重复ID", []*Runbook{{ID: "x", Title: "A"}, {ID: "x", Title: "B"}}, "ID 重复"},
		{"缺Title", []*Runbook{{ID: "x", Guidance: "g"}}, "缺少 Title"},
		{"纯知识合法(有Guidance)", []*Runbook{{ID: "x", Title: "t", Guidance: "g"}}, ""},
		{"完全空条目", []*Runbook{{ID: "x", Title: "t"}}, "无 Steps"},
		{"非法动作", []*Runbook{{ID: "x", Title: "t", Steps: []Step{{Name: "s", Action: model.AllowedAction("rm_rf")}}}}, "非法动作"},
		{"坏pattern", []*Runbook{{ID: "x", Title: "t", Steps: []Step{{Name: "s", Action: model.ActionSearchLines, Pattern: "(?=x)"}}}}, "pattern 非法"},
		{"坏evidence正则", []*Runbook{{ID: "x", Title: "t", Steps: []Step{{Name: "s", Action: model.ActionTailLines, Evidence: "("}}}}, "evidence 正则非法"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			issues := Validate(tc.rbs)
			if tc.name == "纯知识合法(有Guidance)" {
				if len(issues) != 0 {
					t.Fatalf("knowledge-only runbook with Guidance should be valid: %v", issues)
				}
				return
			}
			joined := strings.Join(issues, "; ")
			if !strings.Contains(joined, tc.want) {
				t.Fatalf("want %q in issues, got %q", tc.want, joined)
			}
		})
	}
}
