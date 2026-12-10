package main

// A02 回归:DockerExecutor 必须区分"容器内命令的正常非零退出"(取证结果)
// 与"运行器层失败"(docker/镜像/可执行文件问题,125/126/127),后者不能当成功。
// A03 回归:输出捕获必须有流式硬上限,洪水触发终止且宿主内存有界。

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"
)

// TestMain 供本测试二进制以子进程方式重入:父进程设置 AKIRA_TEST_CHILD 后,
// 子进程在这里按脚本退出,模拟 docker run 的各种退出码与输出洪水。
func TestMain(m *testing.M) {
	switch child := os.Getenv("AKIRA_TEST_CHILD"); {
	case child == "flood":
		for {
			fmt.Print(strings.Repeat("x", 4096)) // 无限洪水,直到被父进程终止
		}
	case strings.HasPrefix(child, "exit"):
		var code int
		if _, err := fmt.Sscanf(child, "exit%d", &code); err == nil {
			os.Exit(code)
		}
	}
	os.Exit(m.Run())
}

// TestRunPreservesCommandExitCodes 容器内命令正常非零退出(如 grep 无匹配 exit 1):
// 不是失败,但退出码是证据的一部分,必须在输出中显式标注。
func TestRunPreservesCommandExitCodes(t *testing.T) {
	d := DockerExecutor{MaxOut: 4096}
	for _, mode := range []string{"exit1", "exit2"} {
		t.Run(mode, func(t *testing.T) {
			t.Setenv("AKIRA_TEST_CHILD", mode)
			out, err := d.Run(context.Background(), []string{os.Args[0]})
			if err != nil {
				t.Fatalf("正常非零退出不应报错: %v", err)
			}
			want := "\n[command exit code: " + strings.TrimPrefix(mode, "exit") + "]"
			if !strings.HasSuffix(out, want) {
				t.Fatalf("输出未标注退出码: %q", out)
			}
		})
	}
}

// TestRunRunnerFailureExitCodes 125/126/127 属于运行器层失败,必须报错而非吞掉,
// 否则上层 replan/告警永远不会触发。
func TestRunRunnerFailureExitCodes(t *testing.T) {
	d := DockerExecutor{MaxOut: 4096}
	for _, mode := range []string{"exit125", "exit126", "exit127"} {
		t.Run(mode, func(t *testing.T) {
			t.Setenv("AKIRA_TEST_CHILD", mode)
			_, err := d.Run(context.Background(), []string{os.Args[0]})
			if err == nil {
				t.Fatal("运行器层失败被当作成功")
			}
			var fe *RunnerFailureError
			if !errors.As(err, &fe) {
				t.Fatalf("错误未标记为运行器失败: %v", err)
			}
		})
	}
}

// TestRunOutputFloodBounded 输出洪水必须被流式硬上限拦住:触发终止、内存有界、错误可识别。
func TestRunOutputFloodBounded(t *testing.T) {
	d := DockerExecutor{MaxOut: 8192}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	t.Setenv("AKIRA_TEST_CHILD", "flood")
	out, err := d.Run(ctx, []string{os.Args[0]})
	if !errors.Is(err, ErrOutputFlood) {
		t.Fatalf("期望 ErrOutputFlood, got %v", err)
	}
	if int64(len(out)) > 3*8192 {
		t.Fatalf("输出未受约束: %d bytes", len(out))
	}
}
