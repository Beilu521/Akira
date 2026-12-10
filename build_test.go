package main

// A12 回归:LLM 客户端的选择必须显式。demo 硬离线;real 缺凭据必须报错而非静默降级。

import (
	"strings"
	"testing"
)

// TestBuildEngineMockModeIgnoresEnv 显式 mock 即使环境残留真实凭据,也绝不装配真实客户端。
func TestBuildEngineMockModeIgnoresEnv(t *testing.T) {
	t.Setenv("OCAGENT_API_KEY", "fake-key")
	t.Setenv("OCAGENT_BASE_URL", "http://127.0.0.1:1/v1")
	eng, mode, err := buildEngine("alpine:3.20", "examples/evidence", "mock", "mock", 0.2, 8)
	if err != nil {
		t.Fatalf("buildEngine: %v", err)
	}
	if _, ok := eng.LLM.(*MockLLM); !ok {
		t.Fatalf("mock 模式装配了真实客户端: %T", eng.LLM)
	}
	if mode != "mock" {
		t.Fatalf("mode = %q, want mock", mode)
	}
}

// TestBuildEngineRealRequiresCreds real 模式缺凭据必须报错,不能悄悄切 mock 伪装成功。
func TestBuildEngineRealRequiresCreds(t *testing.T) {
	t.Setenv("OCAGENT_API_KEY", "")
	t.Setenv("OCAGENT_BASE_URL", "")
	_, _, err := buildEngine("alpine:3.20", "examples/evidence", "mock", "real", 0.2, 8)
	if err == nil {
		t.Fatal("real 模式缺凭据未报错")
	}
	if !strings.Contains(err.Error(), "refusing to silently fall back") {
		t.Fatalf("错误信息未说明拒绝静默降级: %v", err)
	}
}

// TestBuildEngineAutoResolvesEnv auto 保持旧行为:有凭据走 real,无凭据走 mock。
func TestBuildEngineAutoResolvesEnv(t *testing.T) {
	t.Setenv("OCAGENT_API_KEY", "fake-key")
	t.Setenv("OCAGENT_BASE_URL", "http://127.0.0.1:1/v1")
	eng, mode, err := buildEngine("alpine:3.20", "examples/evidence", "mock", "auto", 0.2, 8)
	if err != nil {
		t.Fatalf("buildEngine: %v", err)
	}
	if _, ok := eng.LLM.(*RealLLM); !ok || !strings.HasPrefix(mode, "real(") {
		t.Fatalf("auto+凭据应装配 real: mode=%q llm=%T", mode, eng.LLM)
	}

	t.Setenv("OCAGENT_API_KEY", "")
	t.Setenv("OCAGENT_BASE_URL", "")
	eng, mode, err = buildEngine("alpine:3.20", "examples/evidence", "mock", "auto", 0.2, 8)
	if err != nil {
		t.Fatalf("buildEngine: %v", err)
	}
	if _, ok := eng.LLM.(*MockLLM); !ok || mode != "mock" {
		t.Fatalf("auto+无凭据应装配 mock: mode=%q llm=%T", mode, eng.LLM)
	}
}

// TestDemoDefaultsHardOffline demo 入口的默认参数必须硬编码双 mock,保证 clone 即离线冒烟。
func TestDemoDefaultsHardOffline(t *testing.T) {
	args := demoDefaults(nil)
	joined := strings.Join(args, " ")
	if !strings.Contains(joined, "--exec mock") || !strings.Contains(joined, "--llm mock") {
		t.Fatalf("demo 默认参数缺少离线保证: %v", args)
	}
}
