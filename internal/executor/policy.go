package executor

// 动作政策(改进计划任务3):共享协议在 internal/model/action.go,
// 本文件保留执行器侧的类型别名与固定 argv 组装。
// 模型永远不产生宿主命令行,只能提供受限参数;路径由程序解析后传入。

import "akira-reference/internal/model"

// 类型别名:与共享协议保持同一套规则,避免两份白名单漂移。
type (
	AllowedAction = model.AllowedAction
	ActionRequest = model.ActionRequest
)

const (
	ActionSearchLines  = model.ActionSearchLines
	ActionTailLines    = model.ActionTailLines
	ActionCountLines   = model.ActionCountLines
	ActionListEvidence = model.ActionListEvidence
	MaxPatternLen      = model.MaxPatternLen
	MaxActionLines     = model.MaxActionLines
	DefaultActionLines = model.DefaultActionLines
)

// ParseActionRequest 解析并校验动作请求(实现见 model.ParseActionRequest)。
func ParseActionRequest(argsJSON string) (ActionRequest, error) {
	return model.ParseActionRequest(argsJSON)
}

// BuildActionArgv 由校验后的请求组装固定 argv;目标路径由程序解析(模型不提供路径)。
// path 参数:具体证据文件的绝对路径(list_evidence 时为快照根目录)。
// Full 模式下调用方先以容器内路径(/evidence/...)替换,见 EvidenceActionsTool。
func BuildActionArgv(req ActionRequest, path string) []string {
	switch req.Action {
	case ActionSearchLines:
		return []string{"grep", "-inE", req.Pattern, "--", path}
	case ActionTailLines:
		return []string{"tail", "-n", itoa(req.MaxLines), path}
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

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b [20]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	return string(b[i:])
}
