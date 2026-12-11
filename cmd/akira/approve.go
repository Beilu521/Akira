package main

// approve / approvals:审批修复里程碑的 CLI 入口。
// 审批只记录授权事实(谁、何时、批准了报告里的哪条建议动作),
// 不自动执行任何修复动作 —— 破坏性操作永远需要人另行执行。

import (
	"fmt"
	"time"

	"akira-reference/internal/app"

	"github.com/spf13/cobra"
)

func approveCmd() *cobra.Command {
	var dataDir, incidentID, approver, note string
	var actionIndex int64
	cmd := &cobra.Command{
		Use:   "approve --incident <id> --action <n> --approver <name>",
		Short: "审批事件报告中的建议动作(仅记账,不执行修复)",
		RunE: func(cmd *cobra.Command, args []string) error {
			if incidentID == "" || approver == "" {
				return fmt.Errorf("missing --incident / --approver")
			}
			action, err := app.GrantApprovalCLI(dataDir, incidentID, actionIndex, approver, note)
			if err != nil {
				return err
			}
			fmt.Printf("审批已记录: incident=%s action=#%d approver=%s\n  动作: %s\n(本命令不执行修复动作;执行仍需人工按动作内容操作)\n",
				incidentID, actionIndex, approver, action)
			return nil
		},
	}
	cmd.Flags().StringVar(&dataDir, "data-dir", "data", "实例数据目录")
	cmd.Flags().StringVar(&incidentID, "incident", "", "事件 ID(必填)")
	cmd.Flags().Int64Var(&actionIndex, "action", 0, "建议动作下标(报告 actions 数组,从 0 起)")
	cmd.Flags().StringVar(&approver, "approver", "", "审批人(必填)")
	cmd.Flags().StringVar(&note, "note", "", "备注")
	return cmd
}

func approvalsCmd() *cobra.Command {
	var dataDir, incidentID string
	var limit int
	cmd := &cobra.Command{
		Use:   "approvals --data-dir data",
		Short: "查看审批台账",
		RunE: func(cmd *cobra.Command, args []string) error {
			list, err := app.ListApprovalsCLI(dataDir, incidentID, limit)
			if err != nil {
				return err
			}
			if len(list) == 0 {
				fmt.Println("暂无审批记录")
				return nil
			}
			for _, a := range list {
				fmt.Printf("[%s] %s action=#%d approver=%s at=%s\n    %s\n",
					a.Status, a.IncidentID, a.ActionIndex, a.Approver,
					time.UnixMilli(a.CreatedMS).Format("2006-01-02 15:04:05"), a.ActionText)
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&dataDir, "data-dir", "data", "实例数据目录")
	cmd.Flags().StringVar(&incidentID, "incident", "", "按事件过滤(可选)")
	cmd.Flags().IntVar(&limit, "limit", 20, "显示条数")
	return cmd
}
