package main

// C09:安装/演示配置 —— 工作目录含空格仍可用;版本命令有输出。

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"akira-reference/internal/app"
)

func TestC09WorkspaceWithSpaces(t *testing.T) {
	base := filepath.Join(t.TempDir(), "akira demo with spaces")
	cfg, paths := buildQuickstartConfig(base)
	if err := ensureQuickstartLog(base, paths); err != nil {
		t.Fatalf("space path setup: %v", err)
	}
	for _, p := range paths {
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("log under space path missing: %s %v", p, err)
		}
	}
	// 相对路径解析:storage/watch 都在含空格目录内
	if !strings.Contains(cfg.StoragePath(), "akira demo with spaces") {
		t.Fatalf("storage path lost space component: %s", cfg.StoragePath())
	}
	for _, p := range cfg.WatchAbsPaths() {
		if !strings.Contains(p, "akira demo with spaces") {
			t.Fatalf("watch path lost space component: %s", p)
		}
	}
	// 真正启动 Lite(不跑 worker,已取消 ctx 走关停)验证配置可用
	rt, err := app.StartRuntime(cfg, app.Credentials{})
	if err != nil {
		t.Fatalf("start with space path: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_ = rt.Run(ctx)
}

func TestC09VersionCommandHasOutput(t *testing.T) {
	// version 用 fmt.Printf 输出到 os.Stdout;用管道捕获
	old := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = w
	cmd := newRootCommand()
	cmd.SetArgs([]string{"version"})
	execErr := cmd.Execute()
	_ = w.Close()
	os.Stdout = old
	var buf bytes.Buffer
	_, _ = buf.ReadFrom(r)
	if execErr != nil {
		t.Fatal(execErr)
	}
	if !strings.Contains(buf.String(), "akira-reference") {
		t.Fatalf("version output = %q", buf.String())
	}
}
