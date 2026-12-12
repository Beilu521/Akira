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
	"strings"
	"sync"
	"time"

	"akira-reference/internal/metrics"
)

// DockerExecutor 通过 docker run 一次性容器执行;MaxOut 为每路输出流式硬上限。
type DockerExecutor struct {
	MaxOut int64
	// Runner 覆盖容器运行时可执行文件(默认 docker);测试注入用
	Runner string
	// CPUs CPU 配额(如 "0.5");上限在配置层钳制;空取 DefaultCPUs
	CPUs string
	// cleanup 覆盖容器清理实现(默认 CleanupContainer);测试注入用
	cleanup func(runner, container, taskID string) error
}

// DefaultCPUs 默认 CPU 配额(保守固定值;不等于虚拟机隔离)。
const DefaultCPUs = "0.5"

// ContainerCPUs 实现 ContainerPolicy:暴露实际生效的 CPU 配额(A03)。
func (d DockerExecutor) ContainerCPUs() string {
	if d.CPUs == "" {
		return DefaultCPUs
	}
	return d.CPUs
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
	// CleanupError 清理失败原因(A04):空表示清理成功/无需清理/容器本就不存在。
	// 清理失败不改变主执行结果,但必须可追溯,不能静默丢失。
	CleanupError string
}

// ErrInspectFailed 表示清理前检查容器身份失败(服务断开/检查命令异常),
// 与"容器不存在"区分 —— 后者是幂等成功,前者必须留痕(A04)。
var ErrInspectFailed = errors.New("container inspect failed")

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
// 注入 --name/--label;超时、取消、输出洪水与异常退出均触发幂等清理
// (独立短 context + label 身份校验,不复用已取消的诊断 context)。
func (d DockerExecutor) RunTask(ctx context.Context, taskID string, args []string) (ExecResult, error) {
	runner := d.Runner
	if runner == "" {
		runner = "docker"
	}
	container := ContainerName(taskID)
	full := append([]string{runner}, BuildTaskArgs(taskID, container, args)...)
	start := time.Now()
	var cleanupOnce sync.Once
	var cleanupErr error
	cleanup := func() {
		cleanupOnce.Do(func() { cleanupErr = d.cleanupFor(runner)(container, taskID) })
	}
	stdout, stderr, err := runOnce(ctx, full, d.MaxOut, cleanup)
	res := ExecResult{
		Stdout:     stdout,
		Stderr:     stderr,
		DurationMS: time.Since(start).Milliseconds(),
		Container:  container,
	}
	// A04:清理错误必须随结果回传,不能静默丢弃。所有返回路径统一取值。
	finish := func() ExecResult {
		if cleanupErr != nil {
			res.CleanupError = cleanupErr.Error()
		}
		return res
	}
	if err == nil {
		return finish(), nil
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		res.ExitCode = ee.ExitCode()
		if isRunnerFailure(res.ExitCode) {
			cleanup() // 异常退出也清理,防 --rm 未生效的残留
			return finish(), &RunnerFailureError{Code: res.ExitCode}
		}
		return finish(), nil // 容器内命令的正常非零退出
	}
	cleanup() // 超时/取消/运行时错误 → 主动清理
	if ctx.Err() != nil {
		res.TimedOut = ctx.Err() == context.DeadlineExceeded
		return finish(), fmt.Errorf("forensic command killed by timeout: %w", ctx.Err())
	}
	return finish(), err
}

// cleanupFor 返回清理函数:测试可注入;默认独立 5s context + label 校验。
func (d DockerExecutor) cleanupFor(runner string) func(container, taskID string) error {
	cleanup := d.cleanup
	if cleanup == nil {
		cleanup = CleanupContainer
	}
	return func(container, taskID string) error {
		err := cleanup(runner, container, taskID)
		// B07:清理结果计数(有限标签),不把容器名/任务 ID 等高基数信息放进指标
		result := "ok"
		if err != nil {
			result = "failed"
		} else if cleanup == nil {
			result = "skipped"
		}
		metrics.PlatformContainerCleanupTotal.WithLabelValues(result).Inc()
		return err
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

// CleanupContainer 用独立短 context 清理本任务容器:
// 先 inspect 校验 akira.task label 与任务身份,匹配才 rm -f(不误删同名外物);
// 容器已不存在视为清理成功。
func CleanupContainer(runner, container, taskID string) error {
	cctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	inspect := exec.CommandContext(cctx, runner, "inspect",
		"--format", "{{.State.Running}}:{{index .Config.Labels \"akira.task\"}}", container)
	out, err := inspect.Output()
	if err != nil {
		// A04:inspect 失败不再一律当作"不存在"。只有明确报"无此容器"才是幂等成功;
		// 服务断开/检查命令异常返回 ErrInspectFailed,清理必须留痕。
		return classifyInspectError(err)
	}
	if !shouldRemoveContainer(string(out), taskID) {
		return fmt.Errorf("容器 %s 的任务标签不匹配,拒绝清理(疑似外物)", container)
	}
	rmCtx, rmCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer rmCancel()
	return exec.CommandContext(rmCtx, runner, "rm", "-f", container).Run()
}

// classifyInspectError 判定 inspect 失败语义(A04):
// "No such container"/"not found" → 容器本就不存在,幂等成功(nil);
// 其余(含超时/服务断开/未知退出)→ ErrInspectFailed,不静默吞掉。
func classifyInspectError(err error) error {
	if err == nil {
		return nil
	}
	msg := strings.ToLower(err.Error())
	if strings.Contains(msg, "no such container") || strings.Contains(msg, "not found") ||
		strings.Contains(msg, "no such object") {
		return nil
	}
	return fmt.Errorf("%w: %v", ErrInspectFailed, err)
}

// shouldRemoveContainer 解析 inspect 输出决定是否删除(纯函数,便于单测)。
func shouldRemoveContainer(inspectOut, taskID string) bool {
	s := strings.TrimSpace(inspectOut)
	idx := strings.LastIndex(s, ":")
	if idx < 0 {
		return false
	}
	return s[idx+1:] == taskID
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
// cpus 为 CPU 配额;非 root 用户、无网络、只读根为固定闸门,不允许运行时注入。
func DockerActionArgs(image, snapshotRoot, cpus string, actionArgv []string) []string {
	return append(buildIsolationArgs(snapshotRoot, image, cpus), actionArgv...)
}

// buildIsolationArgs 固定的容器隔离参数(与 SandboxExecTool 同源,不允许运行时注入)。
func buildIsolationArgs(snapshotRoot, image, cpus string) []string {
	if cpus == "" {
		cpus = DefaultCPUs
	}
	return []string{
		"run",
		"--rm",
		"--network=none",
		"--read-only",
		"--cap-drop=ALL",
		"--security-opt", "no-new-privileges",
		"--user", "65534:65534", // 非 root(任务4)
		"--memory", "256m",
		"--cpus", cpus,
		"--pids-limit", "64",
		"--tmpfs", "/tmp:rw,size=32m",
		"-v", snapshotRoot + ":/evidence:ro",
		image,
	}
}
