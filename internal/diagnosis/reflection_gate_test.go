package diagnosis

// C01:只有可补足的证据缺项才触发反思补证;基础设施失败交调度重试,不发明新命令。

import "testing"

func TestC01InfrastructureFailureNotReflected(t *testing.T) {
	results := []planStepResult{
		{name: "scan", command: "search_lines", err: "evidence action failed: sandbox runner failed (exit 125)", infraErr: true},
		{name: "tail", command: "tail_lines", err: "evidence action failed: sandbox runner failed (exit 125)", infraErr: true},
	}
	refl := AssessRound(results)
	if refl == nil || refl.FailureKind != ReflectInfrastructure {
		t.Fatalf("infrastructure failure must be classified, got %+v", refl)
	}
	if len(refl.NextChecks) == 0 || refl.NextChecks[0] != "交调度层重试,不新增取证动作" {
		t.Fatalf("must not invent new commands: %+v", refl.NextChecks)
	}
}

func TestC01EvidenceGapStillReflected(t *testing.T) {
	results := []planStepResult{
		{name: "scan", command: "search_lines pattern=totally-absent", output: ""},
		{name: "tail", command: "tail_lines max_lines=1", output: ""},
	}
	refl := AssessRound(results)
	if refl == nil || refl.FailureKind != ReflectNoMatch {
		t.Fatalf("empty evidence must produce no_match reflection, got %+v", refl)
	}
	if len(refl.NextChecks) == 0 {
		t.Fatal("must suggest a bounded next check")
	}
}

func TestC01EnoughEvidenceNoReflection(t *testing.T) {
	results := []planStepResult{
		{name: "scan", command: "search_lines", output: "2:ERROR OOMKilled"},
		{name: "list", command: "list_evidence", output: "app.log"},
	}
	if refl := AssessRound(results); refl != nil {
		t.Fatalf("non-empty evidence must not trigger reflection: %+v", refl)
	}
}
