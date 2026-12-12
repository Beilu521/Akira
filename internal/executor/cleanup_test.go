package executor

// A04 验收:清理错误不丢失、inspect 失败分类型、取消后幂等清理且有边界 context。

import (
	"context"
	"errors"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestClassifyInspectError(t *testing.T) {
	cases := []struct {
		name    string
		err     error
		wantNil bool
	}{
		{"无此容器", errors.New("Error: No such container: akira-ev-x"), true},
		{"not found", errors.New("Error response from daemon: not found"), true},
		{"服务断开", errors.New("Cannot connect to the Docker daemon"), false},
		{"检查超时", context.DeadlineExceeded, false},
		{"未知退出", errors.New("exit status 125"), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := classifyInspectError(tc.err)
			if tc.wantNil {
				if got != nil {
					t.Fatalf("want idempotent success, got %v", got)
				}
			} else {
				if !errors.Is(got, ErrInspectFailed) {
					t.Fatalf("want ErrInspectFailed, got %v", got)
				}
			}
		})
	}
}

func TestRunTaskRecordsCleanupError(t *testing.T) {
	var calls atomic.Int32
	d := DockerExecutor{MaxOut: 8192, Runner: os.Args[0]}
	d.cleanup = func(runner, container, taskID string) error {
		calls.Add(1)
		return errors.New("rm failed: permission denied")
	}
	t.Setenv("AKIRA_TEST_CHILD", "flood")
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	res, err := d.RunTask(ctx, "job-a04-a1-s1", []string{"run", "--rm", "alpine", "flood"})
	if err == nil {
		t.Fatal("flood must fail")
	}
	if calls.Load() != 1 {
		t.Fatalf("cleanup calls=%d, want 1", calls.Load())
	}
	if !strings.Contains(res.CleanupError, "rm failed") {
		t.Fatalf("cleanup error not recorded: %+v", res)
	}
}

func TestRunTaskCleanupOnCancelIsOnce(t *testing.T) {
	var calls atomic.Int32
	d := DockerExecutor{Runner: os.Args[0]}
	d.cleanup = func(runner, container, taskID string) error {
		calls.Add(1)
		return nil
	}
	t.Setenv("AKIRA_TEST_CHILD", "flood")
	ctx, cancel := context.WithTimeout(context.Background(), 400*time.Millisecond)
	defer cancel()
	_, _ = d.RunTask(ctx, "job-a04-a2-s1", []string{"run", "--rm", "alpine", "flood"})
	if calls.Load() != 1 {
		t.Fatalf("cancel cleanup calls=%d, want exactly 1", calls.Load())
	}
}

func TestShouldRejectForeignContainer(t *testing.T) {
	if shouldRemoveContainer("false:other-task-s9", "job-a04-a1-s1") {
		t.Fatal("foreign task label must not be removed")
	}
	if !shouldRemoveContainer("false:job-a04-a1-s1", "job-a04-a1-s1") {
		t.Fatal("own exited container (Running=false) must still be removable")
	}
}
