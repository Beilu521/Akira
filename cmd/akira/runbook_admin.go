package main

// runbook-candidates / runbook-add / runbook-approve / runbook-retire:D02 的候选管理入口。
// 误诊/缺证据/反思整理为候选(draft),人工批准后下次启动并入检索(approved),
// 退役(retired)即回滚 —— 不允许复活,复验走新版本候选。

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	"akira-reference/internal/app"
	"akira-reference/internal/storage"

	"github.com/spf13/cobra"
)

func openCandidateStore(dataDir string) (*storage.SQLiteStore, func(), error) {
	store, err := storage.OpenPlatform(filepath.Join(dataDir, "akira.db"))
	if err != nil {
		return nil, nil, err
	}
	return store, func() { _ = store.Close() }, nil
}

func runbookCandidatesCmd() *cobra.Command {
	var status string
	cmd := &cobra.Command{
		Use:   "runbook-candidates [--status draft|approved|retired]",
		Short: "查看 Runbook 候选与版本(误诊/反思整理,人工批准后并入检索)",
		RunE: func(cmd *cobra.Command, args []string) error {
			store, done, err := openCandidateStore("data")
			if err != nil {
				return err
			}
			defer done()
			list, err := store.ListRunbookCandidates(status, 100)
			if err != nil {
				return err
			}
			if len(list) == 0 {
				fmt.Println("暂无候选")
				return nil
			}
			for _, c := range list {
				fmt.Printf("[#%d %s] id=%s base=%s v%d reviewer=%s\n    原因: %s\n    指引: %s\n",
					c.ID, c.Status, c.RbID, c.BaseRunbookID, c.Version, c.Reviewer, c.Reason, c.Guidance)
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&status, "status", "", "按状态过滤(draft/approved/retired)")
	return cmd
}

func runbookAddCmd() *cobra.Command {
	var rbID, base, title, guidance, reason, stepsFile string
	cmd := &cobra.Command{
		Use:   "runbook-add --id <rb-id> --title <t> --reason <why> [--base <existing>] [--steps-file steps.json]",
		Short: "创建候选条目(draft;变更原因注明误诊/缺证据/反思)",
		RunE: func(cmd *cobra.Command, args []string) error {
			if rbID == "" || title == "" || reason == "" {
				return fmt.Errorf("missing --id / --title / --reason")
			}
			steps := "[]"
			if stepsFile != "" {
				b, err := os.ReadFile(stepsFile)
				if err != nil {
					return err
				}
				var parsed []map[string]any
				if err := json.Unmarshal(b, &parsed); err != nil {
					return fmt.Errorf("steps 文件须为 Step 数组 JSON: %w", err)
				}
				steps = string(b)
			}
			store, done, err := openCandidateStore("data")
			if err != nil {
				return err
			}
			defer done()
			version := int64(1)
			if existing, _ := store.ListRunbookCandidates("", 500); existing != nil {
				for _, c := range existing {
					if c.BaseRunbookID == base && c.Version >= version {
						version = c.Version + 1
					}
				}
			}
			c := &storage.RunbookCandidate{RbID: rbID, BaseRunbookID: base, Version: version,
				Title: title, Guidance: guidance, StepsJSON: steps, Reason: reason}
			if err := store.SaveRunbookCandidate(c); err != nil {
				return err
			}
			fmt.Printf("候选已创建: #%d id=%s version=%d status=draft(批准后下次启动并入检索)\n", c.ID, c.RbID, c.Version)
			return nil
		},
	}
	cmd.Flags().StringVar(&rbID, "id", "", "候选 Runbook ID(必填,全局唯一)")
	cmd.Flags().StringVar(&base, "base", "", "基于哪个现有 runbook(空=新增)")
	cmd.Flags().StringVar(&title, "title", "", "标题(必填)")
	cmd.Flags().StringVar(&guidance, "guidance", "", "知识指引")
	cmd.Flags().StringVar(&reason, "reason", "", "变更原因(必填:误诊/缺证据/反思)")
	cmd.Flags().StringVar(&stepsFile, "steps-file", "", "Step 数组 JSON 文件(可选)")
	return cmd
}

func runbookApproveCmd() *cobra.Command {
	var id int64
	var reviewer, evalCases string
	var force bool
	cmd := &cobra.Command{
		Use:   "runbook-approve --id <n> --reviewer <name> [--eval-cases cases.jsonl]",
		Short: "批准候选(可选先跑标注集评估,Top-1 下降拒绝;须填审核人留审计)",
		RunE: func(cmd *cobra.Command, args []string) error {
			if reviewer == "" {
				return fmt.Errorf("missing --reviewer")
			}
			store, done, err := openCandidateStore("data")
			if err != nil {
				return err
			}
			defer done()
			summary, err := app.ApproveCandidateWithGate(store, id, reviewer, evalCases, force)
			if summary != "" {
				fmt.Println(summary)
			}
			if err != nil {
				return err
			}
			fmt.Printf("候选 #%d 已批准(下次启动并入检索)。历史报告按 RunbookID 可追溯当时版本。\n", id)
			return nil
		},
	}
	cmd.Flags().Int64Var(&id, "id", 0, "候选编号(必填)")
	cmd.Flags().StringVar(&reviewer, "reviewer", "", "审核人(必填)")
	cmd.Flags().StringVar(&evalCases, "eval-cases", "", "批准前评估用的标注集(JSONL,可选)")
	cmd.Flags().BoolVar(&force, "force", false, "跳过评估下降的拒绝(谨慎使用)")
	return cmd
}

func runbookRetireCmd() *cobra.Command {
	var id int64
	var reviewer string
	cmd := &cobra.Command{
		Use:   "runbook-retire --id <n> --reviewer <name>",
		Short: "退役已批准候选(回滚:下次启动不再并入检索)",
		RunE: func(cmd *cobra.Command, args []string) error {
			if reviewer == "" {
				return fmt.Errorf("missing --reviewer")
			}
			store, done, err := openCandidateStore("data")
			if err != nil {
				return err
			}
			defer done()
			if err := store.SetRunbookCandidateStatus(id, storage.RunbookRetired, reviewer); err != nil {
				return err
			}
			fmt.Printf("候选 #%d 已退役。修复请创建新版本候选(rb_id 不同),不允许复活旧版本。\n", id)
			return nil
		},
	}
	cmd.Flags().Int64Var(&id, "id", 0, "候选编号(必填)")
	cmd.Flags().StringVar(&reviewer, "reviewer", "", "审核人(必填)")
	return cmd
}
