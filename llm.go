package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"
)

// LLMReply 是一轮对话的产出:要么给最终答案,要么请求一次工具调用。
type LLMReply struct {
	Content    string
	ToolName   string
	ToolArgs   string     // JSON 字符串:OpenAI 协议中 arguments 是字符串而非对象
	ToolCallID string     // 服务端返回的调用 ID;回填对话时用
	ToolCalls  []ToolCall // 完整调用列表,assistant 消息原样回显
}

// LLM 抽象真实客户端与 mock 客户端,Engine 不感知底层实现。
type LLM interface {
	Chat(ctx context.Context, msgs []Msg, tools []ToolDef) (LLMReply, error)
}

var _ LLM = (*RealLLM)(nil)
var _ LLM = (*MockLLM)(nil)

// FuncCall 是工具调用的函数体:名称与 JSON 字符串参数。
type FuncCall struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

// ToolCall 是 assistant 消息里的完整工具调用;严格服务端按 ID 关联后续 tool 消息。
type ToolCall struct {
	ID       string   `json:"id"`
	Type     string   `json:"type"`
	Function FuncCall `json:"function"`
}

// Msg 对应 OpenAI messages 数组的一条消息。
// assistant 回显工具决策时必须带 ToolCalls;role=tool 必须带 ToolCallID,
// 否则严格服务端在第二轮直接拒绝请求。
type Msg struct {
	Role       string     `json:"role"`
	Content    string     `json:"content"`
	ToolCalls  []ToolCall `json:"tool_calls,omitempty"`
	ToolCallID string     `json:"tool_call_id,omitempty"`
}

// ToolDef 是发给模型的工具描述。
type ToolDef struct {
	Type     string  `json:"type"`
	Function FuncDef `json:"function"`
}

type FuncDef struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	Parameters  map[string]any `json:"parameters"`
}

// APIError 区分可重试(5xx/429)与不可重试(4xx)的服务端错误。
type APIError struct {
	Code int
	Body string
}

func (e *APIError) Error() string { return fmt.Sprintf("LLM API %d: %s", e.Code, e.Body) }

func (e *APIError) Retryable() bool {
	return e.Code >= 500 || e.Code == http.StatusTooManyRequests
}

// RealLLM 调用 OpenAI 兼容接口,带指数退避重试。
type RealLLM struct {
	cfg  LLMConfig
	http *http.Client
}

func NewRealLLM(cfg LLMConfig) *RealLLM {
	return &RealLLM{cfg: cfg, http: &http.Client{Timeout: 60 * time.Second}}
}

func (r *RealLLM) Chat(ctx context.Context, msgs []Msg, tools []ToolDef) (LLMReply, error) {
	var lastErr error
	for attempt := 0; attempt < 3; attempt++ {
		if attempt > 0 {
			backoff := time.Second << (attempt - 1)
			if backoff > 5*time.Second {
				backoff = 5 * time.Second
			}
			select {
			case <-ctx.Done():
				return LLMReply{}, ctx.Err()
			case <-time.After(backoff):
			}
		}
		reply, err := r.chatOnce(ctx, msgs, tools)
		if err == nil {
			return reply, nil
		}
		lastErr = err
		var apiErr *APIError
		if errors.As(err, &apiErr) && !apiErr.Retryable() {
			return LLMReply{}, err
		}
	}
	return LLMReply{}, lastErr
}

type chatResp struct {
	Choices []struct {
		Message struct {
			Content   string     `json:"content"`
			ToolCalls []ToolCall `json:"tool_calls"`
		} `json:"message"`
	} `json:"choices"`
}

func (r *RealLLM) chatOnce(ctx context.Context, msgs []Msg, tools []ToolDef) (LLMReply, error) {
	body := map[string]any{"model": r.cfg.Model, "messages": msgs}
	if len(tools) > 0 {
		body["tools"] = tools
	}
	buf, err := json.Marshal(body)
	if err != nil {
		return LLMReply{}, err
	}
	req, err := http.NewRequestWithContext(ctx, "POST",
		strings.TrimRight(r.cfg.BaseURL, "/")+"/chat/completions", bytes.NewReader(buf))
	if err != nil {
		return LLMReply{}, err
	}
	req.Header.Set("Authorization", "Bearer "+r.cfg.APIKey)
	req.Header.Set("Content-Type", "application/json")

	resp, err := r.http.Do(req)
	if err != nil {
		return LLMReply{}, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 500))
		return LLMReply{}, &APIError{Code: resp.StatusCode, Body: string(b)}
	}
	var out chatResp
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return LLMReply{}, err
	}
	if len(out.Choices) == 0 {
		return LLMReply{}, errors.New("empty LLM response")
	}
	m := out.Choices[0].Message
	rep := LLMReply{Content: m.Content, ToolCalls: m.ToolCalls}
	if len(m.ToolCalls) > 0 {
		// 只取第一个工具调用;并行多调用需按 index 分片拼装
		rep.ToolCallID = m.ToolCalls[0].ID
		rep.ToolName = m.ToolCalls[0].Function.Name
		rep.ToolArgs = m.ToolCalls[0].Function.Arguments
	}
	return rep, nil
}

// ---------- Mock 客户端:脚本化确定性回包,用于测试与无 API 冒烟 ----------

// MockLLM 按 system 消息中的阶段标记(ROLE: planner / ROLE: synthesis)分脚本回包。
const mockGrepCmd = `{"command":"grep -inE 'error|panic|no space' /evidence/app.log | head -20"}`

const mockPlanJSON = `{"steps":[{"name":"scan disk errors in evidence","command":"grep -inE 'error|panic|no space' /evidence/app.log | head -20"},{"name":"inspect recent evidence tail","command":"tail -5 /evidence/app.log"}]}`

const mockReport = `{"summary":"磁盘空间告警:/data 分区写满导致写入失败","root_cause":"证据显示应用写入持续报 no space left on device,/data 使用率 97%,GC 驱逐未能缓解","severity":"P2","evidence":["app.log:12 write /data/cache/seg-77.bin: no space left on device","app.log:21 partition /data usage 97%"],"actions":["清理 /data 过期缓存段或对数据盘扩容","为 /data 增加 90% 水位告警","临时下调写入速率"]}`

const mockReportBlocked = `{"summary":"取证命令被安全闸门拦截,无法产出结论","root_cause":"LLM 请求的命令未通过黑名单/沙箱校验","severity":"P3","evidence":["工具返回的拦截错误原文"],"actions":["人工复核命令合法性后重试"]}`

type MockLLM struct{}

func NewMockLLM() *MockLLM { return &MockLLM{} }

func (m *MockLLM) Chat(ctx context.Context, msgs []Msg, tools []ToolDef) (LLMReply, error) {
	sys := msgs[0].Content
	last := msgs[len(msgs)-1]
	switch {
	case strings.Contains(sys, "ROLE: planner"):
		return LLMReply{Content: mockPlanJSON}, nil
	case strings.Contains(sys, "ROLE: synthesis"):
		if strings.Contains(msgText(msgs), "no space") {
			return LLMReply{Content: mockReport}, nil
		}
		return LLMReply{Content: mockReportBlocked}, nil
	default: // react 循环
		if last.Role == "tool" {
			if strings.Contains(last.Content, "no space") {
				return LLMReply{Content: mockReport}, nil
			}
			return LLMReply{Content: mockReportBlocked}, nil
		}
		return LLMReply{ToolName: "sandbox_exec", ToolArgs: mockGrepCmd}, nil
	}
}

func msgText(msgs []Msg) string {
	var b strings.Builder
	for _, m := range msgs {
		b.WriteString(m.Content)
		b.WriteString("\n")
	}
	return b.String()
}

// ---------- 配置:凭据只从环境变量读取 ----------

type LLMConfig struct {
	BaseURL string
	APIKey  string
	Model   string
}

func loadLLMConfig() LLMConfig {
	cfg := LLMConfig{
		BaseURL: os.Getenv("OCAGENT_BASE_URL"),
		APIKey:  os.Getenv("OCAGENT_API_KEY"),
		Model:   os.Getenv("OCAGENT_MODEL"),
	}
	if cfg.Model == "" {
		cfg.Model = "gpt-4o-mini"
	}
	return cfg
}
