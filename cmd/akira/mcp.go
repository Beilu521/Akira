package main

import (
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"akira-reference/internal/app"
	"akira-reference/internal/config"
	"akira-reference/internal/mcp"

	"github.com/spf13/cobra"
)

// mcp 工具白名单:只暴露 日志取证 + 经验检索/沉淀(知识库读写)。
// 不含 list_files/read_file 这类通用文件系统工具:MCP 客户端(如 Claude Desktop)
// 通常自带文件能力,重复暴露只会扩大攻击面 —— 工具暴露也要讲最小权限
var mcpToolNames = map[string]bool{
	"get_current_time":      true,
	"read_log_context":      true,
	"grep_log":              true,
	"detect_anomalies":      true,
	"query_alert_history":   true,
	"query_similar_history": true,
	"search_knowledge":      true,
	"save_knowledge":        true,
}

func mcpCmd() *cobra.Command {
	var dataDir string
	cmd := &cobra.Command{
		Use:   "mcp",
		Short: "MCP 服务器:把 Akira 的日志工具暴露给任意 MCP 客户端(Claude Desktop 等)",
		Long: `以 stdio 方式运行 MCP(Model Context Protocol)服务器。

在 MCP 客户端(如 Claude Desktop)的配置中加入:
  {"mcpServers": {"akira": {"command": "akira.exe", "args": ["mcp"]}}}
之后客户端即可直接调用 Akira 的日志取证/知识库工具。

同一套工具,三种入口:ReAct Agent(自动编排)/ HTTP API / MCP(标准协议)。
stdout 是协议通道,日志一律走 stderr(--verbose 可看 debug)。`,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runMCP(dataDir)
		},
	}
	cmd.Flags().StringVar(&dataDir, "data-dir", "data", "平台数据目录(platform_* 只读工具查询用)")
	return cmd
}

func runMCP(dataDir string) error {
	cfg, err := config.Load(configFile)
	if err != nil {
		return err
	}
	d, err := buildDeps(cfg, mockFlag)
	if err != nil {
		return err
	}
	defer closeStore(d)

	// 按白名单筛选工具并转成 MCP 形状(元数据与执行器直接复用内部 tools.Tool)
	var mcpTools []mcp.Tool
	for _, t := range d.tools {
		if mcpToolNames[t.Name()] {
			mcpTools = append(mcpTools, mcp.Tool{
				Name:        t.Name(),
				Description: t.Description(),
				Schema:      t.Schema(),
				Handler:     t.Execute,
			})
		}
	}

	// 平台链路只读工具(阶段7):状态与报告查询,无副作用
	mcpTools = append(mcpTools, platformMCPTools(dataDir)...)

	// Ctrl+C:取消 ctx(stdio 服务器在等 stdin 时会随父进程关闭 stdin 自然退出)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	server := mcp.New("akira", version, mcpTools)
	slog.Info("MCP 服务器已就绪(stdio)", "tools", len(mcpTools))
	return server.Serve(ctx, os.Stdin, os.Stdout)
}

// platformMCPTools 构建平台只读查询工具;两参: {"data_dir"?, "limit"?} / {"data_dir"?, "incident_id"}。
func platformMCPTools(dataDir string) []mcp.Tool {
	getString := func(args map[string]interface{}, key, def string) string {
		if v, ok := args[key].(string); ok && v != "" {
			return v
		}
		return def
	}
	return []mcp.Tool{
		{
			Name:        "platform_status",
			Description: "查询 Akira 平台实例运行状态、事件统计与最近事件(只读)",
			Schema: map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"data_dir": map[string]interface{}{"type": "string", "description": "平台数据目录,默认 " + dataDir},
					"limit":    map[string]interface{}{"type": "integer", "description": "最近事件条数,默认 20"},
				},
			},
			Handler: func(args map[string]interface{}) (string, error) {
				limit := 20
				if v, ok := args["limit"].(float64); ok {
					limit = int(v)
				}
				out, err := app.PlatformStatusMCP(getString(args, "data_dir", dataDir), limit)
				if err != nil {
					return "", err
				}
				b, _ := json.Marshal(out)
				return string(b), nil
			},
		},
		{
			Name:        "platform_incident",
			Description: "查询指定事件的详情与最新诊断报告 JSON(只读)",
			Schema: map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"data_dir":    map[string]interface{}{"type": "string", "description": "平台数据目录,默认 " + dataDir},
					"incident_id": map[string]interface{}{"type": "string", "description": "事件 ID"},
				},
				"required": []string{"incident_id"},
			},
			Handler: func(args map[string]interface{}) (string, error) {
				out, err := app.IncidentDetailMCP(getString(args, "data_dir", dataDir), getString(args, "incident_id", ""))
				if err != nil {
					return "", err
				}
				b, _ := json.Marshal(out)
				return string(b), nil
			},
		},
	}
}
