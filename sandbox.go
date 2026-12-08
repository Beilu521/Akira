package main

import (
	"bytes"
	"context"
	"encoding/json"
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
type DockerExecutor struct{}

func (DockerExecutor) Run(ctx context.Context, argv []string) (string, error) {
	var stdout, stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return combineOut(&stdout, &stderr), fmt.Errorf("forensic command killed by timeout: %w", ctx.Err())
		}
		if _, ok := err.(*exec.ExitError); ok {
			// 非零退出码不等于失败:grep 无匹配(exit 1)是正常取证结果
			return combineOut(&stdout, &stderr), nil
		}
		return combineOut(&stdout, &stderr), err
	}
	return combineOut(&stdout, &stderr), nil
}

func combineOut(stdout, stderr *bytes.Buffer) string {
	out := stdout.String()
	if stderr.Len() > 0 {
		out += "\n[stderr] " + stderr.String()
	}
	return out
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
