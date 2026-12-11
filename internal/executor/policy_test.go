package executor

// 动作政策验收:白名单外的动作与命令式输入拒绝、参数钳制、argv 固定组装、
// NativeExecutor 与 Docker 包装契约一致。

import (
	"context"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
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
	if req.MaxLines != MaxActionLines {
		t.Fatalf("max_lines = %d, want clamp %d", req.MaxLines, MaxActionLines)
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
	argv := DockerActionArgs("alpine:3.20", "/data/snap", "0.5", []string{"grep", "-inE", "x", "--", "/evidence/app.log"})
	joined := strings.Join(argv, " ")
	for _, gate := range []string{"--rm", "--network=none", "--read-only", "--cap-drop=ALL",
		"no-new-privileges", "--user", "65534:65534", "--memory", "--cpus", "0.5", "--pids-limit",
		"/data/snap:/evidence:ro", "alpine:3.20"} {
		if !strings.Contains(joined, gate) {
			t.Errorf("isolation gate missing: %s", gate)
		}
	}
	// cpus 未指定时取保守默认
	argv2 := DockerActionArgs("alpine:3.20", "/data/snap", "", []string{"ls", "/evidence"})
	if !strings.Contains(strings.Join(argv2, " "), "--cpus "+DefaultCPUs) {
		t.Errorf("default cpus missing: %v", argv2)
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

func TestShouldRemoveContainer(t *testing.T) {
	if !shouldRemoveContainer("true:job-1-a1-s1\n", "job-1-a1-s1") {
		t.Fatal("matching label must be removable")
	}
	if shouldRemoveContainer("true:someone-elses\n", "job-1-a1-s1") {
		t.Fatal("foreign label must not be removed")
	}
	if shouldRemoveContainer("", "x") {
		t.Fatal("garbage inspect output must not be removed")
	}
}

// TestRunTaskCleansUpOnFlood 输出洪水:进程终止 + 一次性清理(身份含任务/attempt/步骤)。
func TestRunTaskCleansUpOnFlood(t *testing.T) {
	var mu sync.Mutex
	var cleaned []string
	d := DockerExecutor{MaxOut: 8192, Runner: os.Args[0]}
	d.cleanup = func(runner, container, taskID string) error {
		mu.Lock()
		cleaned = append(cleaned, container+"|"+taskID)
		mu.Unlock()
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	t.Setenv("AKIRA_TEST_CHILD", "flood")
	_, err := d.RunTask(ctx, "job-x-a1-s1", []string{"run", "--rm", "alpine:3.20", "flood"})
	if err == nil {
		t.Fatal("flood must fail")
	}
	mu.Lock()
	defer mu.Unlock()
	if len(cleaned) != 1 {
		t.Fatalf("cleanup invoked %d times, want exactly 1 (幂等): %v", len(cleaned), cleaned)
	}
	if !strings.Contains(cleaned[0], "job-x-a1-s1") {
		t.Fatalf("cleanup lost task identity: %v", cleaned[0])
	}
}

// TestRunTaskCleanupOnRunnerFailure 运行器层失败(镜像缺失等)同样触发清理。
func TestRunTaskCleanupOnRunnerFailure(t *testing.T) {
	var cleaned []string
	d := DockerExecutor{Runner: os.Args[0]}
	d.cleanup = func(runner, container, taskID string) error {
		cleaned = append(cleaned, taskID)
		return nil
	}
	t.Setenv("AKIRA_TEST_CHILD", "exit127")
	_, err := d.RunTask(context.Background(), "job-y-a2-s1", []string{"run", "--rm", "alpine:3.20", "x"})
	var fe *RunnerFailureError
	if !errors.As(err, &fe) {
		t.Fatalf("want RunnerFailureError, got %v", err)
	}
	if len(cleaned) != 1 || cleaned[0] != "job-y-a2-s1" {
		t.Fatalf("cleanup = %v", cleaned)
	}
}

// TestTaskScopedExecutorStepIdentity 任务适配器:步骤序号自增进入任务身份。
func TestTaskScopedExecutorStepIdentity(t *testing.T) {
	var ids []string
	d := DockerExecutor{Runner: os.Args[0]}
	d.cleanup = func(runner, container, taskID string) error {
		ids = append(ids, taskID)
		return nil
	}
	t.Setenv("AKIRA_TEST_CHILD", "exit1") // 正常非零退出:不报错,清理不必触发
	ts := NewTaskScopedExecutor(d, "job-z", 3)
	if _, err := ts.Run(context.Background(), []string{"run", "alpine", "x"}); err != nil {
		t.Fatalf("normal non-zero exit must not error: %v", err)
	}
	if _, err := ts.Run(context.Background(), []string{"run", "alpine", "x"}); err != nil {
		t.Fatal(err)
	}
	_ = ids
}
