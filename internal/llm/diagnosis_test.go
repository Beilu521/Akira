package llm

// 诊断客户端契约测试(A01 延续):工具调用 ID 不得丢失,重试语义按错误分类,
// Mock 分支确定性回包供三模式冒烟。

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// TestDiagnosisClientPreservesToolCallID 服务端返回的 tool_call id 必须进入 LLMReply,不得丢弃。
func TestDiagnosisClientPreservesToolCallID(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"choices":[{"message":{"content":"","tool_calls":[{"id":"call_abc123","type":"function","function":{"name":"sandbox_exec","arguments":"{\"command\":\"ls /evidence\"}"}}]}}]}`)
	}))
	defer srv.Close()

	c := NewDiagnosisClient(DiagnosisConfig{BaseURL: srv.URL, APIKey: "test", Model: "test-model"})
	reply, err := c.Chat(context.Background(), []Message{{Role: "user", Content: "hi"}}, nil)
	if err != nil {
		t.Fatalf("Chat: %v", err)
	}
	if reply.ToolCallID != "call_abc123" {
		t.Fatalf("ToolCallID = %q, want call_abc123", reply.ToolCallID)
	}
	if len(reply.ToolCalls) != 1 || reply.ToolCalls[0].ID != "call_abc123" {
		t.Fatalf("ToolCalls 未保留完整 ID: %+v", reply.ToolCalls)
	}
	if reply.ToolName != "sandbox_exec" || reply.ToolArgs == "" {
		t.Fatalf("ToolName/ToolArgs 丢失: %+v", reply)
	}
}

// TestDiagnosisClientRetries5xxAnd429 可重试错误(5xx/429)按退避重试后成功。
func TestDiagnosisClientRetries5xxAnd429(t *testing.T) {
	for _, code := range []int{500, 429} {
		t.Run(http.StatusText(code), func(t *testing.T) {
			var attempts int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if atomic.AddInt32(&attempts, 1) < 2 {
					w.WriteHeader(code)
					return
				}
				io.WriteString(w, `{"choices":[{"message":{"content":"ok"}}]}`)
			}))
			defer srv.Close()

			c := NewDiagnosisClient(DiagnosisConfig{BaseURL: srv.URL, Model: "m"})
			c.Backoff = time.Millisecond // 测试不等待真实退避
			reply, err := c.Chat(context.Background(), []Message{{Role: "user", Content: "hi"}}, nil)
			if err != nil {
				t.Fatalf("Chat: %v", err)
			}
			if reply.Content != "ok" {
				t.Fatalf("content = %q", reply.Content)
			}
			if got := atomic.LoadInt32(&attempts); got != 2 {
				t.Fatalf("attempts = %d, want 2", got)
			}
		})
	}
}

// TestDiagnosisClientNoRetryOn401 鉴权失败不可盲目重试。
func TestDiagnosisClientNoRetryOn401(t *testing.T) {
	var attempts int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&attempts, 1)
		w.WriteHeader(401)
	}))
	defer srv.Close()

	c := NewDiagnosisClient(DiagnosisConfig{BaseURL: srv.URL, Model: "m"})
	c.Backoff = time.Millisecond
	_, err := c.Chat(context.Background(), []Message{{Role: "user", Content: "hi"}}, nil)
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.StatusCode != 401 {
		t.Fatalf("期望 APIError 401, got %v", err)
	}
	if got := atomic.LoadInt32(&attempts); got != 1 {
		t.Fatalf("401 不应重试, attempts = %d", got)
	}
}

// TestDiagnosisClientEmptyChoices 空回包是确定错误,不是静默成功。
func TestDiagnosisClientEmptyChoices(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"choices":[]}`)
	}))
	defer srv.Close()

	c := NewDiagnosisClient(DiagnosisConfig{BaseURL: srv.URL, Model: "m"})
	if _, err := c.Chat(context.Background(), []Message{{Role: "user", Content: "hi"}}, nil); err == nil {
		t.Fatal("empty choices 应当报错")
	}
}

// TestMessageWireFormatCarriesToolCallFields 消息序列化必须带 tool_calls.id 与 tool.tool_call_id。
func TestMessageWireFormatCarriesToolCallFields(t *testing.T) {
	msgs := []Message{
		{Role: "assistant", ToolCalls: []ToolCall{{
			ID:       "call_abc123",
			Type:     "function",
			Function: Function{Name: "sandbox_exec", Arguments: "{}"},
		}}},
		{Role: "tool", ToolCallID: "call_abc123", Content: "out"},
	}
	b, err := json.Marshal(msgs)
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	if !strings.Contains(s, `"tool_calls"`) || !strings.Contains(s, `"id":"call_abc123"`) {
		t.Fatalf("assistant 消息缺少 tool_calls.id: %s", s)
	}
	if !strings.Contains(s, `"tool_call_id":"call_abc123"`) {
		t.Fatalf("tool 消息缺少 tool_call_id: %s", s)
	}
}

func TestDiagnosisMockScripts(t *testing.T) {
	m := NewDiagnosisMock()
	ctx := context.Background()

	// planner 分支
	reply, err := m.Chat(ctx, []Message{{Role: "system", Content: planSystemPromptForTest()}}, nil)
	if err != nil || reply.Content != DiagnosisMockPlanActions {
		t.Fatalf("planner branch: %v %q", err, reply.Content)
	}

	// synthesis 分支:取证到 no space → 草稿报告(行号取自真实取证输出)
	reply, _ = m.Chat(ctx, []Message{
		{Role: "system", Content: "ROLE: synthesis ev-0123456789abcdef"},
		{Role: "user", Content: "12:no space left on device"},
	}, nil)
	var draft map[string]any
	if err := json.Unmarshal([]byte(reply.Content), &draft); err != nil {
		t.Fatalf("synthesis hit branch not JSON: %q", reply.Content)
	}
	if draft["summary"] == "" || !strings.Contains(reply.Content, `"start_line":12`) {
		t.Fatalf("synthesis hit branch: %q", reply.Content)
	}

	// synthesis 分支:取证到 OOM → OOM 报告(场景由真实输出决定)
	reply, _ = m.Chat(ctx, []Message{
		{Role: "system", Content: "ROLE: synthesis ev-0123456789abcdef"},
		{Role: "user", Content: "3:pod killed: OOMKilled"},
	}, nil)
	if !strings.Contains(reply.Content, "OOM") || !strings.Contains(reply.Content, `"start_line":3`) {
		t.Fatalf("synthesis oom branch: %q", reply.Content)
	}

	// synthesis 分支:未取证到 → 降级草稿(空证据 → gate 判 needs_review)
	reply, _ = m.Chat(ctx, []Message{
		{Role: "system", Content: "ROLE: synthesis ev-0123456789abcdef"},
		{Role: "user", Content: "一切正常"},
	}, nil)
	if !strings.Contains(reply.Content, `"evidence":[]`) {
		t.Fatalf("synthesis miss branch: %q", reply.Content)
	}

	// react 循环:第一轮给白名单动作调用,evidence_id 从系统提示提取
	reply, _ = m.Chat(ctx, []Message{
		{Role: "system", Content: "react\n[AVAILABLE EVIDENCE 本任务证据清单]\n- ev-0123456789abcdef (app.log, 5 行)"},
	}, nil)
	if reply.ToolName != "evidence_actions" || !strings.Contains(reply.ToolArgs, "ev-0123456789abcdef") ||
		!strings.Contains(reply.ToolArgs, `"action":"search_lines"`) {
		t.Fatalf("react tool call: %+v", reply)
	}

	// react 循环:工具结果命中 no space → 草稿报告
	reply, _ = m.Chat(ctx, []Message{
		{Role: "system", Content: "react ev-0123456789abcdef"},
		{Role: "tool", ToolCallID: "c1", Content: "7:no space left on device"},
	}, nil)
	if !strings.Contains(reply.Content, "磁盘空间告警") || !strings.Contains(reply.Content, `"start_line":7`) {
		t.Fatalf("react final: %q", reply.Content)
	}
}

func planSystemPromptForTest() string { return "ROLE: planner" }
