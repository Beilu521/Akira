package app_test

// A10:Lite/Full 装配与失败行为 —— 配置声明 lite 也强制离线,
// Full+real 缺凭据明确报错,有效模式可从运行时读取。

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"akira-reference/internal/app"
)

func writeModeConfig(t *testing.T, body string) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "platform.yaml")
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestA10LiteConfigForcesOfflineEvenWithCredentials(t *testing.T) {
	logDir := t.TempDir()
	logPath := filepath.Join(logDir, "app.log")
	if err := os.WriteFile(logPath, []byte("line ok\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfgText := "mode: lite\nstorage:\n  path: " + filepath.Join(logDir, "data", "akira.db") + "\n" +
		"watch:\n  paths: [" + logPath + "]\n  from_start: false\n"
	path := writeModeConfig(t, cfgText)
	cfg, err := app.LoadConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	rt, err := app.StartRuntime(cfg, app.Credentials{
		BaseURL: "https://example.invalid/v1", APIKey: "sk-should-be-ignored", Model: "real-model",
	})
	if err != nil {
		t.Fatalf("lite must start even with credentials present: %v", err)
	}
	if got := rt.LLMMode(); got != "mock" {
		t.Fatalf("lite with credentials must still be mock, got %q", got)
	}
	// 用已取消的 ctx 走一遍关停序列,释放 SQLite 句柄(Windows 临时目录才能清理)。
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_ = rt.Run(ctx)
}

func TestA10FullRealMissingCredentialsFailsClearly(t *testing.T) {
	logDir := t.TempDir()
	logPath := filepath.Join(logDir, "app.log")
	if err := os.WriteFile(logPath, []byte("line ok\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfgText := "mode: full\nstorage:\n  path: " + filepath.Join(logDir, "data", "akira.db") + "\n" +
		"watch:\n  paths: [" + logPath + "]\n  from_start: false\n" +
		"llm:\n  provider: real\n"
	path := writeModeConfig(t, cfgText)
	cfg, err := app.LoadConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	_, err = app.StartRuntime(cfg, app.Credentials{}) // 无凭据
	if err == nil || !strings.Contains(err.Error(), "requires") {
		t.Fatalf("full+real without credentials must fail clearly, got %v", err)
	}
}

func TestA10LiteConfigWithNetworkOptionRejectedByConfig(t *testing.T) {
	logDir := t.TempDir()
	logPath := filepath.Join(logDir, "app.log")
	if err := os.WriteFile(logPath, []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfgText := "mode: lite\nstorage:\n  path: " + filepath.Join(logDir, "data", "akira.db") + "\n" +
		"watch:\n  paths: [" + logPath + "]\n" +
		"notifications:\n  webhook_url: https://example.invalid/hook\n"
	path := writeModeConfig(t, cfgText)
	if _, err := app.LoadConfig(path); err == nil || !strings.Contains(err.Error(), "lite") {
		t.Fatalf("lite config with webhook must be rejected by LoadConfig, got %v", err)
	}
}
