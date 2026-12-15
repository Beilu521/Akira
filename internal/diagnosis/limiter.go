package diagnosis

// CallLimiter 是进程内令牌桶限流器(诊断调用门):
// 每次外部调用(LLM Chat、工具执行、含重试)前消耗一个令牌,无令牌则等待,
// 超过任务截止时间由 ctx 放弃 —— 下游(LLM API / Docker 守护进程)按自身能力
// 设定速率,单实例内所有 worker 共享同一限流器,不需要外部中间件。
// perSec<=0 表示不限流(nil 安全),默认不改变现有行为。

import (
	"context"
	"fmt"

	"golang.org/x/time/rate"
)

type CallLimiter struct {
	lim    *rate.Limiter
	PerSec int
	Burst  int
}

// NewCallLimiter perSec<=0 或 burst<=0 返回 nil(不限流)。
func NewCallLimiter(perSec, burst int) *CallLimiter {
	if perSec <= 0 || burst <= 0 {
		return nil
	}
	return &CallLimiter{
		lim:    rate.NewLimiter(rate.Limit(perSec), burst),
		PerSec: perSec,
		Burst:  burst,
	}
}

// Wait 消耗一个令牌;未配置限流时立即返回。ctx 取消/超时则放弃并返回错误。
func (l *CallLimiter) Wait(ctx context.Context) error {
	if l == nil || l.lim == nil {
		return nil
	}
	if err := l.lim.Wait(ctx); err != nil {
		return fmt.Errorf("限流等待放弃(下游 %d/s): %w", l.PerSec, err)
	}
	return nil
}
