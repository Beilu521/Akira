package executor

// 受限执行层公共部分:执行器抽象、Mock、错误语义与流式输出上限。
// 安全模型:Agent 层永不接触宿主机 shell;三道闸门:
//  1. 动作白名单/黑名单前置校验 —— 危险输入在容器外即被拒绝
//  2. 一次性隔离容器 —— 无网络 / 只读根 / 丢 capabilities / 资源限额(见 docker.go)
//  3. 输出截断 —— 结果回传 LLM 前限长,防止上下文膨胀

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
// 替换 podman / k8s Job 执行器时闸门逻辑不变。
type Executor interface {
	Run(ctx context.Context, argv []string) (string, error)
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
	onKill func() // 触发终止时的回调(容器清理钩子,可空)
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
		if w.onKill != nil {
			w.onKill()
		}
	}
}

func combineParts(stdout, stderr string) string {
	out := stdout
	if stderr != "" {
		out += "\n[stderr] " + stderr
	}
	return out
}

// ---------- Mock 执行器 ----------

// MockExecutor 记录每次 argv 供测试断言闸门参数,返回剧本化输出。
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
