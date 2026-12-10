package main

import (
	"fmt"
	"time"

	"akira-reference/internal/app"

	"github.com/spf13/cobra"
)

func stopCmd() *cobra.Command {
	var dataDir string
	var timeout time.Duration
	cmd := &cobra.Command{
		Use:   "stop --data-dir data",
		Short: "请求停止目标数据目录中的实例(token 校验,优雅关停)",
		RunE: func(cmd *cobra.Command, args []string) error {
			return runStop(dataDir, timeout)
		},
	}
	cmd.Flags().StringVar(&dataDir, "data-dir", "data", "实例数据目录")
	cmd.Flags().DurationVar(&timeout, "timeout", 15*time.Second, "等待关停的最长时间")
	return cmd
}

func runStop(dataDir string, timeout time.Duration) error {
	if err := app.RequestStop(dataDir); err != nil {
		return err
	}
	fmt.Println("停止请求已发送,等待实例退出...")
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if _, err := app.ReadInstanceLock(dataDir); err != nil {
			fmt.Println("实例已停止(锁已释放,历史保留)")
			return nil
		}
		time.Sleep(200 * time.Millisecond)
	}
	return fmt.Errorf("等待超时:实例 %s 仍未退出,可检查进程状态后重试", dataDir)
}
