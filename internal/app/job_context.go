package app

// JobContext(改进计划任务3):为每个诊断任务创建独立工具箱与证据解析器。
// 只共享只读的 LLM 与 runbook 检索器;可变的任务快照、执行器调用记录全部任务私有,
// 不同任务不能互相读取证据。

import (
	"fmt"
	"strings"
	"time"

	"akira-reference/internal/diagnosis"
	"akira-reference/internal/evidence"
	"akira-reference/internal/executor"
	"akira-reference/internal/model"
)

// BuildJobEngine 从基础引擎派生任务级引擎:
//   - Toolbox 只含 evidence_actions(白名单动作),解析器绑定本任务快照;
//   - ContextNote 注入可用证据清单(模型据此引用,不得虚构 ID);
//   - Full 模式(image 非空)argv 只出现 /evidence/<rel>,宿主绝对路径不进容器参数;
//   - opts 可注入单步动作时限(任务7:executor.command_timeout_seconds)。
func BuildJobEngine(base *diagnosis.Engine, job model.Job, set *evidence.Set,
	exec executor.Executor, image string, opts ...JobOption) (*diagnosis.Engine, error) {
	if exec == nil {
		return nil, fmt.Errorf("executor 未配置(job %s)", job.ID)
	}
	var tool *executor.EvidenceActionsTool
	if policy, ok := exec.(executor.ContainerPolicy); ok {
		// Full:显式注入容器策略,CPU 等非默认配置真实生效(A03)
		tool = executor.NewEvidenceActionsToolWithPolicy(exec, set, set.Root, image, policy)
	} else {
		tool = executor.NewEvidenceActionsTool(exec, set, set.Root, image)
	}
	for _, o := range opts {
		o(tool)
	}
	tb := diagnosis.NewToolbox()
	tb.Register(tool)
	return &diagnosis.Engine{
		LLM:             base.LLM,
		Toolbox:         tb,
		Retriever:       base.Retriever,
		MaxSteps:        base.MaxSteps,
		MatchScore:      base.MatchScore,
		Logf:            base.Logf,
		ContextNote:     evidenceContextNote(set),
		ResolveEvidence: func(target string) (string, error) { return resolveTargetID(set, target) },
		ReadLedger:      tool.Ledger(),
	}, nil
}

// JobOption 定制任务级引擎的构建参数。
type JobOption func(tool *executor.EvidenceActionsTool)

// WithStepTimeout 注入单步动作时限(任务7)。
func WithStepTimeout(d time.Duration) JobOption {
	return func(tool *executor.EvidenceActionsTool) { tool.SetCommandTimeout(d) }
}

// resolveTargetID 把步骤目标名(相对文件名)解析为本任务 evidence_id;
// 空目标仅当任务只有一条证据时自动解析。
func resolveTargetID(set *evidence.Set, target string) (string, error) {
	items := set.Items()
	if target == "" {
		if len(items) == 1 {
			return items[0].EvidenceID, nil
		}
		return "", fmt.Errorf("target 未指定且任务有 %d 条证据,需显式指定 target", len(items))
	}
	for _, it := range items {
		if strings.EqualFold(it.RelativePath, target) {
			return it.EvidenceID, nil
		}
	}
	return "", fmt.Errorf("target %q 不在本任务清单中", target)
}

// evidenceContextNote 生成注入 system 提示的清单注记;不含任何宿主路径。
func evidenceContextNote(set *evidence.Set) string {
	var b strings.Builder
	b.WriteString("[AVAILABLE EVIDENCE 本任务证据清单]\n")
	for _, it := range set.Items() {
		fmt.Fprintf(&b, "- %s (%s, %d 行)\n", it.EvidenceID, it.RelativePath, it.Lines)
	}
	b.WriteString("只能引用以上 ID;其他证据一律拒绝。")
	return b.String()
}
