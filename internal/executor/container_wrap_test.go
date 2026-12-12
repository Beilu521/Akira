package executor_test

// A03 验收:所有白名单动作统一走 Native/Docker 适配;
// Full 下每个动作(含 list_evidence)都带同一套容器隔离参数,非默认 CPU 生效。

import (
	"context"
	"strings"
	"testing"

	"akira-reference/internal/evidence"
	"akira-reference/internal/executor"
)

type captureExec struct {
	lastArgv []string
	out      string
}

func (c *captureExec) Run(ctx context.Context, argv []string) (string, error) {
	c.lastArgv = append([]string(nil), argv...)
	return c.out, nil
}

func wrapSet(t *testing.T) *evidence.Set {
	t.Helper()
	set, err := evidence.CaptureBytes("wrap", "app.log", []byte("line1 ok\nline2 ERROR no space\n"), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return set
}

func runAction(t *testing.T, tool *executor.EvidenceActionsTool, id, args string) []string {
	t.Helper()
	if _, err := tool.Execute(context.Background(), args); err != nil {
		t.Fatal(err)
	}
	return nil
}

func TestA03AllActionsWrappedInDockerWithCPUPolicy(t *testing.T) {
	set := wrapSet(t)
	id := set.Items()[0].EvidenceID
	d := executor.DockerExecutor{CPUs: "1.3"}
	scoped := executor.NewTaskScopedExecutor(d, "job-a03", 1)
	cap := &captureExec{out: "ok"}

	// 持有 ContainerPolicy 的执行器 + image → 统一容器包装
	tool := executor.NewEvidenceActionsToolWithPolicy(cap, set, set.Root, "img:a03", scoped)
	actions := []string{
		`{"action":"search_lines","evidence_id":"` + id + `","pattern":"ERROR","max_lines":5}`,
		`{"action":"tail_lines","evidence_id":"` + id + `","max_lines":5}`,
		`{"action":"count_lines","evidence_id":"` + id + `"}`,
		`{"action":"list_evidence"}`,
	}
	for _, a := range actions {
		runAction(t, tool, id, a)
		argv := cap.lastArgv
		if len(argv) == 0 || argv[0] != "run" {
			t.Fatalf("action %s not container-wrapped: %v", a, argv)
		}
		joined := strings.Join(argv, " ")
		for _, flag := range []string{"--network=none", "--read-only", "--cap-drop=ALL", "--user", "256m", "--cpus", "1.3", "/evidence:ro"} {
			if !strings.Contains(joined, flag) {
				t.Fatalf("action %s missing %q in argv: %v", a, flag, argv)
			}
		}
		// 取证命令体(image 之后)不得出现宿主路径;只有 -v 挂载参数允许快照根。
		cmdPart := ""
		for i, a := range argv {
			if a == "img:a03" && i+1 < len(argv) {
				cmdPart = strings.Join(argv[i+1:], " ")
				break
			}
		}
		if strings.Contains(cmdPart, set.Root) || strings.Contains(cmdPart, `C:\`) {
			t.Fatalf("host path leaked into container command body: %v", argv)
		}
	}
}

func TestA03LiteActionsUseNativeArgv(t *testing.T) {
	set := wrapSet(t)
	id := set.Items()[0].EvidenceID
	cap := &captureExec{out: "ok"}
	tool := executor.NewEvidenceActionsTool(cap, set, set.Root, "") // 无 image = Lite
	runAction(t, tool, id, `{"action":"search_lines","evidence_id":"`+id+`","pattern":"ERROR"}`)
	if len(cap.lastArgv) == 0 || cap.lastArgv[0] != "grep" {
		t.Fatalf("lite action should use native grep argv, got %v", cap.lastArgv)
	}
	if strings.Join(cap.lastArgv, " ")[:0] == "" && strings.Contains(strings.Join(cap.lastArgv, " "), "run") {
		t.Fatal("lite argv must not contain docker run")
	}
}

func TestA03UnknownActionRejected(t *testing.T) {
	set := wrapSet(t)
	cap := &captureExec{out: "ok"}
	tool := executor.NewEvidenceActionsTool(cap, set, set.Root, "")
	if _, err := tool.Execute(context.Background(), `{"action":"rm_rf","command":"delete"}`); err == nil {
		t.Fatal("unknown action must be rejected")
	}
}
