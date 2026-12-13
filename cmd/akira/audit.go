package main

// audit:查询写操作审计台账(迭代 A)。审批/重试在 service 层自动落库,
// 本命令按动作/条数过滤,输出时间倒序的留痕记录。

import (
	"fmt"
	"path/filepath"
	"time"

	"akira-reference/internal/storage"

	"github.com/spf13/cobra"
)

func auditCmd() *cobra.Command {
	var dataDir, action string
	var limit int
	cmd := &cobra.Command{
		Use:   "audit [--action approve|retry] [--limit 20]",
		Short: "查看写操作审计台账(审批/重试的持久留痕)",
		RunE: func(cmd *cobra.Command, args []string) error {
			store, err := storage.OpenPlatform(filepath.Join(dataDir, "akira.db"))
			if err != nil {
				return err
			}
			defer store.Close()
			list, err := store.ListAudit(action, limit)
			if err != nil {
				return err
			}
			if len(list) == 0 {
				fmt.Println("暂无审计记录")
				return nil
			}
			for _, e := range list {
				fmt.Printf("[%s] %s actor=%s role=%s incident=%s\n    %s\n",
					time.UnixMilli(e.CreatedMS).Format("2006-01-02 15:04:05"),
					e.Action, e.Actor, e.Role, e.IncidentID, e.Detail)
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&dataDir, "data-dir", "data", "实例数据目录")
	cmd.Flags().StringVar(&action, "action", "", "按动作过滤(approve/retry)")
	cmd.Flags().IntVar(&limit, "limit", 20, "显示条数")
	return cmd
}
