package main

// start:一键 Lite 闭环入口(手册 §6.2)。默认前台阻塞,适合终端与系统服务监督。
// --lite 为硬策略:禁止真实模型、Docker 与外部服务端,有凭据也零外呼。

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"syscall"

	"akira-reference/internal/app"
	"akira-reference/internal/httpapi"

	"github.com/spf13/cobra"
)

func startCmd() *cobra.Command {
	var lite, fromStart bool
	cmd := &cobra.Command{
		Use:   "start --config configs/platform.yaml",
		Short: "启动平台实例:采集 → 检测 → 事件 → 诊断 → 报告(前台阻塞)",
		RunE: func(cmd *cobra.Command, args []string) error {
			return runStart(lite, fromStart)
		},
	}
	cmd.Flags().BoolVar(&lite, "lite", false, "Lite 硬策略:禁真实模型/Docker/外部服务,零网络")
	cmd.Flags().BoolVar(&fromStart, "from-start", false, "从文件开头读取既有日志(演示/复盘)")
	return cmd
}

func runStart(lite, fromStart bool) error {
	cfg, err := app.LoadConfig(configFile)
	if err != nil {
		return err
	}
	if lite {
		if err := cfg.EnforceLite(); err != nil {
			return err
		}
	}
	if fromStart {
		cfg.Watch.FromStart = true
	}

	// CLI 是唯一读环境的地方;凭据显式传入,Lite 模式下会被完全忽略
	creds := app.Credentials{
		BaseURL: os.Getenv("OCAGENT_BASE_URL"),
		APIKey:  os.Getenv("OCAGENT_API_KEY"),
		Model:   os.Getenv("OCAGENT_MODEL"),
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	rt, err := app.StartRuntime(cfg, creds, app.WithAPIHandlerFactory(
		func(cfg *app.Config, svc *app.PlatformService) http.Handler {
			return httpapi.NewWithRoles(svc, cfg.Server.AuthToken, cfg.Server.ViewerToken)
		}))
	if err != nil {
		return err
	}
	rt.SetLogf(func(format string, args ...any) { fmt.Printf(format+"\n", args...) })
	fmt.Printf("akira 已启动 mode=%s llm=%s executor=%s\n  config: %s\n  data:   %s\n  watch:  %v\n  Ctrl+C 或 akira stop --data-dir %s 停止\n",
		cfg.Mode, rt.LLMMode(), cfg.Executor.Type, configFile, cfg.DataDir(), cfg.WatchAbsPaths(), cfg.DataDir())

	if err := rt.Run(ctx); err != nil {
		return err
	}
	snap, err := app.LoadStatus(cfg.DataDir(), 0)
	if err == nil {
		fmt.Printf("\n本次运行后累计: %v\n", snap.Incidents)
	}
	return nil
}
