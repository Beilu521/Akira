package executor

// evidence_actions 工具:证据快照上的白名单动作接口(diagnosis.Tool 契约)。
// 模型只提供 action/evidence_id/受限参数;路径由程序从清单解析(改进计划任务3):
//   - Lite(NativeExecutor):argv 直接使用宿主快照路径(程序解析,非模型);
//   - Full(Docker):先取清单相对路径映射为 /evidence/<rel>,宿主绝对路径不进 argv。

import (
	"context"
	"fmt"
	"time"

	"akira-reference/internal/model"
)

// EvidenceToolName 是注册进诊断工具箱的工具名。
const EvidenceToolName = "evidence_actions"

// EvidenceResolver 把 evidence_id 解析为快照内路径;未知 ID 即拒绝。
type EvidenceResolver interface {
	// ResolveID 返回宿主侧快照文件绝对路径(仅程序内部使用,不进模型上下文)。
	ResolveID(evidenceID string) (string, error)
	// RelPath 返回快照内相对路径(正斜杠) —— 容器内 /evidence/<rel> 映射依据。
	RelPath(evidenceID string) (string, error)
	// LineCount 返回该证据的总行数(F02:tail_lines 无行号输出,按尾部区间记账)。
	LineCount(evidenceID string) (int64, error)
}

type EvidenceActionsTool struct {
	ex       Executor
	resolver EvidenceResolver
	root     string // 快照集目录(list_evidence 展示用)
	image    string // Full 模式容器镜像;空表示原生执行
	maxOut   int
	// ledger 记录模型实际读过的证据行(A02):只有返回正文的动作入账,
	// 截断后的输出先记录再返回,确保未展示行不会被报告引用。
	ledger *model.ReadLedger
	// policy 提供容器隔离配置(A03);nil 时回退对 ex 的 ContainerPolicy 断言。
	policy ContainerPolicy
	// commandTimeout 单步动作时限(任务7:配置 executor.command_timeout_seconds 真正生效);
	// 取剩余任务时间与该上限中的较小值。0 = 不额外限时。
	commandTimeout time.Duration
}

func NewEvidenceActionsTool(ex Executor, resolver EvidenceResolver, root, image string) *EvidenceActionsTool {
	return &EvidenceActionsTool{ex: ex, resolver: resolver, root: root, image: image, maxOut: 4000,
		ledger: model.NewReadLedger()}
}

// NewEvidenceActionsToolWithPolicy 显式注入容器策略(A03):Full 模式由 TaskScopedExecutor
// 提供,避免类型断言失败导致 CPU 配置回落到默认值。
func NewEvidenceActionsToolWithPolicy(ex Executor, resolver EvidenceResolver, root, image string, policy ContainerPolicy) *EvidenceActionsTool {
	t := NewEvidenceActionsTool(ex, resolver, root, image)
	t.policy = policy
	return t
}

// Ledger 返回本任务私有可见行账本(A02),供报告发布门槛校验引用可见性。
func (t *EvidenceActionsTool) Ledger() *model.ReadLedger { return t.ledger }

// SetMaxOutput 调整单次动作展示输出上限,截断后的文本才进入可见账本。
func (t *EvidenceActionsTool) SetMaxOutput(n int) {
	if n > 0 {
		t.maxOut = n
	}
}

// SetCommandTimeout 设置单步动作时限(任务7)。
func (t *EvidenceActionsTool) SetCommandTimeout(d time.Duration) { t.commandTimeout = d }

func (t *EvidenceActionsTool) Name() string { return EvidenceToolName }

func (t *EvidenceActionsTool) Description() string {
	return "对本任务专属的只读证据快照执行白名单动作:" +
		"search_lines(正则检索)、tail_lines(末尾 N 行)、count_lines(计数)、list_evidence(列出本任务清单)。" +
		"参数只有 action/evidence_id/pattern/max_lines;不接受任何 shell 命令或文件路径;" +
		"只能引用系统提示中列出的本任务 evidence_id,不能引用其他事件的证据。"
}

func (t *EvidenceActionsTool) Schema() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"action":      map[string]any{"type": "string", "enum": []string{"search_lines", "tail_lines", "count_lines", "list_evidence"}},
			"evidence_id": map[string]any{"type": "string", "description": "本任务清单中的证据 ID(ev- 开头)"},
			"pattern":     map[string]any{"type": "string", "description": "search_lines/count_lines 的正则,最长 256"},
			"max_lines":   map[string]any{"type": "integer", "description": "tail_lines 行数,1-500"},
		},
		"required": []string{"action"},
	}
}

func (t *EvidenceActionsTool) Execute(ctx context.Context, args string) (string, error) {
	req, err := ParseActionRequest(args)
	if err != nil {
		return "", err
	}
	// A03:所有动作先生成固定 argv,再统一交给 Native/Docker 适配 ——
	// list_evidence 与 search/tail/count 走同一容器启动入口,不允许某个分支漏包装。
	var argv []string
	switch req.Action {
	case ActionListEvidence:
		path := t.root
		if t.image != "" {
			path = "/evidence" // Full:root 挂载为容器 /evidence
		}
		argv = BuildActionArgv(req, path)
	default:
		hostPath, err := t.resolver.ResolveID(req.EvidenceID)
		if err != nil {
			return "", err // 未知证据 ID:模型不能引用不存在的证据
		}
		argvPath := hostPath
		if t.image != "" {
			// Full:宿主绝对路径不进 argv;以清单相对路径映射 /evidence/<rel>
			rel, err := t.resolver.RelPath(req.EvidenceID)
			if err != nil {
				return "", err
			}
			argvPath = "/evidence/" + rel
		}
		argv = BuildActionArgv(req, argvPath)
	}
	// 容器包装对所有动作一致执行(含 list_evidence)。
	if t.image != "" {
		cpus := DefaultCPUs
		if t.policy != nil {
			cpus = t.policy.ContainerCPUs()
		} else if p, ok := t.ex.(ContainerPolicy); ok {
			cpus = p.ContainerCPUs()
		}
		argv = DockerActionArgs(t.image, t.root, cpus, argv)
	}
	actCtx := ctx
	if t.commandTimeout > 0 {
		// 单步 deadline:配置上限与本动作剩余上下文时间取较小值(context 级联保证)
		var cancel context.CancelFunc
		actCtx, cancel = context.WithTimeout(ctx, t.commandTimeout)
		defer cancel()
	}
	out, err := t.ex.Run(actCtx, argv)
	if err != nil {
		return "", fmt.Errorf("evidence action failed: %v", err)
	}
	shown := Truncate(out, t.maxOut)
	// A02/F02:账本按 evidence_id + 行号记账。
	// search_lines 从输出解析 `N:`/`path:N:` 行号(截断标记行无行号,自动跳过);
	// tail_lines 输出无行号,按"文件最后 n 行"区间记账(总行数来自清单)。
	switch req.Action {
	case ActionSearchLines:
		t.ledger.RecordGrepLines(req.EvidenceID, shown)
		return model.RedactText(shown), nil
	case ActionTailLines:
		if total, err := t.resolver.LineCount(req.EvidenceID); err == nil {
			t.ledger.RecordTailRange(req.EvidenceID, total, int64(req.MaxLines))
		}
		return model.RedactText(shown), nil
	}
	return shown, nil
}
