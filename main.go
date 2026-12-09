package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
)

func main() {
	if len(os.Args) < 2 {
		if consoleDetached() {
			// windowsgui 构建双击启动：无控制台可显示，直接进托盘
			if err := runTray(defaultTrayConfig()); err != nil {
				_ = os.WriteFile("tray-error.log", []byte(err.Error()), 0o644)
				os.Exit(1)
			}
			return
		}
		printBanner()
		usage()
		return
	}
	switch os.Args[1] {
	case "diagnose":
		runDiagnose(os.Args[2:])
	case "compare":
		runCompare(os.Args[2:])
	case "demo":
		runDemo(os.Args[2:])
	case "tray":
		runTrayCmd(os.Args[2:])
	case "help", "--help", "-h":
		printBanner()
		usage()
	default:
		usage()
		os.Exit(2)
	}
}

// runTrayCmd 托盘常驻模式：收件箱监听 + 托盘图标 + 气泡通知。
func runTrayCmd(args []string) {
	fs := flag.NewFlagSet("tray", flag.ExitOnError)
	cfg := defaultTrayConfig()
	fs.StringVar(&cfg.Inbox, "inbox", cfg.Inbox, "inbox dir, new alert JSON here is auto-diagnosed")
	fs.StringVar(&cfg.Reports, "reports", cfg.Reports, "reports dir")
	fs.StringVar(&cfg.Evidence, "evidence", cfg.Evidence, "evidence dir")
	fs.StringVar(&cfg.DemoAlert, "demo-alert", cfg.DemoAlert, "alert used by tray menu action")
	fs.StringVar(&cfg.Image, "image", cfg.Image, "sandbox image")
	fs.StringVar(&cfg.ExecMode, "exec", cfg.ExecMode, "executor: docker | mock")
	fs.StringVar(&cfg.Mode, "mode", cfg.Mode, "dispatch: react | workflow | plan")
	fs.Float64Var(&cfg.MatchScore, "match-score", cfg.MatchScore, "runbook retrieval hit threshold")
	fs.IntVar(&cfg.MaxSteps, "max-steps", cfg.MaxSteps, "react loop step cap")
	fs.Parse(args)

	if err := runTray(cfg); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

// runDemo 零配置冒烟入口：内置示例告警 + 全 mock，clone 后一条命令看全链路。
// 用户附加参数（如 --mode plan）在后面覆盖默认值。
func runDemo(args []string) {
	runDiagnose(append([]string{"--alert", "examples/alert.json", "--exec", "mock"}, args...))
}

// runDiagnose 按单一模式执行一次诊断并输出报告。
func runDiagnose(args []string) {
	printBanner()
	fs := flag.NewFlagSet("diagnose", flag.ExitOnError)
	alertPath := fs.String("alert", "", "alert JSON file (required)")
	evidenceDir := fs.String("evidence", "examples/evidence", "evidence dir, mounted read-only at /evidence")
	image := fs.String("image", "alpine:3.20", "sandbox image")
	execMode := fs.String("exec", "docker", "executor: docker | mock")
	mode := fs.String("mode", "workflow", "dispatch: react | workflow | plan")
	matchScore := fs.Float64("match-score", 0.2, "runbook retrieval hit threshold")
	maxSteps := fs.Int("max-steps", 8, "react loop step cap")
	fs.Parse(args)

	if *alertPath == "" {
		fmt.Println("missing --alert")
		usage()
		os.Exit(2)
	}
	alert, err := loadAlert(*alertPath)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}

	eng, llmMode, err := buildEngine(*image, *evidenceDir, *execMode, *matchScore, *maxSteps)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}

	res, m, err := eng.Diagnose(context.Background(), *mode, alert)
	if err != nil {
		fmt.Fprintln(os.Stderr, "diagnosis failed:", err)
		os.Exit(1)
	}
	fmt.Printf("\n=== mode=%s runbook=%s llm=%s sandbox=%s ===\n", res.Mode, orDash(res.RunbookID), llmMode, *execMode)
	printReport(res.Report, m)
}

// runCompare 用同一告警依次跑三种模式,输出开销对比表(评测素材)。
func runCompare(args []string) {
	printBanner()
	fs := flag.NewFlagSet("compare", flag.ExitOnError)
	alertPath := fs.String("alert", "", "alert JSON file (required)")
	evidenceDir := fs.String("evidence", "examples/evidence", "evidence dir")
	image := fs.String("image", "alpine:3.20", "sandbox image")
	execMode := fs.String("exec", "docker", "executor: docker | mock")
	matchScore := fs.Float64("match-score", 0.2, "runbook retrieval hit threshold")
	maxSteps := fs.Int("max-steps", 8, "react loop step cap")
	fs.Parse(args)

	if *alertPath == "" {
		fmt.Println("missing --alert")
		usage()
		os.Exit(2)
	}
	alert, err := loadAlert(*alertPath)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	eng, _, err := buildEngine(*image, *evidenceDir, *execMode, *matchScore, *maxSteps)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}

	fmt.Println("=== compare (same alert, three dispatch modes) ===")
	fmt.Printf("%-16s %-14s %4s %6s %6s  %s\n", "mode", "runbook", "llm", "tools", "steps", "summary")
	for _, mode := range []string{"react", "workflow", "plan"} {
		res, m, err := eng.Diagnose(context.Background(), mode, alert)
		if err != nil {
			fmt.Printf("%-16s error: %v\n", mode, err)
			continue
		}
		fmt.Printf("%-16s %-14s %4d %6d %6d  %s\n",
			res.Mode, orDash(res.RunbookID),
			m.LLMCalls.Load(), m.ToolCalls.Load(), m.Steps.Load(),
			oneLine(res.Report.Summary))
	}
}

// buildEngine 显式装配全部依赖:LLM、执行器、沙箱工具、检索器。
func buildEngine(image, evidenceDir, execMode string, matchScore float64, maxSteps int) (*Engine, string, error) {
	cfg := loadLLMConfig()
	var llm LLM
	llmMode := "mock"
	if cfg.APIKey != "" && cfg.BaseURL != "" {
		llm = NewRealLLM(cfg)
		llmMode = "real(" + cfg.Model + ")"
	} else {
		llm = NewMockLLM()
	}

	var ex Executor
	switch execMode {
	case "mock":
		ex = &MockExecutor{}
	case "docker":
		ex = DockerExecutor{}
	default:
		return nil, "", fmt.Errorf("unknown executor %q (docker|mock)", execMode)
	}

	absEvidence, err := filepath.Abs(evidenceDir)
	if err != nil {
		return nil, "", fmt.Errorf("resolve evidence dir: %w", err)
	}
	if fi, err := os.Stat(absEvidence); err != nil || !fi.IsDir() {
		return nil, "", fmt.Errorf("evidence dir unavailable: %s (run from project root)", evidenceDir)
	}

	tb := NewToolbox()
	tb.Register(NewSandboxExecTool(ex, image, absEvidence))

	return &Engine{
		LLM:        llm,
		Toolbox:    tb,
		Retriever:  NewInProcessRetriever(runbooks),
		Runbooks:   runbooks,
		MaxSteps:   maxSteps,
		MatchScore: matchScore,
	}, llmMode, nil
}

func printReport(r Report, m *Metrics) {
	b, _ := json.MarshalIndent(r, "", "  ")
	fmt.Println("\n=== report ===")
	fmt.Println(string(b))
	fmt.Printf("metrics: llm=%d steps=%d tool_calls=%d\n",
		m.LLMCalls.Load(), m.Steps.Load(), m.ToolCalls.Load())
}

func usage() {
	fmt.Print(`akira — CLI that turns an ops alert into an evidence-backed diagnosis report.

Usage:
  akira demo                                                    # zero-config smoke run (mock LLM + mock sandbox)
  akira diagnose --alert <alert.json> [flags]
  akira compare  --alert <alert.json> [flags]
  akira tray     [flags]                                        # tray-resident mode (Windows): inbox watcher + balloon notify
  akira help                                                    # show this help

Examples:
  akira demo                                                    # fastest way to see it work
  go run . diagnose --alert examples/alert.json --exec mock     # smoke, no Docker needed
  go run . diagnose --alert examples/alert.json                 # real sandbox, needs Docker
  go run . diagnose --alert examples/alert.json --mode plan     # force plan-execute-replan
  go run . compare --alert examples/alert.json --exec mock      # compare react/workflow/plan

Flags:
  --alert        alert JSON path (required)
  --evidence     evidence dir (default examples/evidence, mounted read-only)
  --image        sandbox image (default alpine:3.20)
  --exec         executor: docker | mock
  --mode         dispatch: react | workflow | plan (default workflow)
  --match-score  runbook retrieval hit threshold (default 0.2)
  --max-steps    react loop step cap (default 8)

LLM env: OCAGENT_BASE_URL / OCAGENT_API_KEY / OCAGENT_MODEL
Security model: see README.md
`)
}
