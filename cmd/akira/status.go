package main

import (
	"fmt"
	"time"

	"akira-reference/internal/app"

	"github.com/spf13/cobra"
)

func statusCmd() *cobra.Command {
	var dataDir string
	var limit int
	var incidentID string
	cmd := &cobra.Command{
		Use:   "status --data-dir data",
		Short: "查看实例运行状态与事件历史(重启后仍可查询)",
		RunE: func(cmd *cobra.Command, args []string) error {
			return runStatus(dataDir, limit, incidentID)
		},
	}
	cmd.Flags().StringVar(&dataDir, "data-dir", "data", "实例数据目录")
	cmd.Flags().IntVar(&limit, "limit", 10, "最近事件显示条数")
	cmd.Flags().StringVar(&incidentID, "incident", "", "查看指定事件的最新诊断报告")
	return cmd
}

func runStatus(dataDir string, limit int, incidentID string) error {
	if incidentID != "" {
		payload, err := app.LatestReport(dataDir, incidentID)
		if err != nil {
			return err
		}
		if payload == "" {
			fmt.Printf("事件 %s 暂无报告\n", incidentID)
			return nil
		}
		fmt.Printf("=== 事件 %s 最新报告 ===\n%s\n", incidentID, payload)
		return nil
	}

	snap, err := app.LoadStatus(dataDir, limit)
	if err != nil {
		return err
	}
	if snap.Lock != nil {
		fmt.Printf("实例: %s (pid=%d lite=%v started=%s)\n",
			snap.Lock.InstanceID, snap.Lock.PID, snap.Lock.Lite, snap.Lock.StartedAt)
	} else {
		fmt.Println("实例: 未运行(历史数据保留)")
	}
	fmt.Printf("事件统计: %v\n", snap.Incidents)
	if len(snap.Recent) == 0 {
		fmt.Println("暂无事件记录")
		return nil
	}
	fmt.Printf("=== 最近 %d 条事件 ===\n", len(snap.Recent))
	for _, inc := range snap.Recent {
		fmt.Printf("[%s] %s rule=%s severity=%s count=%d last=%s\n    %s\n",
			inc.Status, inc.ID, inc.RuleID, inc.Severity, inc.Count,
			time.UnixMilli(inc.LastSeenMS).Format("15:04:05"), inc.Title)
	}
	return nil
}
