package executor

// Docker 路径:一次性容器 + 容器级清理(手册 §8.4)。
// - 容器名/标签携带任务 ID;超时与取消用独立短 context 清理,不复用已取消的诊断 context
// - RunTask 返回结构化 ExecResult(stdout/stderr/exit_code/timed_out/truncated/duration/container)
// - Run 保持 Executor 接口契约(合并输出字符串),供既有沙箱工具与测试使用

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"time"
)

// DockerExecutor 通过 docker run 一次性容器执行;MaxOut 为每路输出流式硬上限。
type DockerExecutor struct {
	MaxOut int64
	// Runner 覆盖容器运行时可执行文件(默认 docker);测试注入用
	Runner string
	// cleanup 覆盖容器清理实现(默认 CleanupContainer);测试注入用
	cleanup func(runner, container string) error
}

// ExecResult 是结构化执行结果(手册 §7.10 目标契约)。
type ExecResult struct {
	Stdout     string
	Stderr     string
	ExitCode   int
	TimedOut   bool
	Truncated  bool
	DurationMS int64
	Container  string // 容器名(带任务 ID,可追溯)
}

// Run 按 Executor 契约执行 argv(argv[0] 为容器运行时或任意进程):
// 容器内命令的正常非零退出不报错但标注退出码;运行器层失败标记 RunnerFailureError。
func (d DockerExecutor) Run(ctx context.Context, argv []string) (string, error) {
	stdout, stderr, err := runOnce(ctx, argv, d.MaxOut, nil)
	combined := combineParts(stdout, stderr)
	if err == nil {
		return combined, nil
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		code := ee.ExitCode()
		if isRunnerFailure(code) {
			return combined, &RunnerFailureError{Code: code}
		}
		return combined + fmt.Sprintf("\n[command exit code: %d]", code), nil
	}
	return combined, err
}

// RunTask 以任务身份执行 args(docker 参数,不含运行时名):
// 注入 --name/--label,并在超时/取消/输出洪水后用独立短 context 清理本任务容器。
func (d DockerExecutor) RunTask(ctx context.Context, taskID string, args []string) (ExecResult, error) {
	runner := d.Runner
	if runner == "" {
		runner = "docker"
	}
	container := ContainerName(taskID)
	full := append([]string{runner}, BuildTaskArgs(taskID, container, args)...)
	start := time.Now()
	stdout, stderr, err := runOnce(ctx, full, d.MaxOut, d.cleanupFor(runner, container))
	res := ExecResult{
		Stdout:     stdout,
		Stderr:     stderr,
		DurationMS: time.Since(start).Milliseconds(),
		Container:  container,
	}
	if err == nil {
		return res, nil
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		res.ExitCode = ee.ExitCode()
		if isRunnerFailure(res.ExitCode) {
			return res, &RunnerFailureError{Code: res.ExitCode}
		}
		return res, nil // 容器内命令的正常非零退出
	}
	if ctx.Err() != nil {
		res.TimedOut = ctx.Err() == context.DeadlineExceeded
		return res, fmt.Errorf("forensic command killed by timeout: %w", ctx.Err())
	}
	if stdout == "" && stderr == "" && err != nil {
		return res, err
	}
	return res, err
}

// cleanupFor 返回清理函数:测试可注入;默认独立 5s context 执行 rm -f。
func (d DockerExecutor) cleanupFor(runner, container string) func() {
	cleanup := d.cleanup
	if cleanup == nil {
		cleanup = CleanupContainer
	}
	return func() {
		_ = cleanup(runner, container) // 清理失败仅记录在容器名可追溯性上,不掩盖原始错误
	}
}

// runOnce 执行 argv 并流式限长捕获;onFlood 在输出洪水触发终止时被调用(可空)。
func runOnce(ctx context.Context, argv []string, limit int64, onFlood func()) (string, string, error) {
	if limit <= 0 {
		limit = DefaultOutputLimit
	}
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	wOut := &limitWriter{max: limit, cmd: cmd, onKill: onFlood}
	wErr := &limitWriter{max: limit, cmd: cmd, onKill: onFlood}
	cmd.Stdout, cmd.Stderr = wOut, wErr
	if err := cmd.Run(); err != nil {
		if wOut.killed || wErr.killed {
			return wOut.buf.String(), wErr.buf.String(), fmt.Errorf("%w (limit %d bytes/stream)", ErrOutputFlood, limit)
		}
		if ctx.Err() != nil {
			return wOut.buf.String(), wErr.buf.String(), fmt.Errorf("forensic command killed by timeout: %w", ctx.Err())
		}
		return wOut.buf.String(), wErr.buf.String(), err
	}
	return wOut.buf.String(), wErr.buf.String(), nil
}

// CleanupContainer 用独立短 context 强制删除容器 —— 不复用已取消的诊断 context。
func CleanupContainer(runner, container string) error {
	cctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return exec.CommandContext(cctx, runner, "rm", "-f", container).Run()
}

// ContainerName 生成可追溯的容器名;taskID 需为 [0-9a-zA-Z-]。
func ContainerName(taskID string) string {
	safe := make([]rune, 0, len(taskID))
	for _, r := range taskID {
		switch {
		case r >= '0' && r <= '9', r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r == '-':
			safe = append(safe, r)
		default:
			safe = append(safe, '-')
		}
	}
	return "akira-ev-" + string(safe)
}

// BuildTaskArgs 注入容器名与任务标签;args 应为 docker run 及其后的完整参数。
func BuildTaskArgs(taskID, container string, args []string) []string {
	out := make([]string, 0, len(args)+4)
	inserted := false
	for _, a := range args {
		out = append(out, a)
		if !inserted && a == "run" {
			out = append(out, "--name", container, "--label", "akira.task="+taskID)
			inserted = true
		}
	}
	return out
}

// DockerActionArgs 把白名单动作 argv 包装为一次性容器执行参数(只读挂载证据快照根)。
func DockerActionArgs(image, snapshotRoot string, actionArgv []string) []string {
	base := buildIsolationArgs(snapshotRoot, image)
	return append(base, actionArgv...)
}

// buildIsolationArgs 固定的容器隔离参数(与 SandboxExecTool 同源,不允许运行时注入)。
func buildIsolationArgs(snapshotRoot, image string) []string {
	return []string{
		"run",
		"--rm",
		"--network=none",
		"--read-only",
		"--cap-drop=ALL",
		"--security-opt", "no-new-privileges",
		"--memory", "256m",
		"--pids-limit", "64",
		"--tmpfs", "/tmp:rw,size=32m",
		"-v", snapshotRoot + ":/evidence:ro",
		image,
	}
}
