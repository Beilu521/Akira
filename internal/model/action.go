package model

// 白名单动作协议(改进计划任务3):三种诊断模式与执行器共用的单一事实来源。
// 模型只能从白名单动作中选择并提供受限参数;路径由程序从证据清单解析,
// 任意 shell 字符串(command/shell/cmd/argv 字段)在此层被直接拒绝。

import (
	"encoding/json"
	"fmt"
	"strings"
)

// AllowedAction 白名单动作;第一阶段仅四种只读取证。
type AllowedAction string

const (
	ActionSearchLines  AllowedAction = "search_lines"  // 正则检索
	ActionTailLines    AllowedAction = "tail_lines"    // 末尾 N 行
	ActionCountLines   AllowedAction = "count_lines"   // 计数(可带 pattern)
	ActionListEvidence AllowedAction = "list_evidence" // 列出本任务证据清单
)

var allowedActions = map[AllowedAction]bool{
	ActionSearchLines: true, ActionTailLines: true, ActionCountLines: true, ActionListEvidence: true,
}

const (
	MaxPatternLen      = 256
	MaxActionLines     = 500
	DefaultActionLines = 20
)

// ActionRequest 是模型可见的受限参数集:没有 command 字段,没有路径字段。
type ActionRequest struct {
	Action     AllowedAction `json:"action"`
	EvidenceID string        `json:"evidence_id"`
	Pattern    string        `json:"pattern"`
	MaxLines   int           `json:"max_lines"`
}

// ParseActionRequest 解析并校验动作请求;未知动作/命令式输入/超限参数一律拒绝。
func ParseActionRequest(argsJSON string) (ActionRequest, error) {
	// 任意 shell 拒绝:白名单协议之外任何携带 command/shell 字段的请求直接拒绝
	var probe map[string]any
	if err := json.Unmarshal([]byte(argsJSON), &probe); err != nil {
		return ActionRequest{}, fmt.Errorf("invalid action args: %w", err)
	}
	for _, banned := range []string{"command", "shell", "cmd", "argv"} {
		if _, ok := probe[banned]; ok {
			return ActionRequest{}, fmt.Errorf("arbitrary shell rejected: field %q not allowed by policy", banned)
		}
	}

	var req ActionRequest
	if err := json.Unmarshal([]byte(argsJSON), &req); err != nil {
		return ActionRequest{}, fmt.Errorf("invalid action args: %w", err)
	}
	if !allowedActions[req.Action] {
		return ActionRequest{}, fmt.Errorf("action %q not allowed (whitelist: search_lines|tail_lines|count_lines|list_evidence)", req.Action)
	}
	if req.MaxLines <= 0 {
		req.MaxLines = DefaultActionLines
	}
	if req.MaxLines > MaxActionLines {
		req.MaxLines = MaxActionLines
	}
	switch req.Action {
	case ActionSearchLines:
		if strings.TrimSpace(req.Pattern) == "" {
			return ActionRequest{}, fmt.Errorf("search_lines requires pattern")
		}
		if err := ValidatePattern(req.Pattern); err != nil {
			return ActionRequest{}, err
		}
	case ActionCountLines:
		if err := ValidatePattern(req.Pattern); err != nil {
			return ActionRequest{}, err
		}
	}
	return req, nil
}

// ValidatePattern 限定跨执行器一致的正则子集:
// 长度上限;拒绝 RE2 与 grep -E 均不支持或语义分歧的结构(反向引用/环视)。
func ValidatePattern(p string) error {
	if len(p) > MaxPatternLen {
		return fmt.Errorf("pattern too long (%d > %d)", len(p), MaxPatternLen)
	}
	for _, banned := range []string{`(?=`, `(?!`, `(?<=`, `(?<!`} {
		if strings.Contains(p, banned) {
			return fmt.Errorf("pattern uses unsupported lookahead/lookbehind: %q", p)
		}
	}
	for i := 1; i <= 9; i++ {
		if strings.Contains(p, fmt.Sprintf(`\%d`, i)) {
			return fmt.Errorf("pattern uses unsupported backreference: %q", p)
		}
	}
	return nil
}
