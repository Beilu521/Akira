package main

// playbook:按事件输出人工修复预案(D06)。依据=报告证据引用,
// 前置条件/影响范围/回滚来自命中的 Runbook;审批仅记账,执行永远由人。

import (
	"fmt"
	"path/filepath"

	"akira-reference/internal/app"
	"akira-reference/internal/storage"

	"github.com/spf13/cobra"
)

func playbookCmd() *cobra.Command {
	var dataDir, incidentID string
	cmd := &cobra.Command{
		Use:   "playbook --incident <id>",
		Short: "输出人工修复预案(带证据依据/前置条件/影响范围/回滚;不自动执行)",
		RunE: func(cmd *cobra.Command, args []string) error {
			if incidentID == "" {
				return fmt.Errorf("missing --incident")
			}
			payload, err := app.LatestReport(dataDir, incidentID)
			if err != nil {
				return err
			}
			if payload == "" {
				return fmt.Errorf("事件 %s 暂无报告,无法生成预案", incidentID)
			}
			store, err := storage.OpenPlatform(filepath.Join(dataDir, "akira.db"))
			if err != nil {
				return err
			}
			defer store.Close()
			inc, err := store.GetIncident(incidentID)
			if err != nil {
				return err
			}
			out, err := app.RenderPlaybook(inc, payload)
			if err != nil {
				return err
			}
			fmt.Print(out)
			fmt.Println("(审批台账: akira approvals --incident " + incidentID + ";审批不触发执行)")
			return nil
		},
	}
	cmd.Flags().StringVar(&dataDir, "data-dir", "data", "实例数据目录")
	cmd.Flags().StringVar(&incidentID, "incident", "", "事件 ID(必填)")
	return cmd
}
