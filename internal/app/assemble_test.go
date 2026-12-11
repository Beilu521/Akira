package app_test

// 装配层验收:三模式注入依赖运行;mock 硬离线(凭据被忽略);
// real 缺凭据拒绝静默降级;执行器与证据目录校验。

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"akira-reference/internal/app"
	"akira-reference/internal/diagnosis"
	"akira-reference/internal/evidence"
	"akira-reference/internal/executor"
	"akira-reference/internal/model"
)

func validEvidence(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	log := strings.Join([]string{
		"2026-12-08 09:13:59 INFO  [api] request served",
		"2026-12-08 09:14:01 ERROR [disk] write /data/cache/seg-77.bin: no space left on device",
		"2026-12-08 09:14:05 WARN  [gc] cache eviction running, partition /data usage 97%",
	}, "\n")
	if err := os.WriteFile(filepath.Join(dir, "app.log"), []byte(log), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

// mock 模式必须硬离线:即使凭据存在也被忽略,绝不构造真实客户端。
func TestAssembleMockIgnoresCredentials(t *testing.T) {
	eng, mode, err := app.Assemble(app.AssembleOptions{
		LLMMode:     "mock",
		LLMBaseURL:  "http://127.0.0.1:1",
		LLMAPIKey:   "sk-should-be-ignored",
		ExecMode:    "mock",
		EvidenceDir: validEvidence(t),
	})
	if err != nil {
		t.Fatalf("Assemble: %v", err)
	}
	if mode != "mock" {
		t.Fatalf("mode = %q, want mock", mode)
	}
	if eng == nil || eng.LLM == nil {
		t.Fatal("engine not assembled")
	}
}

func TestAssembleRealRequiresCredentials(t *testing.T) {
	_, _, err := app.Assemble(app.AssembleOptions{LLMMode: "real", ExecMode: "mock", EvidenceDir: validEvidence(t)})
	if err == nil || !strings.Contains(err.Error(), "refusing to silently fall back to mock") {
		t.Fatalf("real without creds must refuse fallback, got %v", err)
	}
}

func TestAssembleAutoSelectsByCredentials(t *testing.T) {
	_, mode, err := app.Assemble(app.AssembleOptions{
		LLMMode: "auto", LLMBaseURL: "http://example.invalid", LLMAPIKey: "k",
		ExecMode: "mock", EvidenceDir: validEvidence(t),
	})
	if err != nil || !strings.HasPrefix(mode, "real(") {
		t.Fatalf("auto with creds: mode=%q err=%v", mode, err)
	}
	_, mode, err = app.Assemble(app.AssembleOptions{LLMMode: "auto", ExecMode: "mock", EvidenceDir: validEvidence(t)})
	if err != nil || mode != "mock" {
		t.Fatalf("auto without creds: mode=%q err=%v", mode, err)
	}
}

func TestAssembleUnknownModesRejected(t *testing.T) {
	for _, bad := range []struct{ llm, exec string }{
		{"wizard", "mock"}, {"mock", "teleport"},
	} {
		if _, _, err := app.Assemble(app.AssembleOptions{LLMMode: bad.llm, ExecMode: bad.exec, EvidenceDir: validEvidence(t)}); err == nil {
			t.Errorf("invalid modes accepted: llm=%s exec=%s", bad.llm, bad.exec)
		}
	}
}

func TestAssembleMissingEvidenceDir(t *testing.T) {
	_, _, err := app.Assemble(app.AssembleOptions{LLMMode: "mock", ExecMode: "mock", EvidenceDir: filepath.Join(t.TempDir(), "nope")})
	if err == nil || !strings.Contains(err.Error(), "evidence dir unavailable") {
		t.Fatalf("missing evidence dir must fail, got %v", err)
	}
}

// TestAssembleDefaults 缺省参数有确定回填:步数 8、阈值 0.2。
// TestAssembleEmbeddingRequiresCredentials embedding 开启但无凭据:装配期直接报错。
func TestAssembleEmbeddingRequiresCredentials(t *testing.T) {
	_, _, err := app.Assemble(app.AssembleOptions{
		LLMMode: "mock", ExecMode: "mock", EvidenceDir: validEvidence(t),
		EmbeddingEnabled: true, EmbeddingModel: "text-embedding-x",
	})
	if err == nil || !strings.Contains(err.Error(), "embedding enabled requires") {
		t.Fatalf("embedding without creds must fail, got %v", err)
	}
}

func TestAssembleEmbeddingUnreachableEndpoint(t *testing.T) {
	// 语料向量化发生在装配期:端点不可达 → 装配直接失败,不在运行期静默降级
	_, _, err := app.Assemble(app.AssembleOptions{
		LLMMode: "mock", ExecMode: "mock", EvidenceDir: validEvidence(t),
		LLMBaseURL: "http://127.0.0.1:1", LLMAPIKey: "k",
		EmbeddingEnabled: true, EmbeddingModel: "m",
	})
	if err == nil || !strings.Contains(err.Error(), "装配 embedding 检索器失败") {
		t.Fatalf("unreachable embedding endpoint must fail assembly, got %v", err)
	}
}

// TestAssembleDefaults 缺省参数有确定回填:步数 8、阈值 0.2。
func TestAssembleDefaults(t *testing.T) {
	eng, _, err := app.Assemble(app.AssembleOptions{LLMMode: "mock", ExecMode: "mock", EvidenceDir: validEvidence(t)})
	if err != nil {
		t.Fatal(err)
	}
	if eng.MaxSteps != 8 || eng.MatchScore != 0.2 {
		t.Fatalf("defaults: maxSteps=%d matchScore=%f", eng.MaxSteps, eng.MatchScore)
	}
}

// TestAssembleMockEndToEnd 装配出的基础引擎经任务级上下文(BuildJobEngine,任务3)
// 直接可诊断:mock LLM + Native 执行器读真实快照,workflow 命中 rb-disk-full 并产出证据。
func TestAssembleMockEndToEnd(t *testing.T) {
	eng, _, err := app.Assemble(app.AssembleOptions{LLMMode: "mock", ExecMode: "mock", EvidenceDir: validEvidence(t)})
	if err != nil {
		t.Fatal(err)
	}
	// 与 diagnose CLI 同构:发布快照 → 任务级引擎 → 诊断
	evDir := validEvidence(t)
	set, err := evidence.CaptureDir(evDir, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(set.Root)
	jobEng, err := app.BuildJobEngine(eng, model.Job{}, set, executor.NativeExecutor{}, "")
	if err != nil {
		t.Fatal(err)
	}
	res, m, err := jobEng.Diagnose(context.Background(), "workflow",
		diagnosis.Alert{ID: "a1", Severity: "P2", Title: "应用日志持续报 no space left on device,/data 分区使用率 97%"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Mode != "workflow" || res.RunbookID != "rb-disk-full" {
		t.Fatalf("mode=%s runbook=%s", res.Mode, res.RunbookID)
	}
	if len(res.Report.Evidence) == 0 || m.ToolCalls.Load() != 2 {
		t.Fatalf("evidence=%d tools=%d", len(res.Report.Evidence), m.ToolCalls.Load())
	}
}
