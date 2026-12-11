package main

import (
	"fmt"
	"time"

	"akira-reference/internal/app"
	"akira-reference/internal/model"
	"akira-reference/internal/tray"

	"github.com/spf13/cobra"
)

// trayCmd 托盘常驻模式(平台阶段 7):常驻系统托盘展示平台实例状态与事件计数,
// 不启动平台实例;退出只收托盘自身。
func trayCmd() *cobra.Command {
	var dataDir string
	var pollInterval time.Duration
	cmd := &cobra.Command{
		Use:   "tray --data-dir data",
		Short: "系统托盘:常驻托盘展示平台实例状态与事件计数(不启动平台)",
		RunE: func(cmd *cobra.Command, args []string) error {
			return runTray(dataDir, pollInterval)
		},
	}
	cmd.Flags().StringVar(&dataDir, "data-dir", "data", "实例数据目录")
	cmd.Flags().DurationVar(&pollInterval, "poll-interval", 3*time.Second, "状态轮询间隔")
	return cmd
}

func runTray(dataDir string, pollInterval time.Duration) error {
	return tray.Run(tray.Options{
		DataDir:      dataDir,
		Status:       trayStatusFunc(dataDir),
		PollInterval: pollInterval,
		// OnExit 留空:菜单“退出”只退出托盘自身,不 stop 平台实例
	})
}

// trayStatusFunc 把 app.LoadStatus 快照适配成托盘的状态采样:
// running = 实例锁存在;计数取事件统计的 running/succeeded 两档。
// 读取失败时以未运行 + 错误摘要呈现(菜单可见原因,不当成实例已正常停止)。
func trayStatusFunc(dataDir string) tray.StatusFunc {
	return func() (bool, int, int, string) {
		snap, err := app.LoadStatus(dataDir, 0)
		if err != nil {
			return false, 0, 0, fmt.Sprintf("状态读取失败: %v", err)
		}
		return snap.Lock != nil,
			int(snap.Incidents[model.IncidentRunning]),
			int(snap.Incidents[model.IncidentSucceeded]),
			""
	}
}
