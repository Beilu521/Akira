// Package executor 是诊断库的受限执行层:黑名单前置校验、一次性容器执行、
// Mock 执行器与 sandbox_exec 工具。本库不解析 flags、不读取环境变量、不调用 os.Exit。
package executor

import (
	"fmt"
	"regexp"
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
