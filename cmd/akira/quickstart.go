package main

// quickstart:真正的"一行命令"入口。零参数、零外部配置、零外部服务 ——
// 内置 Lite 离线配置 + 自带演示日志,沿真实 StartRuntime 走完整链路,
// 把事件与诊断报告实时渲染到终端。Ctrl+C 优雅退出。
//
// 设计约束(改进计划 §11/§12 的一键启动要求):
//   - 不读 configs/*.yaml,不要求用户先 cp 配置;所有路径由工作目录派生且为绝对路径,
//     不依赖 Config 的私有 configDir(相对路径解析基准)。
//   - Lite 硬策略继续生效:mock LLM + mock executor,无 Docker/网络/K8s/webhook/embedding。
//   - 诊断结果走 A01 后的唯一发布门槛,不绕过任何证据校验。

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"akira-reference/internal/app"
	"akira-reference/internal/diagnosis"
	"akira-reference/internal/model"

	"github.com/spf13/cobra"
)

// 演示日志按场景分成独立文件:每个事件的证据快照只含本类故障,
// mock 取证搜索才能命中正确症状,不会把 OOM/证书误判成磁盘写满。
type quickstartDemoFile struct {
	name    string
	content string
}

var quickstartDemoFiles = []quickstartDemoFile{
	{"app.log", "2026-12-08 09:13:59 INFO  [api] request served path=/api/v1/items cost=12ms\n" +
		"2026-12-08 09:14:01 ERROR [disk] write /data/cache/seg-77.bin: no space left on device\n" +
		"2026-12-08 09:14:02 ERROR [disk] flush failed: no space left on device\n" +
		"2026-12-08 09:14:05 WARN  [gc] cache eviction running, partition /data usage 97%\n"},
	{"oom-service.log", "2026-12-08 09:14:10 ERROR [app] runtime error: out of memory\n" +
		"2026-12-08 09:14:11 ERROR [app] pod web-7f9d killed: OOMKilled\n"},
	{"cert-gw.log", "2026-12-08 09:15:10 ERROR [tls] x509: certificate has expired or is not yet valid\n"},
}

func quickstartCmd() *cobra.Command {
	var workDir string
	cmd := &cobra.Command{
		Use:   "quickstart",
		Short: "一键启动:零配置离线跑起来,自带演示日志,终端实时看诊断(Ctrl+C 退出)",
		RunE: func(cmd *cobra.Command, args []string) error {
			return runQuickstart(workDir)
		},
	}
	cmd.Flags().StringVar(&workDir, "work-dir", ".akira", "演示工作目录(日志、数据库、证据都放这里;可删除后重来)")
	return cmd
}

// buildQuickstartConfig 构造内置 Lite 配置;返回配置与演示日志绝对路径列表。
// 路径全部绝对化,避免依赖 Config 私有的配置目录基准。
func buildQuickstartConfig(work string) (*app.Config, []string) {
	work, _ = filepath.Abs(work)
	paths := make([]string, 0, len(quickstartDemoFiles))
	for _, f := range quickstartDemoFiles {
		paths = append(paths, filepath.Join(work, "logs", f.name))
	}
	cfg := &app.Config{}
	cfg.Mode = "lite"
	cfg.Storage.Path = filepath.Join(work, "data", "akira.db")
	cfg.Watch.Paths = paths
	cfg.Watch.FromStart = true
	cfg.Watch.PollIntervalMS = 500
	cfg.Watch.MaxLineBytes = 65536
	cfg.Incident.AggregateWindowSeconds = 2
	cfg.Diagnosis.Mode = "workflow"
	cfg.LLM.Provider = "mock"
	cfg.Executor.Type = "mock"
	cfg.Executor.OutputLimitBytes = 65536
	cfg.Executor.CommandTimeoutSeconds = 15
	return cfg, paths
}

// ensureQuickstartLog 保证全部演示日志存在;已存在的文件不覆盖(用户可继续追加自己的行)。
func ensureQuickstartLog(work string, paths []string) error {
	for i, logPath := range paths {
		if err := os.MkdirAll(filepath.Dir(logPath), 0o755); err != nil {
			return fmt.Errorf("创建演示日志目录失败: %w", err)
		}
		if _, err := os.Stat(logPath); err == nil {
			continue
		} else if !os.IsNotExist(err) {
			return err
		}
		if err := os.WriteFile(logPath, []byte(quickstartDemoFiles[i].content), 0o644); err != nil {
			return fmt.Errorf("写入演示日志失败: %w", err)
		}
	}
	return nil
}

// formatQuickstartReport 把 schema2 报告渲染成终端可读摘要;兼容 schema1 与待复核载荷。
func formatQuickstartReport(payload string) string {
	payload = strings.TrimSpace(payload)
	if payload == "" || payload == "null" {
		return "  (暂无报告)"
	}
	var v2 diagnosis.ReportV2
	if err := json.Unmarshal([]byte(payload), &v2); err == nil && v2.SchemaVersion == 2 {
		var b strings.Builder
		fmt.Fprintf(&b, "  结论: %s\n", v2.Summary)
		fmt.Fprintf(&b, "  根因: %s [%s]\n", v2.RootCause, v2.Severity)
		for _, ref := range v2.Evidence {
			fmt.Fprintf(&b, "  证据: %s:%d-%d %q\n", ref.ID, ref.StartLine, ref.EndLine, ref.Excerpt)
		}
		if len(v2.Actions) > 0 {
			fmt.Fprintf(&b, "  建议: %s\n", strings.Join(v2.Actions, " | "))
		}
		return strings.TrimRight(b.String(), "\n")
	}
	// 待复核 / 旧格式:抽取顶层可读字段,不倾倒原始 JSON
	var loose struct {
		Summary   string `json:"summary"`
		RootCause string `json:"root_cause"`
		Reason    string `json:"reason"`
		Severity  string `json:"severity"`
	}
	if err := json.Unmarshal([]byte(payload), &loose); err == nil {
		verdict := loose.Summary
		if verdict == "" {
			verdict = "(无摘要)"
		}
		out := "  结论: " + verdict + "\n"
		if loose.Reason != "" {
			out += "  复核原因: " + loose.Reason + "\n"
		}
		if loose.RootCause != "" {
			out += "  说明: " + loose.RootCause + "\n"
		}
		return strings.TrimRight(out, "\n")
	}
	return "  (报告载荷不可解析,已保留在 status 中)"
}

func runQuickstart(work string) error {
	if strings.TrimSpace(work) == "" {
		work = ".akira"
	}
	work, _ = filepath.Abs(work)
	cfg, logPaths := buildQuickstartConfig(work)
	if err := ensureQuickstartLog(work, logPaths); err != nil {
		return err
	}
	dataDir := cfg.DataDir()

	fmt.Println("Akira 一键启动(Lite 离线模式:无 Docker / 无网络 / 无 API Key)")
	fmt.Printf("  工作目录: %s\n", work)
	fmt.Printf("  演示日志: %s\n", strings.Join(logPaths, ", "))
	fmt.Printf("  数据目录: %s\n", dataDir)
	fmt.Println("  平台正在启动,诊断结果会实时打印在下方;向任一演示日志追加一行即可触发新诊断。")
	fmt.Println("  停止: Ctrl+C。重新启动: akira quickstart(历史数据保留)。")
	fmt.Println(strings.Repeat("-", 60))

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	rt, err := app.StartRuntime(cfg, app.Credentials{})
	if err != nil {
		return err
	}
	rt.SetLogf(func(format string, args ...any) {
		fmt.Printf(format+"\n", args...)
	})

	// 渲染循环:按 (事件ID,状态) 去重,只在终态变化时打印报告。
	printed := map[string]bool{}
	ticker := time.NewTicker(700 * time.Millisecond)
	defer ticker.Stop()
	render := func() {
		snap, err := app.LoadStatus(dataDir, 50)
		if err != nil {
			return
		}
		for _, inc := range snap.Recent {
			terminal := inc.Status == model.IncidentSucceeded ||
				inc.Status == model.IncidentNeedsReview ||
				inc.Status == model.IncidentFailed
			if !terminal {
				continue
			}
			key := inc.ID + "|" + inc.Status
			if printed[key] {
				continue
			}
			printed[key] = true
			payload, _ := app.LatestReport(dataDir, inc.ID)
			fmt.Printf("\n[%s] 事件 %s (规则 %s / %s)\n", inc.Status, inc.ID, inc.RuleID, inc.Severity)
			fmt.Printf("  日志: %s\n", inc.Title)
			fmt.Println(formatQuickstartReport(payload))
		}
	}

	// 启动后先渲染一次(演示日志 from_start,可能已处理完),再按 ticker 跟进。
	render()
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				render()
			}
		}
	}()

	runErr := rt.Run(ctx)
	fmt.Println(strings.Repeat("-", 60))
	fmt.Println("已停止。历史数据仍在该工作目录,重新运行 akira quickstart 可继续查看。")
	return runErr
}

// rootQuickstartCommandsForTest 暴露根命令名集合,供注册测试使用。
func rootQuickstartCommandsForTest() []string {
	names := make([]string, 0)
	for _, c := range newRootCommand().Commands() {
		names = append(names, c.Name())
	}
	return names
}
