package app_test

// A09 迭代:诊断预算可配置(diagnosis.max_llm_calls / max_tool_calls),缺省 8/16。

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"akira-reference/internal/app"
	"akira-reference/internal/model"
	"akira-reference/internal/storage"
)

func TestBudgetConfigDefaultsAndValidation(t *testing.T) {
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
	if cfg.DiagMaxLLMCalls() != 8 || cfg.DiagMaxToolCalls() != 16 {
		t.Fatalf("defaults = %d/%d, want 8/16", cfg.DiagMaxLLMCalls(), cfg.DiagMaxToolCalls())
	}
	// 显式 0 拒绝
	bad := strings.Replace(cfgText, "watch:", "diagnosis:\n  max_llm_calls: 0\nwatch:", 1)
	if err := os.WriteFile(path, []byte(bad), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := app.LoadConfig(path); err == nil || !strings.Contains(err.Error(), "max_llm_calls") {
		t.Fatalf("max_llm_calls=0 must be rejected, got %v", err)
	}
}

func TestBudgetConfigAppliedToEngine(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "app.log")
	if err := os.WriteFile(logPath, []byte("ERROR no space left on device\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfgText := "mode: lite\nstorage:\n  path: " + filepath.Join(dir, "d", "akira.db") + "\n" +
		"watch:\n  paths: [" + logPath + "]\n  from_start: true\n" +
		"diagnosis:\n  mode: react\n  max_llm_calls: 1\n  max_tool_calls: 1\n"
	path := filepath.Join(dir, "platform.yaml")
	if err := os.WriteFile(path, []byte(cfgText), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := app.LoadConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	rt, err := app.StartRuntime(cfg, app.Credentials{})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()
	_ = rt.Run(ctx)
	// 预算 1/1 下 react 循环被中止 → 任务 failed(不可重试),不伪装成功
	store, err := storage.OpenPlatform(filepath.Join(cfg.DataDir(), "akira.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	jobs, _ := store.RecentJobs(5)
	if len(jobs) == 0 {
		t.Fatal("no job produced")
	}
	if jobs[0].State != model.JobFailed && jobs[0].State != model.JobNeedsReview {
		t.Fatalf("tight budget must stop the loop to a terminal state, got %s", jobs[0].State)
	}
	if jobs[0].LastErrorCode != "" && jobs[0].LastErrorCode != "internal" &&
		jobs[0].LastErrorCode != "report_validation_failed" {
		t.Fatalf("unexpected error code: %s", jobs[0].LastErrorCode)
	}
}
