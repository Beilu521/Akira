package app_test

// 平台配置验收:未知字段拒绝、路径相对配置目录解析、Lite 硬策略、
// 非法值拒绝、默认值回填 —— 与 cwd 无关。

import (
	"os"
	"path/filepath"
	"testing"

	"akira-reference/internal/app"
)

func writeConfig(t *testing.T, dir, content string) string {
	t.Helper()
	path := filepath.Join(dir, "platform.yaml")
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

const minimalConfig = `
mode: lite
storage:
  path: data/akira.db
watch:
  paths: [app.log]
`

func TestLoadConfigDefaults(t *testing.T) {
	dir := t.TempDir()
	cfg, err := app.LoadConfig(writeConfig(t, dir, minimalConfig))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Mode != "lite" || cfg.DiagWorkers() != 1 || cfg.DiagQueueCapacity() != 64 ||
		cfg.DiagTimeoutSeconds() != 120 || cfg.DiagMaxAttempts() != 3 ||
		cfg.Incident.AggregateWindowSeconds != 2 || cfg.Watch.PollIntervalMS != 500 ||
		cfg.LLM.Provider != "mock" || cfg.Executor.Type != "mock" || cfg.Server.Enabled {
		t.Fatalf("defaults wrong: %+v", cfg)
	}
}

// 路径相对配置文件目录解析,与 cwd 无关。
func TestLoadConfigResolvesRelativePaths(t *testing.T) {
	dir := t.TempDir()
	sub := filepath.Join(dir, "configs")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	cfg, err := app.LoadConfig(writeConfig(t, sub, minimalConfig))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.StoragePath() != filepath.Join(sub, "data", "akira.db") {
		t.Fatalf("storage path = %s, want under %s", cfg.StoragePath(), sub)
	}
	if cfg.DataDir() != filepath.Join(sub, "data") {
		t.Fatalf("data dir = %s", cfg.DataDir())
	}
	if got := cfg.WatchAbsPaths(); len(got) != 1 || got[0] != filepath.Join(sub, "app.log") {
		t.Fatalf("watch paths = %v", got)
	}
}

func TestLoadConfigRejectsUnknownFields(t *testing.T) {
	dir := t.TempDir()
	_, err := app.LoadConfig(writeConfig(t, dir, minimalConfig+"\nmystery_key: 1\n"))
	if err == nil {
		t.Fatal("unknown field must be rejected")
	}
}

func TestLoadConfigRejectsInvalidValues(t *testing.T) {
	cases := []struct {
		name  string
		extra string
	}{
		{"zero workers", "\ndiagnosis:\n  workers: 0\n"},
		{"negative window", "\nincident:\n  aggregate_window_seconds: -1\n"},
		{"bad mode", "\nmode: wizard\n"},
		{"bad diagnosis mode", "\ndiagnosis:\n  mode: magic\n"},
		{"bad provider", "\nllm:\n  provider: oracle\n"},
		{"bad executor", "\nexecutor:\n  type: jail\n"},
		{"duplicate watch", "\nwatch:\n  paths: [a.log, a.log]\n"},
		{"server without addr", "\nserver:\n  enabled: true\n"},
		{"duplicate rule id", "\nrules:\n  - id: r1\n    pattern: x\n    component: c\n    severity: critical\n  - id: r1\n    pattern: y\n    component: c\n    severity: warning\n"},
		{"rule missing pattern", "\nrules:\n  - id: r1\n    component: c\n    severity: critical\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if _, err := app.LoadConfig(writeConfig(t, dir, minimalConfig+tc.extra)); err == nil {
				t.Fatalf("%s must be rejected", tc.name)
			}
		})
	}
}

// Lite 硬策略:配置内声明 lite 也直接拒绝网络选项(任务7);
// --lite 强制改写仍由 EnforceLite 兜底。
func TestEnforceLiteHardPolicy(t *testing.T) {
	dir := t.TempDir()
	cfg, err := app.LoadConfig(writeConfig(t, dir, minimalConfig))
	if err != nil {
		t.Fatal(err)
	}
	if err := cfg.EnforceLite(); err != nil {
		t.Fatal(err)
	}
	if cfg.LLM.Provider != "mock" || cfg.Executor.Type != "mock" {
		t.Fatalf("lite must force mock: %+v", cfg)
	}

	// 配置声明 lite + 网络选项 → LoadConfig 阶段直接拒绝
	for _, extra := range []string{
		"\nllm:\n  provider: real\n",
		"\nexecutor:\n  type: docker\n",
		"\nserver:\n  enabled: true\n  addr: 127.0.0.1:8090\n",
		"\nnotifications:\n  enabled: true\n  webhook_url: http://example.invalid/hook\n",
		"\nwatch:\n  k8s:\n    enabled: true\n",
		"\nllm:\n  embedding:\n    enabled: true\n    model: emb-1\n",
	} {
		if _, err := app.LoadConfig(writeConfig(t, dir, minimalConfig+extra)); err == nil {
			t.Fatalf("lite config with %q must be rejected at load", extra)
		}
	}
}
