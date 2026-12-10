package executor

// 动作政策(手册 §8.2):模型永远不产生宿主命令行,只能从白名单动作中选择
// 并提供受限参数;参数先验约束 + 类型/范围校验 + 固定 argv 组装。
// 任意 shell 字符串请求在此层被直接拒绝。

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
	ActionListEvidence AllowedAction = "list_evidence" // 列出证据集内容
)

var allowedActions = map[AllowedAction]bool{
	ActionSearchLines: true, ActionTailLines: true, ActionCountLines: true, ActionListEvidence: true,
}

// ActionRequest 是模型可见的受限参数集:没有 command 字段,没有路径字段。
type ActionRequest struct {
	Action     AllowedAction `json:"action"`
	EvidenceID string        `json:"evidence_id"`
	Pattern    string        `json:"pattern"`
	MaxLines   int           `json:"max_lines"`
}

const (
	maxPatternLen      = 256
	maxActionLines     = 500
	defaultActionLines = 20
)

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
		req.MaxLines = defaultActionLines
	}
	if req.MaxLines > maxActionLines {
		req.MaxLines = maxActionLines
	}
	switch req.Action {
	case ActionSearchLines:
		if strings.TrimSpace(req.Pattern) == "" {
			return ActionRequest{}, fmt.Errorf("search_lines requires pattern")
		}
		if len(req.Pattern) > maxPatternLen {
			return ActionRequest{}, fmt.Errorf("pattern too long (%d > %d)", len(req.Pattern), maxPatternLen)
		}
	case ActionCountLines:
		if len(req.Pattern) > maxPatternLen {
			return ActionRequest{}, fmt.Errorf("pattern too long (%d > %d)", len(req.Pattern), maxPatternLen)
		}
	}
	return req, nil
}

// BuildActionArgv 由校验后的请求组装固定 argv;目标路径由程序解析(模型不提供路径)。
// path 参数:具体证据文件的绝对路径(list_evidence 时为快照根目录)。
func BuildActionArgv(req ActionRequest, path string) []string {
	switch req.Action {
	case ActionSearchLines:
		return []string{"grep", "-inE", req.Pattern, "--", path}
	case ActionTailLines:
		return []string{"tail", "-n", fmt.Sprintf("%d", req.MaxLines), path}
	case ActionCountLines:
		if req.Pattern != "" {
			return []string{"grep", "-c", "-iE", req.Pattern, "--", path}
		}
		return []string{"wc", "-l", path}
	case ActionListEvidence:
		return []string{"ls", "-la", path}
	default:
		return nil // ParseActionRequest 已拦截
	}
}
