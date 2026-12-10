package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"strings"
	"time"
)

// 安全模型:Agent 层永不接触宿主机 shell,只提供容器内 sh -c 字符串。
// 三道闸门:
//  1. 黑名单前置校验 —— 危险命令在容器外即被拒绝
//  2. 一次性容器 —— --rm / 无网络 / 只读根文件系统 / 丢弃 capabilities / 资源限额
//  3. 输出截断 —— 结果回传 LLM 前限长,防止上下文膨胀

// ---------- 闸门 1:黑名单 ----------

type blacklistRule struct {
	re     *regexp.Regexp
	reason string
}

// 宁可误拦,不可漏放。被拦命令以不可重试错误回传,由调用方反馈给模型换命令。
var blacklist = []blacklistRule{
	{regexp.MustCompile(`rm\s+-[a-zA-Z]*[rf][a-zA-Z]*\s+(/|\*|~)`), "recursive delete of root/home/glob"},
	{regexp.MustCompile(`mkfs`), "format filesystem"},
	{regexp.MustCompile(`dd\s+[^|;]*of=/dev/`), "raw device write"},
	{regexp.MustCompile(`:\(\)\s*\{\s*:\s*\|\s*:&\s*\}\s*;`), "fork bomb"},
	{regexp.MustCompile(`\b(shutdown|reboot|poweroff|halt)\b`), "host power control"},
	{regexp.MustCompile(`chmod\s+-R\s+777\s+/`), "root-wide open permissions"},
	{regexp.MustCompile(`(curl|wget)\b[^|;]*\|\s*(sudo\s+)?(ba|z)?sh\b`), "pipe remote script to shell"},
	{regexp.MustCompile(`>\s*/dev/sd[a-z]`), "redirect to raw device"},
	{regexp.MustCompile(`\b(userdel|usermod|passwd|visudo)\b`), "identity tampering"},
	{regexp.MustCompile(`\bsudo\b`), "privilege escalation"},
	{regexp.MustCompile(`\biptables\b|\bnft\b`), "firewall tampering"},
}

// CheckBlacklist 校验单条命令;超长命令一并拒绝。
func CheckBlacklist(cmd string) error {
	for _, r := range blacklist {
		if r.re.MatchString(cmd) {
			return fmt.Errorf("blacklist hit [%s]", r.reason)
		}
	}
	if len(cmd) > 1000 {
		return fmt.Errorf("command too long (%d chars), limit 1000", len(cmd))
	}
	return nil
}

// ---------- 执行器抽象 ----------

// Executor 封装容器命令行的实际调用。抽接口使测试与冒烟可注入 Mock,
// 未来替换 podman / k8s Job 执行器时闸门逻辑不变。
type Executor interface {
	Run(ctx context.Context, argv []string) (string, error)
}

// DockerExecutor 逐元素传参给 exec,不经 shell 拼接,注入面收敛于 sh -c 字符串。
// DockerExecutor 通过 docker run 一次性容器执行取证命令;MaxOut 为每路输出硬上限。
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

// mockGrepOutput 与 examples/evidence/app.log 同剧本,供无 Docker 冒烟。
const mockGrepOutput = `app.log: 3:2026-12-08 09:13:59 INFO  [api] request served
app.log:12:2026-12-08 09:14:01 ERROR [disk] write /data/cache/seg-77.bin: no space left on device
app.log:15:2026-12-08 09:14:02 ERROR [disk] flush failed: no space left on device
app.log:21:2026-12-08 09:14:05 WARN  [gc] cache eviction running, partition /data usage 97%
app.log:30:2026-12-08 09:15:10 INFO  [api] healthcheck ok`

// ---------- sandbox_exec 工具 ----------

type SandboxExecTool struct {
	exec     Executor
	image    string
	evidence string // 宿主机证据目录绝对路径,只读挂载到 /evidence
	maxOut   int    // 闸门 3:单次输出上限(字符)
}

func NewSandboxExecTool(exec Executor, image, evidenceDir string) *SandboxExecTool {
	return &SandboxExecTool{exec: exec, image: image, evidence: evidenceDir, maxOut: 4000}
}

var _ Tool = (*SandboxExecTool)(nil)

func (s *SandboxExecTool) Name() string { return "sandbox_exec" }

func (s *SandboxExecTool) Description() string {
	return "在一次性隔离容器内执行只读取证命令(ls/grep/cat/tail/wc 等;容器无网络,证据文件只读挂载在 /evidence)。仅用于排查 /evidence 下的告警证据;禁止任何写操作或网络请求。"
}

func (s *SandboxExecTool) Schema() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"command":     map[string]any{"type": "string", "description": "单条 shell 命令,如 grep -in error /evidence/app.log"},
			"timeout_sec": map[string]any{"type": "integer", "description": "超时秒数,默认 15,上限 60"},
		},
		"required": []string{"command"},
	}
}

func (s *SandboxExecTool) Execute(ctx context.Context, args string) (string, error) {
	var a struct {
		Command    string `json:"command"`
		TimeoutSec int    `json:"timeout_sec"`
	}
	if err := json.Unmarshal([]byte(args), &a); err != nil || strings.TrimSpace(a.Command) == "" {
		return "", fmt.Errorf("invalid args, want {\"command\":\"...\"}, got %s", args)
	}

	// 闸门 1
	if err := CheckBlacklist(a.Command); err != nil {
		return "", fmt.Errorf("blocked by gate 1: %v", err)
	}

	// 超时钳制:模型给的值不可信
	timeout := 15 * time.Second
	if a.TimeoutSec > 0 {
		timeout = time.Duration(a.TimeoutSec) * time.Second
		if timeout > 60*time.Second {
			timeout = 60 * time.Second
		}
	}
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	// 闸门 2
	out, err := s.exec.Run(cctx, s.buildArgs(a.Command))
	if err != nil {
		return "", fmt.Errorf("sandbox execution failed: %v", err)
	}

	// 闸门 3
	return Truncate(out, s.maxOut), nil
}

func (s *SandboxExecTool) buildArgs(command string) []string {
	return []string{
		"docker", "run",
		"--rm",                                // 用完即焚
		"--network=none",                      // 断外联与横向移动
		"--read-only",                         // 根文件系统只读
		"--cap-drop=ALL",                      // 丢弃全部 capabilities
		"--security-opt", "no-new-privileges", // 禁止容器内提权
		"--memory", "256m", // 内存限额
		"--pids-limit", "64", // 进程数限额
		"--tmpfs", "/tmp:rw,size=32m", // 唯一可写位置:内存盘,随容器销毁
		"-v", s.evidence + ":/evidence:ro", // 证据目录只读挂载
		s.image,
		"sh", "-c", command,
	}
}

// ---------- 闸门 3:截断 ----------

// Truncate 首尾保留式截断:保留头部上下文与尾部最新输出,中间打标。
func Truncate(out string, max int) string {
	rs := []rune(out)
	if len(rs) <= max {
		return out
	}
	head := max * 2 / 5
	tail := max - head - 30
	mark := fmt.Sprintf("\n...[output truncated: %d chars total, kept head %d + tail %d]...\n", len(rs), head, tail)
	return string(rs[:head]) + mark + string(rs[len(rs)-tail:])
}
