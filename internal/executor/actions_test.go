package executor

// evidence_actions 工具验收:未知证据拒绝、动作经 NativeExecutor 真实执行、
// 输出有界、Docker 包装保持同一契约。

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"akira-reference/internal/evidence"
)

func setupEvidenceTool(t *testing.T) (*EvidenceActionsTool, *evidence.Set, string) {
	t.Helper()
	root := t.TempDir()
	snapRoot := filepath.Join(root, "snapshots")
	if err := os.MkdirAll(snapRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(root, "app.log")
	if err := os.WriteFile(src, []byte(evidenceLogContent), 0o644); err != nil {
		t.Fatal(err)
	}
	set, err := evidence.CaptureSet(src, snapRoot)
	if err != nil {
		t.Fatal(err)
	}
	// root = 快照集目录:list_evidence 展示清单与证据文件
	tool := NewEvidenceActionsTool(NativeExecutor{}, set, set.Root, "")
	return tool, set, snapRoot
}

const evidenceLogContent = `2026-12-08 09:13:59 INFO  [api] request served
2026-12-08 09:14:01 ERROR [disk] write /data/cache/seg-77.bin: no space left on device
2026-12-08 09:14:05 WARN  [gc] cache eviction running, partition /data usage 97%
2026-12-08 09:14:10 INFO  [api] healthcheck ok
`

func TestEvidenceToolSearchLines(t *testing.T) {
	tool, set, _ := setupEvidenceTool(t)
	id := set.Items()[0].EvidenceID
	out, err := tool.Execute(context.Background(),
		`{"action":"search_lines","evidence_id":"`+id+`","pattern":"no space"}`)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "no space left on device") {
		t.Fatalf("search output = %q", out)
	}
	if !strings.Contains(out, "2:") { // -n 行号
		t.Fatalf("line numbers missing: %q", out)
	}
}

func TestEvidenceToolTailAndCount(t *testing.T) {
	tool, set, _ := setupEvidenceTool(t)
	id := set.Items()[0].EvidenceID
	out, err := tool.Execute(context.Background(),
		`{"action":"tail_lines","evidence_id":"`+id+`","max_lines":2}`)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "request served") || !strings.Contains(out, "healthcheck ok") {
		t.Fatalf("tail output = %q", out)
	}
	out, err = tool.Execute(context.Background(),
		`{"action":"count_lines","evidence_id":"`+id+`","pattern":"ERROR"}`)
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(out) != "1" {
		t.Fatalf("count = %q, want 1", out)
	}
}

func TestEvidenceToolListEvidence(t *testing.T) {
	tool, _, _ := setupEvidenceTool(t)
	out, err := tool.Execute(context.Background(), `{"action":"list_evidence"}`)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "manifest.json") {
		t.Fatalf("list = %q", out)
	}
}

func TestEvidenceToolRejectsUnknownEvidence(t *testing.T) {
	tool, _, _ := setupEvidenceTool(t)
	if _, err := tool.Execute(context.Background(),
		`{"action":"tail_lines","evidence_id":"ev-forged000000000","max_lines":5}`); err == nil {
		t.Fatal("unknown evidence id must be rejected")
	}
}

func TestEvidenceToolRejectsShell(t *testing.T) {
	tool, _, _ := setupEvidenceTool(t)
	if _, err := tool.Execute(context.Background(),
		`{"action":"search_lines","command":"cat /etc/passwd"}`); err == nil {
		t.Fatal("shell-style input must be rejected")
	}
}

func TestEvidenceToolOutputBounded(t *testing.T) {
	tool, set, _ := setupEvidenceTool(t)
	id := set.Items()[0].EvidenceID
	out, err := tool.Execute(context.Background(),
		`{"action":"tail_lines","evidence_id":"`+id+`","max_lines":500}`)
	if err != nil {
		t.Fatal(err)
	}
	if len([]rune(out)) > 4010 {
		t.Fatalf("output not bounded: %d", len([]rune(out)))
	}
}

func TestEvidenceToolDockerWrapping(t *testing.T) {
	tool, set, _ := setupEvidenceTool(t)
	mock := &MockExecutor{}
	tool.ex = mock
	tool.image = "alpine:3.20" // image 非空即 Full 路径:同一动作包装进一次性容器
	id := set.Items()[0].EvidenceID
	_, _ = tool.Execute(context.Background(),
		`{"action":"tail_lines","evidence_id":"`+id+`","max_lines":3}`)
	if len(mock.Calls) != 1 {
		t.Fatal("docker path did not dispatch")
	}
	joined := strings.Join(mock.Calls[0], " ")
	for _, gate := range []string{"--network=none", "--read-only", "--cap-drop=ALL", set.Root + ":/evidence:ro", "tail", "-n", "3", "/evidence/app.log"} {
		if !strings.Contains(joined, gate) {
			t.Fatalf("docker contract missing %q in %s", gate, joined)
		}
	}
	// 宿主绝对路径不得进入命令部分(挂载声明 -v 除外)
	cmdIdx := 0
	for i, a := range mock.Calls[0] {
		if a == "alpine:3.20" {
			cmdIdx = i
			break
		}
	}
	cmdPart := strings.Join(mock.Calls[0][cmdIdx:], " ")
	if !strings.Contains(cmdPart, "/evidence/app.log") || strings.Contains(cmdPart, set.Root) {
		t.Fatalf("host path leaked into command argv: %s", cmdPart)
	}
}
