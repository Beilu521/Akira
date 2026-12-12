package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	"akira-reference/internal/app"
	"akira-reference/internal/diagnosis"
	"akira-reference/internal/evidence"
	"akira-reference/internal/executor"
	"akira-reference/internal/model"

	"github.com/spf13/cobra"
)

// diagnoseCmd 是新版诊断引擎的 CLI 适配层:参数解析、告警文件读取、装配调用。
// 库(internal/app、internal/diagnosis)不解析 flags、不读隐式环境。
func diagnoseCmd() *cobra.Command {
	var f diagnoseFlags
	cmd := &cobra.Command{
		Use:   "diagnose --alert <alert.json>",
		Short: "单条告警取证诊断(独立历史入口;输出与平台共用报告门槛)",
		Long: `读取本地 alert JSON + --evidence 目录,走白名单取证工具与任务级快照。
与平台 start 的区别:不订阅日志流、不写平台库/事件/任务状态,只把诊断报告打印到终端。
报告遵循与平台相同的唯一发布门槛(schema2 + 本任务证据引用 + 模型可见行校验);
证据不足或引用无效时输出 needs_review 原因并以非零码退出,不伪装成功。`,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runDiagnose(f)
		},
	}
	cmd.Flags().StringVar(&f.alertPath, "alert", "", "告警 JSON 文件(必填)")
	cmd.Flags().StringVar(&f.evidenceDir, "evidence", "examples/diagnosis/evidence", "证据目录(只读挂载到容器 /evidence)")
	cmd.Flags().StringVar(&f.image, "image", "alpine:3.20", "沙箱镜像")
	cmd.Flags().StringVar(&f.execMode, "exec", "docker", "执行器: docker | mock")
	cmd.Flags().StringVar(&f.llmMode, "llm", "auto", "LLM 客户端: mock | real | auto(mock 硬离线)")
	cmd.Flags().StringVar(&f.mode, "mode", "workflow", "诊断模式: react | workflow | plan")
	cmd.Flags().Float64Var(&f.matchScore, "match-score", 0.2, "runbook 检索命中阈值")
	cmd.Flags().IntVar(&f.maxSteps, "max-steps", 8, "react 循环步数上限")
	return cmd
}

type diagnoseFlags struct {
	alertPath   string
	evidenceDir string
	image       string
	execMode    string
	llmMode     string
	mode        string
	matchScore  float64
	maxSteps    int
}

func runDiagnose(f diagnoseFlags) error {
	if f.alertPath == "" {
		return fmt.Errorf("missing --alert")
	}
	alert, err := loadAlertFile(f.alertPath)
	if err != nil {
		return err
	}
	// CLI 是唯一允许读环境的地方;凭据显式传入装配层(库不读隐式环境)
	eng, llmMode, err := app.Assemble(app.AssembleOptions{
		LLMMode:     f.llmMode,
		LLMBaseURL:  os.Getenv("OCAGENT_BASE_URL"),
		LLMAPIKey:   os.Getenv("OCAGENT_API_KEY"),
		LLMModel:    os.Getenv("OCAGENT_MODEL"),
		ExecMode:    f.execMode,
		Image:       f.image,
		EvidenceDir: f.evidenceDir,
		MatchScore:  f.matchScore,
		MaxSteps:    f.maxSteps,
	})
	if err != nil {
		return err
	}
	eng.Logf = func(format string, args ...any) { fmt.Printf(format, args...) }

	// 历史演示入口(任务3):从 --evidence 目录发布临时快照,走与平台一致的任务级上下文;
	// --exec mock = Native 原生读快照(零 Docker),--exec docker = 一次性容器只读挂载
	absEvidence, err := filepath.Abs(f.evidenceDir)
	if err != nil {
		return err
	}
	var jobExec executor.Executor
	if f.execMode == "docker" {
		jobExec = executor.DockerExecutor{}
	} else {
		jobExec = executor.NativeExecutor{}
	}
	set, err := evidence.CaptureDir(absEvidence, filepath.Dir(absEvidence))
	if err != nil {
		return fmt.Errorf("发布证据快照失败: %w", err)
	}
	defer os.RemoveAll(set.Root)
	jobEng, err := app.BuildJobEngine(eng, model.Job{}, set, jobExec, f.image)
	if err != nil {
		return err
	}

	res, m, err := jobEng.Diagnose(context.Background(), f.mode, alert)
	if err != nil {
		return fmt.Errorf("diagnosis failed: %w", err)
	}
	fmt.Printf("\n=== mode=%s runbook=%s llm=%s sandbox=%s ===\n",
		res.Mode, orDashStr(res.RunbookID), llmMode, f.execMode)
	// A08:独立 diagnose 与平台共用唯一发布门槛 —— 空草稿/伪造引用/未读行
	// 一律 needs_review(原因明确 + 有界原文),不把旧格式或空报告伪装成成功。
	decision := app.PublishReportForSet(res, set, jobEng.ReadLedger)
	fmt.Println("\n=== report ===")
	if decision.CanPublish {
		var pretty any
		if err := json.Unmarshal([]byte(decision.Payload), &pretty); err == nil {
			b, _ := json.MarshalIndent(pretty, "", "  ")
			fmt.Println(string(b))
		} else {
			fmt.Println(decision.Payload)
		}
		fmt.Printf("metrics: llm=%d steps=%d tool_calls=%d\n",
			m.LLMCalls.Load(), m.Steps.Load(), m.ToolCalls.Load())
		return nil
	}
	fmt.Println(decision.Payload)
	fmt.Printf("diagnosis needs_review: %s\n", decision.Reason)
	fmt.Printf("metrics: llm=%d steps=%d tool_calls=%d\n",
		m.LLMCalls.Load(), m.Steps.Load(), m.ToolCalls.Load())
	return fmt.Errorf("diagnosis needs_review: %s", decision.Reason)
}

// loadAlertFile 读取并校验告警文件,必填字段缺失直接拒绝。
func loadAlertFile(path string) (diagnosis.Alert, error) {
	var a diagnosis.Alert
	b, err := os.ReadFile(path)
	if err != nil {
		return a, fmt.Errorf("read alert file: %w", err)
	}
	if err := json.Unmarshal(b, &a); err != nil {
		return a, fmt.Errorf("parse alert JSON: %w", err)
	}
	if a.ID == "" || a.Title == "" {
		return a, fmt.Errorf("alert missing required fields id/title")
	}
	return a, nil
}

func orDashStr(s string) string {
	if s == "" {
		return "-"
	}
	return s
}
