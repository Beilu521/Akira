package main

// retry:操作者复核后的重跑入口(B12)。默认同快照重试(保留证据版本);
// --snapshot 指定已发布的新快照则产生可追溯的新版本(重新采证)。

import (
	"fmt"
	"path/filepath"
	"time"

	"akira-reference/internal/app"
	"akira-reference/internal/storage"

	"github.com/spf13/cobra"
)

func retryCmd() *cobra.Command {
	var dataDir, incidentID, snapshotID, actor string
	cmd := &cobra.Command{
		Use:   "retry --incident <id> [--snapshot <id>] [--actor <name>]",
		Short: "复核后重跑任务(默认同快照;--snapshot 指定新快照即重新采证)",
		RunE: func(cmd *cobra.Command, args []string) error {
			if incidentID == "" {
				return fmt.Errorf("missing --incident")
			}
			store, err := storage.OpenPlatform(filepath.Join(dataDir, "akira.db"))
			if err != nil {
				return err
			}
			defer store.Close()
			if err := app.NewPlatformService(store).RetryIncident(incidentID, snapshotID, actor); err != nil {
				return err
			}
			mode := "同快照重试"
			if snapshotID != "" {
				mode = "重新采证(snapshot=" + snapshotID + ")"
			}
			fmt.Printf("任务已重排: incident=%s 模式=%s 操作者=%s 时间=%s\n", incidentID, mode, actor,
				time.Now().Format("2006-01-02 15:04:05"))
			return nil
		},
	}
	cmd.Flags().StringVar(&dataDir, "data-dir", "data", "实例数据目录")
	cmd.Flags().StringVar(&incidentID, "incident", "", "事件 ID(必填)")
	cmd.Flags().StringVar(&snapshotID, "snapshot", "", "新快照 ID(重新采证时填)")
	cmd.Flags().StringVar(&actor, "actor", "", "操作者(记入审计台账)")
	return cmd
}
