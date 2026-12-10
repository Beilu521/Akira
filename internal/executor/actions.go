package executor

// evidence_actions 工具:证据快照上的白名单动作接口(diagnosis.Tool 契约)。
// 模型只提供 action/evidence_id/受限参数;路径由程序从清单解析(手册 §8.2/§8.3)。
// Lite 用 NativeExecutor 在 Go 内处理;Full 用 DockerExecutor 跑同一 argv。

import (
	"context"
	"fmt"
)

// EvidenceToolName 是注册进诊断工具箱的工具名。
const EvidenceToolName = "evidence_actions"

// EvidenceResolver 把 evidence_id 解析为快照内绝对路径;未知 ID 即拒绝。
type EvidenceResolver interface {
	ResolveID(evidenceID string) (string, error)
}

type EvidenceActionsTool struct {
	ex       Executor
	resolver EvidenceResolver
	root     string // 快照根目录(list_evidence 展示用)
	image    string // Full 模式容器镜像;空表示原生执行
	maxOut   int
}

func NewEvidenceActionsTool(ex Executor, resolver EvidenceResolver, root, image string) *EvidenceActionsTool {
	return &EvidenceActionsTool{ex: ex, resolver: resolver, root: root, image: image, maxOut: 4000}
}

func (t *EvidenceActionsTool) Name() string { return EvidenceToolName }

func (t *EvidenceActionsTool) Description() string {
	return "对本次事件采集的只读证据快照执行白名单动作:" +
		"search_lines(正则检索)、tail_lines(末尾 N 行)、count_lines(计数)、list_evidence(列出清单)。" +
		"参数只有 action/evidence_id/pattern/max_lines;不接受任何 shell 命令或文件路径。"
}

func (t *EvidenceActionsTool) Schema() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"action":      map[string]any{"type": "string", "enum": []string{"search_lines", "tail_lines", "count_lines", "list_evidence"}},
			"evidence_id": map[string]any{"type": "string", "description": "清单中的证据 ID(ev- 开头)"},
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
	var argv []string
	if req.Action == ActionListEvidence {
		argv = BuildActionArgv(req, t.root)
	} else {
		path, err := t.resolver.ResolveID(req.EvidenceID)
		if err != nil {
			return "", err // 未知证据 ID:模型不能引用不存在的证据
		}
		argv = BuildActionArgv(req, path)
	}
	if t.image != "" {
		// Full 路径(image 非空):同一动作包装进一次性容器,结果契约相同
		argv = DockerActionArgs(t.image, t.root, argv)
	}
	out, err := t.ex.Run(ctx, argv)
	if err != nil {
		return "", fmt.Errorf("evidence action failed: %v", err)
	}
	return Truncate(out, t.maxOut), nil
}
