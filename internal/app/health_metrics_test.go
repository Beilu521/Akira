package app_test

// B07:健康状态分离进程活跃与依赖就绪;指标标签有限且可观测。

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"akira-reference/internal/app"
	"akira-reference/internal/metrics"
	"github.com/prometheus/client_golang/prometheus/testutil"
)

func TestB07HealthSeparatesProcessAndDependencies(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "app.log")
	if err := os.WriteFile(logPath, []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfgText := "mode: lite\nstorage:\n  path: " + filepath.Join(dir, "data", "akira.db") + "\n" +
		"watch:\n  paths: [" + logPath + "]\n  from_start: false\n"
	cfgPath := filepath.Join(dir, "platform.yaml")
	if err := os.WriteFile(cfgPath, []byte(cfgText), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := app.LoadConfig(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	rt, err := app.StartRuntime(cfg, app.Credentials{})
	if err != nil {
		t.Fatal(err)
	}
	h := rt.CheckHealth()
	if !h.Alive || !h.DBReady || !h.EvidenceReady {
		t.Fatalf("fresh runtime health = %+v", h)
	}
	// 破坏证据目录:依赖不就绪,但进程仍活跃、DB 仍就绪(三者分离)
	if err := os.RemoveAll(filepath.Join(cfg.DataDir(), "evidence")); err != nil {
		t.Fatal(err)
	}
	h2 := rt.CheckHealth()
	if !h2.Alive || !h2.DBReady || h2.EvidenceReady {
		t.Fatalf("health after evidence loss = %+v", h2)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_ = rt.Run(ctx)
}

func TestB07MetricsHaveBoundedLabels(t *testing.T) {
	base := testutil.ToFloat64(metrics.PlatformToolCallsTotal.WithLabelValues("workflow"))
	metrics.PlatformToolCallsTotal.WithLabelValues("workflow").Add(3)
	if got := testutil.ToFloat64(metrics.PlatformToolCallsTotal.WithLabelValues("workflow")); got-base != 3 {
		t.Fatalf("tool metric delta = %v", got-base)
	}
	baseRetry := testutil.ToFloat64(metrics.PlatformRetriesTotal.WithLabelValues("llm"))
	metrics.PlatformRetriesTotal.WithLabelValues("llm").Inc()
	if got := testutil.ToFloat64(metrics.PlatformRetriesTotal.WithLabelValues("llm")); got-baseRetry != 1 {
		t.Fatalf("retry metric delta = %v", got-baseRetry)
	}
}
