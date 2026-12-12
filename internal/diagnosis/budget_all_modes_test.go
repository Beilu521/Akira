package diagnosis

// A09:三模式共用单次尝试预算 —— 每次外部调用前扣减,刚好用完允许,再多即停。

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	"akira-reference/internal/llm"
	"akira-reference/internal/runbook"
)

// countingLLM 每次调用返回工具请求直到耗尽,用于驱动 react 的多轮外部调用。
type countingLLM struct {
	mu    sync.Mutex
	calls int
	tool  bool
}

func (c *countingLLM) Chat(ctx context.Context, msgs []llm.Message, tools []llm.ToolDefinition) (llm.LLMReply, error) {
	c.mu.Lock()
	c.calls++
	n := c.calls
	c.mu.Unlock()
	if c.tool {
		return llm.LLMReply{ToolName: "evidence_actions", ToolArgs: `{"action":"list_evidence"}`}, nil
	}
	// plan/workflow 的合成回复:空 evidence 草稿(不进发布门槛,这里只测预算)
	return llm.LLMReply{Content: `{"summary":"s` + string(rune('0'+n%10)) + `","root_cause":"r","severity":"P3","evidence":[],"actions":[]}`}, nil
}

func (c *countingLLM) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.calls
}

func TestA09ReactBudgetStopsLoop(t *testing.T) {
	lm := &countingLLM{tool: true}
	e := &Engine{LLM: lm, Toolbox: NewToolbox(), MaxSteps: 100, Budget: Budget{MaxLLMCalls: 3, MaxToolCalls: 3}}
	// react 循环:每轮 1 LLM + 1 工具;预算 3/3 应在第 4 轮前停止
	_, m, err := e.runReact(context.Background(), Alert{ID: "a", Title: "x"})
	if err == nil || !strings.Contains(err.Error(), "预算") {
		t.Fatalf("react must stop at budget, err=%v calls=%d", err, lm.count())
	}
	if lm.count() > 3 {
		t.Fatalf("react exceeded LLM budget: %d", lm.count())
	}
	if m.LLMCalls.Load() > 3 || m.ToolCalls.Load() > 3 {
		t.Fatalf("metrics exceeded: llm=%d tools=%d", m.LLMCalls.Load(), m.ToolCalls.Load())
	}
}

func TestA09WorkflowBudgetStopsSynthesis(t *testing.T) {
	// workflow 无 runbook 命中会回落到 plan;这里给一个命中 runbook 但工具预算 0 的场景
	lm := &countingLLM{tool: false}
	e := &Engine{LLM: lm, Toolbox: NewToolbox(), MaxSteps: 8,
		Budget: Budget{MaxLLMCalls: 1, MaxToolCalls: 0}}
	m := &Metrics{}
	// 显式调用合成阶段:已用 1 次 LLM → 第 2 次被拒(刚好用完最后一次)
	m.LLMCalls.Add(1)
	_, _, _, err := e.synthesizeWorkflow(context.Background(), Alert{ID: "a", Title: "x"}, &runbook.Runbook{ID: "rb", Title: "t"}, &WorkflowResult{}, m)
	if err == nil || !strings.Contains(err.Error(), "预算") {
		t.Fatalf("workflow synthesis must respect budget, err=%v", err)
	}
	if lm.count() != 0 {
		t.Fatalf("LLM must not be called past budget: %d", lm.count())
	}
}

func TestA09ParallelTasksHaveIndependentBudget(t *testing.T) {
	var wg sync.WaitGroup
	errs := make(chan error, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			lm := &countingLLM{tool: true}
			e := &Engine{LLM: lm, Toolbox: NewToolbox(), MaxSteps: 100, Budget: Budget{MaxLLMCalls: 2, MaxToolCalls: 2}}
			_, _, err := e.runReact(context.Background(), Alert{ID: "p", Title: "x"})
			if err == nil {
				errs <- nil
			}
			if lm.count() > 2 {
				errs <- errBudgetLeak
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
}

var errBudgetLeak = errors.New("parallel task leaked budget")
