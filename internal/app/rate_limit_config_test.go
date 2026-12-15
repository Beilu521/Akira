package app_test

// 限流配置接线:diagnosis.rate_limit_per_sec/burst 解析、负值拒绝、注入 scheduler。

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"akira/internal/app"
)

func TestRateLimitConfigDefaults(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "app.log")
	if err := os.WriteFile(logPath, []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfgText := "mode: lite\nstorage:\n  path: " + filepath.Join(dir, "d", "akira.db") + "\nwatch:\n  paths: [" + logPath + "]\n"
	path := filepath.Join(dir, "platform.yaml")
	if err := os.WriteFile(path, []byte(cfgText), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := app.LoadConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.DiagRateLimitPerSec() != 0 || cfg.DiagRateLimitBurst() != 0 {
		t.Fatal("default must be unlimited (0)")
	}
	// 负值拒绝
	bad := strings.Replace(cfgText, "watch:", "diagnosis:\n  rate_limit_per_sec: -1\nwatch:", 1)
	if err := os.WriteFile(path, []byte(bad), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := app.LoadConfig(path); err == nil || !strings.Contains(err.Error(), "rate_limit_per_sec") {
		t.Fatalf("negative rate must be rejected, got %v", err)
	}
	// 正值生效
	ok := strings.Replace(cfgText, "watch:", "diagnosis:\n  rate_limit_per_sec: 50\n  rate_limit_burst: 20\nwatch:", 1)
	if err := os.WriteFile(path, []byte(ok), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg2, err := app.LoadConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg2.DiagRateLimitPerSec() != 50 || cfg2.DiagRateLimitBurst() != 20 {
		t.Fatalf("configured values lost: %d/%d", cfg2.DiagRateLimitPerSec(), cfg2.DiagRateLimitBurst())
	}
}
