package executor

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
)

// ---------- 执行器抽象 ----------

// Executor 封装容器命令行的实际调用。抽接口使测试与冒烟可注入 Mock,
// 未来替换 podman / k8s Job 执行器时闸门逻辑不变。
type Executor interface {
	Run(ctx context.Context, argv []string) (string, error)
}

// DockerExecutor 通过 docker run 一次性容器执行取证命令;MaxOut 为每路输出硬上限。
// 逐元素传参给 exec,不经 shell 拼接,注入面收敛于 sh -c 字符串。
type DockerExecutor struct {
	MaxOut int64
}

// DefaultOutputLimit 是每路输出( stdout/stderr 各自计)的流式硬上限。
const DefaultOutputLimit int64 = 64 << 10

// ErrOutputFlood 表示输出超过捕获上限,进程已被终止;证据不完整,非重试错误。
var ErrOutputFlood = errors.New("output exceeded capture limit, process terminated")

// RunnerFailureError 标记运行器层失败:docker run 自身/镜像/可执行文件问题,
// 与容器内命令的业务性非零退出(如 grep 无匹配)语义不同,上层依赖它触发 replan。
type RunnerFailureError struct{ Code int }

func (e *RunnerFailureError) Error() string {
	return fmt.Sprintf("sandbox runner failed (exit %d): docker/image/exec-level failure", e.Code)
}

// isRunnerFailure 判断退出码是否属于运行器层失败:
// 125 docker run 自身失败;126 命令不可执行;127 命令不存在。
func isRunnerFailure(code int) bool {
	return code == 125 || code == 126 || code == 127
}

// limitWriter 是流式硬上限缓冲:写满即丢弃后续字节并终止进程,
// 保证宿主内存不随容器输出洪水增长(闸门 3 前置,替换无界 bytes.Buffer)。
type limitWriter struct {
	max    int64
	n      int64
	buf    bytes.Buffer
	cmd    *exec.Cmd
	killed bool
}

func (w *limitWriter) Write(p []byte) (int, error) {
	if w.n >= w.max {
		w.terminate()
		return len(p), nil
	}
	remain := w.max - w.n
	chunk := p
	if int64(len(chunk)) > remain {
		chunk = chunk[:remain]
	}
	w.buf.Write(chunk)
	w.n += int64(len(chunk))
	if w.n >= w.max {
		w.terminate() // 达到上限即终止,不再吸收任何后续输出
	}
	return len(p), nil
}

func (w *limitWriter) terminate() {
	if !w.killed && w.cmd.Process != nil {
		w.killed = true
		_ = w.cmd.Process.Kill()
	}
}

func combineOut(wOut, wErr *limitWriter) string {
	out := wOut.buf.String()
	if wErr.buf.Len() > 0 {
		out += "\n[stderr] " + wErr.buf.String()
	}
	return out
}

func (d DockerExecutor) Run(ctx context.Context, argv []string) (string, error) {
	limit := d.MaxOut
	if limit <= 0 {
		limit = DefaultOutputLimit
	}
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	wOut := &limitWriter{max: limit, cmd: cmd}
	wErr := &limitWriter{max: limit, cmd: cmd}
	cmd.Stdout, cmd.Stderr = wOut, wErr
	if err := cmd.Run(); err != nil {
		if wOut.killed || wErr.killed {
			return combineOut(wOut, wErr), fmt.Errorf("%w (limit %d bytes/stream)", ErrOutputFlood, limit)
		}
		if ctx.Err() != nil {
			return combineOut(wOut, wErr), fmt.Errorf("forensic command killed by timeout: %w", ctx.Err())
		}
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			code := ee.ExitCode()
			if isRunnerFailure(code) {
				return combineOut(wOut, wErr), &RunnerFailureError{Code: code}
			}
			// 容器内命令的正常非零退出:不是失败,但退出码是证据的一部分,显式标注。
			return combineOut(wOut, wErr) + fmt.Sprintf("\n[command exit code: %d]", code), nil
		}
		return combineOut(wOut, wErr), err
	}
	return combineOut(wOut, wErr), nil
}

// MockExecutor 记录每次 argv 供测试断言闸门 2 参数,返回剧本化输出。
type MockExecutor struct {
	Calls [][]string
}

func (m *MockExecutor) Run(ctx context.Context, argv []string) (string, error) {
	m.Calls = append(m.Calls, argv)
	if argvContains(argv, "/evidence/app.log") {
		return mockGrepOutput, nil
	}
	return "(mock) command executed, no output", nil
}

func argvContains(argv []string, s string) bool {
	for _, a := range argv {
		if strings.Contains(a, s) {
			return true
		}
	}
	return false
}

// mockGrepOutput 与 examples/diagnosis/evidence/app.log 同剧本,供无 Docker 冒烟。
const mockGrepOutput = `app.log: 3:2026-12-08 09:13:59 INFO  [api] request served
app.log:12:2026-12-08 09:14:01 ERROR [disk] write /data/cache/seg-77.bin: no space left on device
app.log:15:2026-12-08 09:14:02 ERROR [disk] flush failed: no space left on device
app.log:21:2026-12-08 09:14:05 WARN  [gc] cache eviction running, partition /data usage 97%
app.log:30:2026-12-08 09:15:10 INFO  [api] healthcheck ok`
