package diagnosis_test

// 进程内令牌桶限流(诊断调用门):nil 安全、速率生效、ctx 超时放弃。
// 默认不限流,配置 diagnosis.rate_limit_per_sec/burst 后生效。

import (
	"context"
	"testing"
	"time"

	"akira/internal/diagnosis"
)

func TestCallLimiterNilSafe(t *testing.T) {
	var nilLimiter *diagnosis.CallLimiter
	if err := nilLimiter.Wait(context.Background()); err != nil {
		t.Fatal("nil limiter must be a no-op")
	}
	if err := diagnosis.NewCallLimiter(0, 0).Wait(context.Background()); err != nil {
		t.Fatal("perSec=0 must be unlimited")
	}
}

func TestCallLimiterThrottlesBurst(t *testing.T) {
	l := diagnosis.NewCallLimiter(100, 1) // 100/s,burst=1:第 2 次起每次 ~10ms
	ctx := context.Background()
	start := time.Now()
	for i := 0; i < 4; i++ {
		if err := l.Wait(ctx); err != nil {
			t.Fatal(err)
		}
	}
	elapsed := time.Since(start)
	// 4 个令牌,burst 1 → 至少再补 3 个 ≈ 30ms;宽松下限 25ms
	if elapsed < 25*time.Millisecond {
		t.Fatalf("rate 100/s must throttle 4 calls, elapsed=%v", elapsed)
	}
	if elapsed > 2*time.Second {
		t.Fatalf("throttle too slow: %v", elapsed)
	}
}

func TestCallLimiterCtxDeadline(t *testing.T) {
	l := diagnosis.NewCallLimiter(1, 1) // 1/s:第二个令牌要等 1 秒
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if err := l.Wait(ctx); err != nil {
		t.Fatal("first token must be immediate (burst)")
	}
	if err := l.Wait(ctx); err == nil {
		t.Fatal("waiting beyond ctx deadline must give up with error")
	}
}

func TestCallLimiterSharedAcrossEngines(t *testing.T) {
	// 跨任务共享语义:两个引擎引用同一实例,速率合计受限
	l := diagnosis.NewCallLimiter(100, 1)
	e1 := &diagnosis.Engine{Limiter: l}
	e2 := &diagnosis.Engine{Limiter: l}
	ctx := context.Background()
	start := time.Now()
	for _, e := range []*diagnosis.Engine{e1, e2, e1, e2} {
		if err := e.Throttle(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if time.Since(start) < 25*time.Millisecond {
		t.Fatalf("shared limiter must throttle combined rate, elapsed=%v", time.Since(start))
	}
}
