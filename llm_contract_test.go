package main

// A01 回归:LLM 客户端与 react 循环必须完整保留 OpenAI 工具调用协议的 ID 字段。
// 严格服务端在第二轮会校验 assistant.tool_calls 与 role=tool 消息的 tool_call_id。

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestRealLLM_PreservesToolCallID 服务端返回的 tool_call id 必须进入 LLMReply,不得丢弃。
func TestRealLLM_PreservesToolCallID(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"choices":[{"message":{"content":"","tool_calls":[{"id":"call_abc123","type":"function","function":{"name":"sandbox_exec","arguments":"{\"command\":\"ls /evidence\"}"}}]}}]}`)
	}))
	defer srv.Close()

	llm := NewRealLLM(LLMConfig{BaseURL: srv.URL, APIKey: "test", Model: "test-model"})
	reply, err := llm.Chat(context.Background(), []Msg{{Role: "user", Content: "hi"}}, nil)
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

// TestMsgWireFormatCarriesToolCallFields 消息序列化必须带 tool_calls.id 与 tool.tool_call_id。
func TestMsgWireFormatCarriesToolCallFields(t *testing.T) {
	msgs := []Msg{
		{Role: "assistant", ToolCalls: []ToolCall{{
			ID:       "call_abc123",
			Type:     "function",
			Function: FuncCall{Name: "sandbox_exec", Arguments: "{}"},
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

// scriptedLLM 按脚本回包并捕获每次请求的完整消息数组。
type scriptedLLM struct {
	replies []LLMReply
	seen    [][]Msg
	i       int
}

func (s *scriptedLLM) Chat(_ context.Context, msgs []Msg, _ []ToolDef) (LLMReply, error) {
	cp := append([]Msg(nil), msgs...)
	s.seen = append(s.seen, cp)
	r := s.replies[s.i]
	if s.i < len(s.replies)-1 {
		s.i++
	}
	return r, nil
}

// TestReactLoopEchoesToolCallIDs 第二轮请求必须携带第一轮的 assistant.tool_calls 与带 ID 的 tool 消息。
func TestReactLoopEchoesToolCallIDs(t *testing.T) {
	llm := &scriptedLLM{replies: []LLMReply{
		{ToolName: "sandbox_exec", ToolArgs: `{"command":"ls /evidence"}`, ToolCallID: "call_abc123",
			ToolCalls: []ToolCall{{ID: "call_abc123", Type: "function",
				Function: FuncCall{Name: "sandbox_exec", Arguments: `{"command":"ls /evidence"}`}}}},
		{Content: mockReport},
	}}
	e := &Engine{LLM: llm, Toolbox: NewToolbox(), MaxSteps: 4}
	res, _, err := e.runReact(context.Background(), Alert{ID: "a1", Title: "磁盘满"})
	if err != nil {
		t.Fatalf("runReact: %v", err)
	}
	if res.Report.Summary == "" {
		t.Fatal("未产出报告")
	}
	if len(llm.seen) < 2 {
		t.Fatalf("期望至少两轮 LLM 调用,实际 %d", len(llm.seen))
	}
	second := llm.seen[1]
	var assistantWithCalls, toolWithID bool
	for _, m := range second {
		if m.Role == "assistant" {
			for _, c := range m.ToolCalls {
				if c.ID == "call_abc123" {
					assistantWithCalls = true
				}
			}
		}
		if m.Role == "tool" && m.ToolCallID == "call_abc123" {
			toolWithID = true
		}
	}
	if !assistantWithCalls {
		t.Fatal("第二轮缺少携带 tool_calls.id 的 assistant 消息")
	}
	if !toolWithID {
		t.Fatal("第二轮缺少带 tool_call_id 的 tool 消息")
	}
}

// TestReactLoopSynthesizesIDsForBareReplies Mock 等不回传 ID 的客户端,循环必须合成合法 ID。
func TestReactLoopSynthesizesIDsForBareReplies(t *testing.T) {
	llm := &scriptedLLM{replies: []LLMReply{
		{ToolName: "sandbox_exec", ToolArgs: `{"command":"ls /evidence"}`},
		{Content: mockReport},
	}}
	e := &Engine{LLM: llm, Toolbox: NewToolbox(), MaxSteps: 4}
	if _, _, err := e.runReact(context.Background(), Alert{ID: "a1", Title: "磁盘满"}); err != nil {
		t.Fatalf("runReact: %v", err)
	}
	second := llm.seen[1]
	var hasID bool
	for _, m := range second {
		if m.Role == "tool" && m.ToolCallID != "" {
			hasID = true
		}
	}
	if !hasID {
		t.Fatal("tool 消息的 tool_call_id 为空")
	}
}
