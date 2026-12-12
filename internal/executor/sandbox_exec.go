package executor

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// ---------- sandbox_exec 工具 ----------

// SandboxExecTool 实现 diagnosis.Tool 的同名契约:
// 在一次性隔离容器内执行只读取证命令(闸门 1→2→3 依次过闸)。
type SandboxExecTool struct {
	exec     Executor
	image    string
	evidence string // 宿主机证据目录绝对路径,只读挂载到 /evidence
	maxOut   int    // 闸门 3:单次输出上限(字符)
}

func NewSandboxExecTool(exec Executor, image, evidenceDir string) *SandboxExecTool {
	return &SandboxExecTool{exec: exec, image: image, evidence: evidenceDir, maxOut: 4000}
}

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
// max 很小时退化为仅保留尾部前缀,绝不产生负切片(多字节 rune 安全)。
func Truncate(out string, max int) string {
	rs := []rune(out)
	if max <= 0 || len(rs) <= max {
		return out
	}
	mark := fmt.Sprintf("\n...[output truncated: %d chars total]...\n", len(rs))
	budget := max - len([]rune(mark))
	if budget < 1 {
		budget = 1
	}
	head := budget * 2 / 5
	tail := budget - head
	if head < 0 {
		head = 0
	}
	if tail < 0 {
		tail = 0
	}
	return string(rs[:head]) + mark + string(rs[len(rs)-tail:])
}
