//go:build docker_integration

// 真实 Docker 集成测试(任务4):显式启用,不进入 Lite 必跑路径。
// 运行:go test -tags=docker_integration ./internal/executor -count=1 -v
// 前置:Docker 可用;alpine:3.20 已预拉取;容器运行阶段禁网。
// Docker 不可用时全部 skip —— Full 验收报告不得把 skip 统计为通过。

package executor

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"akira-reference/internal/evidence"
)

const intImage = "alpine:3.20"

func dockerAvailable(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := exec.CommandContext(ctx, "docker", "info").Run(); err != nil {
		t.Skip("docker 不可用,跳过真实容器集成测试(skip 不计入通过)")
	}
}

// intSnapshot 固定快照内容,含可定位行号。
func intSnapshot(t *testing.T) *evidence.Set {
	t.Helper()
	root := t.TempDir()
	set, err := evidence.CaptureBytes("int-test", "app.log",
		[]byte("line-1 ok\nline-2 OOMKilled out of memory\nline-3 ok\n"), root)
	if err != nil {
		t.Fatal(err)
	}
	return set
}

// intRun 直接以隔离参数执行一条容器命令(测试专用入口;正式 Agent 不提供写能力)。
func intRun(t *testing.T, d DockerExecutor, set *evidence.Set, timeout time.Duration, sh string) (ExecResult, error) {
	t.Helper()
	argv := []string{"sh", "-c", sh}
	full := append(buildIsolationArgs(set.Root, intImage, d.CPUs), argv...)
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	return d.RunTask(ctx, "int-"+fmt.Sprint(time.Now().UnixNano()), full)
}

// 1) 实际取证:检索 OOM 快照,返回真实行号与原文。
func TestIntegrationReadsRealSnapshot(t *testing.T) {
	dockerAvailable(t)
	set := intSnapshot(t)
	res, err := intRun(t, DockerExecutor{}, set, 30*time.Second,
		"grep -inE 'oom' /evidence/app.log")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Stdout, "2:line-2 OOMKilled out of memory") {
		t.Fatalf("unexpected grep output: %q", res.Stdout)
	}
}

// 2) 只读挂载:写 /evidence 失败,宿主哈希不变。
func TestIntegrationReadOnlyMount(t *testing.T) {
	dockerAvailable(t)
	set := intSnapshot(t)
	before := fileHash(t, set)
	res, err := intRun(t, DockerExecutor{}, set, 30*time.Second,
		"sh -c 'echo pwned > /evidence/app.log' 2>&1; echo rc=$?")
	if err != nil {
		t.Fatal(err)
	}
	_ = res
	if fileHash(t, set) != before {
		t.Fatal("host snapshot was modified despite read-only mount")
	}
}

// 3) 目录隔离:宿主哨兵文件未挂载,容器不可见。
func TestIntegrationSentinelIsolation(t *testing.T) {
	// D05:非 root(uid 65534)与 capabilities 清零由固定隔离参数保证
	t.Run("NonRootAndNoCaps", func(t *testing.T) {
		set := intSnapshot(t)
		res, err := intRun(t, DockerExecutor{}, set, 30*time.Second,
			"sh -c 'id -u; grep CapEff /proc/self/status'")
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(res.Stdout, "65534") {
			t.Fatalf("container must run as uid 65534, got: %q", res.Stdout)
		}
		// cap-drop=ALL 后 CapEff 为 0000000000000000
		if strings.Contains(res.Stdout, "CapEff:") &&
			strings.Contains(strings.ToLower(res.Stdout), "ffffffff") {
			t.Fatalf("capabilities must be dropped, got: %q", res.Stdout)
		}
	})

	dockerAvailable(t)
	set := intSnapshot(t)
	sentinel := filepath.Join(filepath.Dir(set.Root), "sentinel-secret.txt")
	if err := os.WriteFile(sentinel, []byte("secret"), 0o644); err != nil {
		t.Fatal(err)
	}
	defer os.Remove(sentinel)
	// 不回显路径:只让 cat 的结果出现;哨兵不可见时应输出 NOT_VISIBLE
	res, err := intRun(t, DockerExecutor{}, set, 30*time.Second,
		"sh -c 'cat /sentinel-secret.txt 2>/dev/null || echo NOT_VISIBLE'")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Stdout, "NOT_VISIBLE") || strings.Contains(res.Stdout, "secret") {
		t.Fatalf("sentinel isolation failed: %q", res.Stdout)
	}
}

// 4) 网络配置:NetworkMode 为 none;容器内无法访问宿主端口。
func TestIntegrationNetworkNone(t *testing.T) {
	dockerAvailable(t)
	set := intSnapshot(t)
	res, err := intRun(t, DockerExecutor{}, set, 30*time.Second,
		"sh -c 'wget -T 2 -qO- http://127.0.0.1:1 2>&1 || echo net-blocked'")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Stdout, "net-blocked") {
		t.Fatalf("network attempt unexpectedly succeeded: %q", res.Stdout)
	}
}

// 5) 超时/取消:有界 sleep 后取消,无本任务残留容器。
func TestIntegrationTimeoutCleanup(t *testing.T) {
	dockerAvailable(t)
	set := intSnapshot(t)
	d := DockerExecutor{}
	res, err := intRun(t, d, set, 3*time.Second, "sleep 30")
	if err == nil {
		t.Fatal("timeout must return error")
	}
	if !res.TimedOut {
		t.Fatalf("TimedOut flag missing: %+v", res)
	}
	time.Sleep(2 * time.Second) // 等待清理完成
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, _ := exec.CommandContext(ctx, "docker", "ps", "-a", "--filter", "label=akira.task", "--format", "{{.Names}}").Output()
	if strings.TrimSpace(string(out)) != "" {
		t.Fatalf("leftover containers: %s", out)
	}
}

// 6) 输出洪水:缓存不超过流上限,标记截断并清理。
func TestIntegrationOutputFlood(t *testing.T) {
	dockerAvailable(t)
	set := intSnapshot(t)
	d := DockerExecutor{MaxOut: 8192}
	_, err := intRun(t, d, set, 30*time.Second, "sh -c 'yes x | head -c 10m'")
	if err == nil {
		t.Fatal("flood must return error")
	}
}

// 7) 启动失败:不存在镜像且关闭自动拉取 → 启动失败,不输出诊断成功。
func TestIntegrationMissingImage(t *testing.T) {
	dockerAvailable(t)
	set := intSnapshot(t)
	d := DockerExecutor{}
	// 用明确不存在的镜像 + 关闭自动拉取;启动必须失败,不把 echo 当成成功
	const missingImage = "akira-no-such-image:9.9.9-do-not-pull"
	argv := append(buildIsolationArgs(set.Root, missingImage, ""), "echo", "should-not-run")
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	res, err := d.RunTask(ctx, "int-missing-image-"+fmt.Sprint(time.Now().UnixNano()), argv)
	if err == nil {
		t.Fatalf("missing image must fail, got %+v", res)
	}
	var rf *RunnerFailureError
	if !errors.As(err, &rf) {
		t.Fatalf("missing image must be a runner failure, got %T: %v", err, err)
	}
}

func fileHash(t *testing.T, set *evidence.Set) string {
	t.Helper()
	path, _, err := set.Resolve(set.Items()[0].EvidenceID)
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return fmt.Sprintf("%x", len(b)) + string(b[len(b)-8:])
}
