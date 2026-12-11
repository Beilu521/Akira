package app_test

// 任务3 验收:任务级引擎隔离与 Full 容器路径映射。

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"akira-reference/internal/app"
	"akira-reference/internal/diagnosis"
	"akira-reference/internal/evidence"
	"akira-reference/internal/executor"
	"akira-reference/internal/model"
)

func captureSet(t *testing.T, dir, name, content string) *evidence.Set {
	t.Helper()
	set, err := evidence.CaptureBytes("test", name, []byte(content), dir)
	if err != nil {
		t.Fatal(err)
	}
	return set
}

// TestBuildJobEngineCrossTaskIsolation 任务 A 的引擎不能解析/引用任务 B 的证据。
func TestBuildJobEngineCrossTaskIsolation(t *testing.T) {
	dirA, dirB := t.TempDir(), t.TempDir()
	setA := captureSet(t, dirA, "app.log", "OOMKilled in task A\n")
	setB := captureSet(t, dirB, "app.log", "no space in task B\n")

	engA, err := app.BuildJobEngine(&diagnosis.Engine{}, model.Job{}, setA,
		executor.NativeExecutor{}, "")
	if err != nil {
		t.Fatal(err)
	}
	// A 的上下文只含 A 的 ID
	if strings.Contains(engA.ContextNote, setB.Items()[0].EvidenceID) {
		t.Fatal("context note leaked another task's evidence id")
	}
	// A 的解析器拒绝 B 的 ID
	if _, err := setA.ResolveID(setB.Items()[0].EvidenceID); err == nil {
		t.Fatal("task A must not resolve task B's evidence id")
	}
	// A 的工具拒绝引用 B 的证据
	toolA, _ := engA.Toolbox.Get("evidence_actions")
	if _, err := toolA.Execute(t.Context(), `{"action":"tail_lines","evidence_id":"`+setB.Items()[0].EvidenceID+`"}`); err == nil {
		t.Fatal("task A tool must reject task B evidence id")
	}
}

// TestBuildJobEngineDockerPathsFullArgv Full 模式 argv 只含 /evidence/<rel>,无宿主绝对路径。
func TestBuildJobEngineDockerPathsFullArgv(t *testing.T) {
	dir := t.TempDir()
	set := captureSet(t, dir, "oom-service.log", "OOMKilled out of memory\n")
	mock := &executor.MockExecutor{}
	eng, err := app.BuildJobEngine(&diagnosis.Engine{}, model.Job{}, set, mock, "alpine:3.20")
	if err != nil {
		t.Fatal(err)
	}
	tool, _ := eng.Toolbox.Get("evidence_actions")
	if _, err := tool.Execute(t.Context(), `{"action":"search_lines","evidence_id":"`+set.Items()[0].EvidenceID+`","pattern":"oom"}`); err != nil {
		t.Fatal(err)
	}
	if len(mock.Calls) == 0 {
		t.Fatal("docker path did not dispatch")
	}
	argv := strings.Join(mock.Calls[0], " ")
	joined := argv
	for _, gate := range []string{"--rm", "--network=none", "--read-only", "--cap-drop=ALL",
		"alpine:3.20", "/evidence/oom-service.log"} {
		if !strings.Contains(joined, gate) {
			t.Errorf("docker argv missing %q: %s", gate, joined)
		}
	}
	// 宿主绝对路径不得进入 argv(挂载声明除外)
	hostPath := filepath.Join(set.Root, "oom-service.log")
	if strings.Contains(strings.Join(mock.Calls[0], "\x00"), hostPath) {
		t.Fatalf("host absolute path leaked into argv: %s", joined)
	}
	_ = os.RemoveAll(set.Root)
}
