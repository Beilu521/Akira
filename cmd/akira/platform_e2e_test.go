package main

// 任务6:命令行进程级端到端 —— 从编译后的二进制进入 Lite 闭环,
// 不手工注入任何装配;deadline 轮询状态,测试结束清理进程。

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestPlatformE2ECLI(t *testing.T) {
	if testing.Short() {
		t.Skip("short mode")
	}
	// 1. 编译二进制
	bin := filepath.Join(t.TempDir(), "akira-e2e.exe")
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build failed: %v\n%s", err, out)
	}

	// 2. 搭建演示目录:自定义 OOM 场景日志 + Lite 配置
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "configs"), 0o755); err != nil {
		t.Fatal(err)
	}
	oomLog := "2026-12-11 08:00:01 ERROR [k8s] pod oom-service killed: OOMKilled\n" +
		"2026-12-11 08:00:02 ERROR [app] runtime error: out of memory\n"
	if err := os.WriteFile(filepath.Join(root, "oom-e2e.log"), []byte(oomLog), 0o644); err != nil {
		t.Fatal(err)
	}
	cfgText := "mode: lite\nstorage:\n  path: data/akira.db\nwatch:\n  paths: [../oom-e2e.log]\n  from_start: true\n"
	cfgPath := filepath.Join(root, "configs", "platform.yaml")
	if err := os.WriteFile(cfgPath, []byte(cfgText), 0o644); err != nil {
		t.Fatal(err)
	}
	dataDir := filepath.Join(root, "configs", "data")

	// 3. 启动(前台进程)
	cmd := exec.Command(bin, "start", "--config", cfgPath)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	running := true
	defer func() {
		if running {
			_ = cmd.Process.Kill()
		}
	}()

	// 4. 轮询状态直到 succeeded(deadline 30s,不猜固定 sleep)
	deadline := time.Now().Add(30 * time.Second)
	var statusOut string
	for time.Now().Before(deadline) {
		out, err := exec.Command(bin, "status", "--data-dir", dataDir).CombinedOutput()
		if err == nil && strings.Contains(string(out), "succeeded") {
			statusOut = string(out)
			break
		}
		time.Sleep(500 * time.Millisecond)
	}
	if !strings.Contains(statusOut, "succeeded") {
		t.Fatalf("e2e did not reach succeeded: %s", statusOut)
	}
	if !strings.Contains(statusOut, "OOM") {
		t.Fatalf("report lost scenario root cause: %s", statusOut)
	}
	// 快照绑定存在
	entries, _ := os.ReadDir(filepath.Join(dataDir, "evidence"))
	if len(entries) == 0 {
		t.Fatal("no snapshot published")
	}

	// 5. 优雅停止 + 历史保留
	stopOut, err := exec.Command(bin, "stop", "--data-dir", dataDir).CombinedOutput()
	if err != nil {
		t.Fatalf("stop failed: %v\n%s", err, stopOut)
	}
	running = false
	_ = cmd.Wait()

	after, err := exec.Command(bin, "status", "--data-dir", dataDir).CombinedOutput()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(after), "未运行") || !strings.Contains(string(after), "succeeded") {
		t.Fatalf("after-stop status wrong: %s", after)
	}
}
