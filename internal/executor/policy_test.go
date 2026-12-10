package executor

// 动作政策验收:白名单外的动作与命令式输入拒绝、参数钳制、argv 固定组装、
// NativeExecutor 与 Docker 包装契约一致。

import (
	"strings"
	"testing"
)

func TestParseActionRequestWhitelist(t *testing.T) {
	good := []string{
		`{"action":"search_lines","evidence_id":"ev-abc","pattern":"no space","max_lines":50}`,
		`{"action":"tail_lines","evidence_id":"ev-abc","max_lines":5}`,
		`{"action":"count_lines","evidence_id":"ev-abc","pattern":"error"}`,
		`{"action":"count_lines","evidence_id":"ev-abc"}`,
		`{"action":"list_evidence"}`,
	}
	for _, args := range good {
		if _, err := ParseActionRequest(args); err != nil {
			t.Errorf("valid request rejected: %s -> %v", args, err)
		}
	}
}

// 任意 shell 拒绝:任何形式的命令式字段/非白名单动作一律拒绝。
func TestParseActionRequestRejectsShell(t *testing.T) {
	bad := []string{
		`{"action":"run_command","command":"cat /etc/passwd"}`,
		`{"action":"search_lines","command":"rm -rf /"}`,
		`{"action":"search_lines","shell":"sh -c 'x'"}`,
		`{"action":"search_lines","argv":["rm","-rf","/"]}`,
		`{"action":"exec","cmd":"id"}`,
		`{"action":"unknown_action"}`,
		`{bad json}`,
	}
	for _, args := range bad {
		if _, err := ParseActionRequest(args); err == nil {
			t.Errorf("dangerous input accepted: %s", args)
		}
	}
}

func TestParseActionRequestClampsParams(t *testing.T) {
	req, err := ParseActionRequest(`{"action":"tail_lines","evidence_id":"ev-x","max_lines":100000}`)
	if err != nil {
		t.Fatal(err)
	}
	if req.MaxLines != maxActionLines {
		t.Fatalf("max_lines = %d, want clamp %d", req.MaxLines, maxActionLines)
	}
	req, err = ParseActionRequest(`{"action":"search_lines","pattern":"` + strings.Repeat("a", 300) + `"}`)
	if err == nil {
		t.Fatal("overlong pattern must be rejected")
	}
}

func TestBuildActionArgvFixed(t *testing.T) {
	req, _ := ParseActionRequest(`{"action":"search_lines","pattern":"no space","max_lines":10}`)
	argv := BuildActionArgv(req, "/snap/app.log")
	want := []string{"grep", "-inE", "no space", "--", "/snap/app.log"}
	if strings.Join(argv, " ") != strings.Join(want, " ") {
		t.Fatalf("argv = %v, want %v", argv, want)
	}
	req, _ = ParseActionRequest(`{"action":"tail_lines","evidence_id":"ev-x","max_lines":3}`)
	argv = BuildActionArgv(req, "/snap/app.log")
	if !strings.Contains(strings.Join(argv, " "), "tail -n 3 /snap/app.log") {
		t.Fatalf("tail argv = %v", argv)
	}
	// 模型给的 pattern 原样作为单参数传递(逐元素 exec,无 shell 拼接)
	req, _ = ParseActionRequest(`{"action":"search_lines","pattern":"a; rm -rf /"}`)
	argv = BuildActionArgv(req, "/snap/app.log")
	if len(argv) != 5 || argv[2] != "a; rm -rf /" {
		t.Fatalf("pattern must stay a single argv element: %v", argv)
	}
}

func TestDockerActionArgsIsolation(t *testing.T) {
	argv := DockerActionArgs("alpine:3.20", "/data/snap", []string{"grep", "-inE", "x", "--", "/evidence/app.log"})
	joined := strings.Join(argv, " ")
	for _, gate := range []string{"--rm", "--network=none", "--read-only", "--cap-drop=ALL",
		"no-new-privileges", "--memory", "--pids-limit", "/data/snap:/evidence:ro", "alpine:3.20"} {
		if !strings.Contains(joined, gate) {
			t.Errorf("isolation gate missing: %s", gate)
		}
	}
}

func TestBuildTaskArgsAndContainerName(t *testing.T) {
	name := ContainerName("job-abc/123")
	if name != "akira-ev-job-abc-123" {
		t.Fatalf("container name = %q", name)
	}
	args := BuildTaskArgs("job-1", name, []string{"run", "--rm", "alpine", "sh", "-c", "ls"})
	joined := strings.Join(args, " ")
	if !strings.Contains(joined, "--name "+name) || !strings.Contains(joined, "--label akira.task=job-1") {
		t.Fatalf("task identity not injected: %v", args)
	}
}

func TestRunTaskCleanupOnFlood(t *testing.T) {
	var cleaned []string
	d := DockerExecutor{
		MaxOut: 8192,
		Runner: "", // docker(本机可能无 docker,洪水路径不需要真正执行清理命令)
	}
	d.cleanup = func(runner, container string) error {
		cleaned = append(cleaned, container)
		return nil
	}
	// 注入 cleanup 后仍走 Runner 默认 docker → 本机无 docker 时 exec 失败,不走洪水路径。
	// 这里直接验证 cleanupFor 装配与 BuildTaskArgs;洪水清理由 executor_test 的进程级测试覆盖 Run 路径。
	c := d.cleanupFor("docker", "akira-ev-x")
	if c == nil {
		t.Fatal("cleanup func missing")
	}
	c()
	if len(cleaned) != 1 || cleaned[0] != "akira-ev-x" {
		t.Fatalf("cleanup not invoked: %v", cleaned)
	}
}
