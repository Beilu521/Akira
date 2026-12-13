// Package app 是诊断引擎的依赖装配层:LLM 三模式(mock/real/auto)、执行器、
// 沙箱工具与检索器在此组装。本包不解析 flags、不调用 os.Exit;
// 环境变量由 cmd 层显式读出后作为参数传入,库内部不读隐式环境。
package app

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"akira-reference/internal/diagnosis"
	"akira-reference/internal/executor"
	"akira-reference/internal/llm"
	"akira-reference/internal/runbook"
)

const (
	defaultLLMModel   = "gpt-4o-mini"
	defaultImage      = "alpine:3.20"
	defaultMaxSteps   = 8
	defaultMatchScore = 0.2
)

// AssembleOptions 是装配诊断引擎的全部输入;凭据只从显式字段来。
type AssembleOptions struct {
	LLMMode     string // mock | real | auto(mock 硬离线;real 缺凭据直接报错,不静默降级)
	LLMBaseURL  string
	LLMAPIKey   string
	LLMModel    string
	ExecMode    string // docker | mock
	Image       string
	EvidenceDir string
	MatchScore  float64
	MaxSteps    int
	// Embedding 开启后 runbook 检索升级为"向量+TF-IDF"混合(仅 real 凭据可用)
	EmbeddingEnabled bool
	EmbeddingModel   string
	EmbeddingAlpha   float64
	// ExtraRunbooks 是经人工批准的候选条目(D02):与内置语料合并参与检索,
	// 装配期统一 Validate,坏候选直接报错不静默丢弃。
	ExtraRunbooks []*runbook.Runbook
}

// Assemble 显式装配全部依赖并返回引擎与实际生效的 LLM 模式描述。
// 三模式通过注入依赖运行:mock 零外呼(凭据被忽略),real 需要凭据,
// auto 按凭据是否存在选择 —— 不存在从环境变量隐式切换的路径。
func Assemble(o AssembleOptions) (*diagnosis.Engine, string, error) {
	model := o.LLMModel
	if model == "" {
		model = defaultLLMModel
	}

	var client diagnosis.LLM
	mode := o.LLMMode
	switch mode {
	case "mock":
		client = llm.NewDiagnosisMock() // 显式 mock:凭据被忽略,零外呼
	case "real":
		if o.LLMAPIKey == "" || o.LLMBaseURL == "" {
			return nil, "", errors.New(`llm mode "real" requires LLMBaseURL and LLMAPIKey; refusing to silently fall back to mock`)
		}
		client = llm.NewDiagnosisClient(llm.DiagnosisConfig{BaseURL: o.LLMBaseURL, APIKey: o.LLMAPIKey, Model: model})
		mode = "real(" + model + ")"
	case "auto":
		if o.LLMAPIKey != "" && o.LLMBaseURL != "" {
			client = llm.NewDiagnosisClient(llm.DiagnosisConfig{BaseURL: o.LLMBaseURL, APIKey: o.LLMAPIKey, Model: model})
			mode = "real(" + model + ")"
		} else {
			client = llm.NewDiagnosisMock()
			mode = "mock"
		}
	default:
		return nil, "", fmt.Errorf("unknown llm mode %q (mock|real|auto)", o.LLMMode)
	}

	var ex executor.Executor
	switch o.ExecMode {
	case "mock":
		ex = &executor.MockExecutor{}
	case "docker":
		ex = executor.DockerExecutor{}
	default:
		return nil, "", fmt.Errorf("unknown executor %q (docker|mock)", o.ExecMode)
	}

	image := o.Image
	if image == "" {
		image = defaultImage
	}

	absEvidence, err := filepath.Abs(o.EvidenceDir)
	if err != nil {
		return nil, "", fmt.Errorf("resolve evidence dir: %w", err)
	}
	if fi, err := os.Stat(absEvidence); err != nil || !fi.IsDir() {
		return nil, "", fmt.Errorf("evidence dir unavailable: %s", o.EvidenceDir)
	}

	maxSteps := o.MaxSteps
	if maxSteps <= 0 {
		maxSteps = defaultMaxSteps
	}
	matchScore := o.MatchScore
	if matchScore <= 0 {
		matchScore = defaultMatchScore
	}

	tb := diagnosis.NewToolbox()
	tb.Register(executor.NewSandboxExecTool(ex, image, absEvidence))
	rbs := runbook.Defaults()
	// D02:批准的候选条目并入语料;先编译证据正则,坏候选装配期直接报错
	for _, extra := range o.ExtraRunbooks {
		if err := extra.CompileSteps(); err != nil {
			return nil, "", fmt.Errorf("候选 runbook %s 装配失败: %w", extra.ID, err)
		}
		rbs = append(rbs, extra)
	}
	if issues := runbook.Validate(rbs); len(issues) > 0 {
		return nil, "", fmt.Errorf("runbook 语料校验失败: %s", strings.Join(issues, "; "))
	}

	// 检索器:默认 TF-IDF;开启 embedding 且凭据齐备时升级混合检索(装配期失败直接报错)
	// C02:检索层 TF-IDF Top-1 22/22 优于词袋 19/22,但端到端(TestEvidencePipelineScenarios)
	// 用 TF-IDF 时 OOM/cert 场景不再 succeeded —— 检索命中提升未转化为诊断成功。
	// 按"同一口径的真实收益"保留词袋为默认;TF-IDF 仍可由需要时显式装配。
	var retriever diagnosis.Retriever = runbook.NewInProcessRetriever(rbs)
	if o.EmbeddingEnabled {
		if o.LLMAPIKey == "" || o.LLMBaseURL == "" {
			return nil, "", errors.New("embedding enabled requires LLMBaseURL and LLMAPIKey")
		}
		alpha := o.EmbeddingAlpha
		if alpha <= 0 {
			alpha = 0.6
		}
		er, err := runbook.NewEmbeddingRetriever(rbs, llm.NewEmbeddingClient(llm.EmbeddingConfig{
			BaseURL: o.LLMBaseURL, APIKey: o.LLMAPIKey, Model: o.EmbeddingModel,
		}), runbook.EmbeddingOptions{Alpha: alpha})
		if err != nil {
			return nil, "", fmt.Errorf("装配 embedding 检索器失败: %w", err)
		}
		retriever = er
	}

	return &diagnosis.Engine{
		LLM:        client,
		Toolbox:    tb,
		Retriever:  retriever,
		MaxSteps:   maxSteps,
		MatchScore: matchScore,
	}, mode, nil
}
