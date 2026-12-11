package executor

// 任务级执行器适配器(改进计划任务4):Run 将固定 docker argv 转交 RunTask。
// 执行身份 = job ID + attempt + 步骤序号(自增),避免同任务各步骤或旧容器名冲突。

import (
	"context"
	"fmt"
	"sync/atomic"
)

type TaskScopedExecutor struct {
	d      DockerExecutor
	taskID string
	seq    atomic.Int64
}

func NewTaskScopedExecutor(d DockerExecutor, jobID string, attempt int64) *TaskScopedExecutor {
	return &TaskScopedExecutor{
		d:      d,
		taskID: fmt.Sprintf("%s-a%d", ContainerName(jobID), attempt),
	}
}

func (t *TaskScopedExecutor) Run(ctx context.Context, argv []string) (string, error) {
	step := t.seq.Add(1)
	res, err := t.d.RunTask(ctx, fmt.Sprintf("%s-s%d", t.taskID, step), argv)
	if err != nil {
		return combineParts(res.Stdout, res.Stderr), err
	}
	out := combineParts(res.Stdout, res.Stderr)
	if res.ExitCode != 0 {
		// 容器内命令的正常非零退出:退出码是证据的一部分,显式标注(与 Run 语义一致)
		out += fmt.Sprintf("\n[command exit code: %d]", res.ExitCode)
	}
	return out, nil
}
