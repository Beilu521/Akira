package llm

// 诊断适配层:为 internal/diagnosis 提供 OpenAI 兼容的对话客户端(真实 + Mock)。
// 与旧 Client(面向 internal/tools 的 ChatCtx)并存,不改动旧协议路径。
// 本库不解析 flags、不读取环境变量、不调用 os.Exit;凭据由调用方显式传入。

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"
)

// DiagnosisConfig 诊断客户端配置。
type DiagnosisConfig struct {
	BaseURL string
	APIKey  string
	Model   string
}

// LLMReply 是一轮诊断对话的产出:要么给最终答案,要么请求一次工具调用。
type LLMReply struct {
	Content    string
	ToolName   string
	ToolArgs   string     // JSON 字符串:OpenAI 协议中 arguments 是字符串而非对象
	ToolCallID string     // 服务端返回的调用 ID;回填对话时用
	ToolCalls  []ToolCall // 完整调用列表,assistant 消息原样回显
}

// DiagnosisClient 调用 OpenAI 兼容接口,带指数退避重试(5xx/429 重试,4xx 直接失败)。
type DiagnosisClient struct {
	cfg     DiagnosisConfig
	http    *http.Client
	Backoff time.Duration // 重试退避基数;测试可调小,生产默认 1s
}

// NewDiagnosisClient 构造诊断用真实客户端。
func NewDiagnosisClient(cfg DiagnosisConfig) *DiagnosisClient {
	return &DiagnosisClient{cfg: cfg, http: &http.Client{Timeout: 60 * time.Second}, Backoff: time.Second}
}

func (r *DiagnosisClient) Chat(ctx context.Context, msgs []Message, tools []ToolDefinition) (LLMReply, error) {
	var lastErr error
	for attempt := 0; attempt < 3; attempt++ {
		if attempt > 0 {
			backoff := r.Backoff << (attempt - 1)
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

type diagChatResp struct {
	Choices []struct {
		Message struct {
			Content   string     `json:"content"`
			ToolCalls []ToolCall `json:"tool_calls"`
		} `json:"message"`
	} `json:"choices"`
}

func (r *DiagnosisClient) chatOnce(ctx context.Context, msgs []Message, tools []ToolDefinition) (LLMReply, error) {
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
		return LLMReply{}, &APIError{StatusCode: resp.StatusCode, Body: string(b)}
	}
	var out diagChatResp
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

// DiagnosisMock 按 system 消息中的阶段标记(ROLE: planner / ROLE: synthesis)分脚本回包。
const (
	// DiagnosisMockGrepCmd 是 react 循环 mock 的取证请求。
	DiagnosisMockGrepCmd = `{"command":"grep -inE 'error|panic|no space' /evidence/app.log | head -20"}`
	// DiagnosisMockPlanJSON 是 planner 分支的剧本计划。
	DiagnosisMockPlanJSON = `{"steps":[{"name":"scan disk errors in evidence","command":"grep -inE 'error|panic|no space' /evidence/app.log | head -20"},{"name":"inspect recent evidence tail","command":"tail -5 /evidence/app.log"}]}`
	// DiagnosisMockReport 是取证命中 no space 时的剧本报告。
	DiagnosisMockReport = `{"summary":"磁盘空间告警:/data 分区写满导致写入失败","root_cause":"证据显示应用写入持续报 no space left on device,/data 使用率 97%,GC 驱逐未能缓解","severity":"P2","evidence":["app.log:12 write /data/cache/seg-77.bin: no space left on device","app.log:21 partition /data usage 97%"],"actions":["清理 /data 过期缓存段或对数据盘扩容","为 /data 增加 90% 水位告警","临时下调写入速率"]}`
	// DiagnosisMockReportBlocked 是未取证到目标内容时的降级报告。
	DiagnosisMockReportBlocked = `{"summary":"取证命令被安全闸门拦截,无法产出结论","root_cause":"LLM 请求的命令未通过黑名单/沙箱校验","severity":"P3","evidence":["工具返回的拦截错误原文"],"actions":["人工复核命令合法性后重试"]}`
)

// DiagnosisMock 是零外呼的剧本客户端:即使环境残留真实凭据也绝不联网。
type DiagnosisMock struct{}

func NewDiagnosisMock() *DiagnosisMock { return &DiagnosisMock{} }

func (m *DiagnosisMock) Chat(ctx context.Context, msgs []Message, tools []ToolDefinition) (LLMReply, error) {
	sys := msgs[0].Content
	last := msgs[len(msgs)-1]
	switch {
	case strings.Contains(sys, "ROLE: planner"):
		return LLMReply{Content: DiagnosisMockPlanJSON}, nil
	case strings.Contains(sys, "ROLE: synthesis"):
		if strings.Contains(diagMsgText(msgs), "no space") {
			return LLMReply{Content: DiagnosisMockReport}, nil
		}
		return LLMReply{Content: DiagnosisMockReportBlocked}, nil
	default: // react 循环
		if last.Role == "tool" {
			if strings.Contains(last.Content, "no space") {
				return LLMReply{Content: DiagnosisMockReport}, nil
			}
			return LLMReply{Content: DiagnosisMockReportBlocked}, nil
		}
		return LLMReply{ToolName: "sandbox_exec", ToolArgs: DiagnosisMockGrepCmd}, nil
	}
}

func diagMsgText(msgs []Message) string {
	var b strings.Builder
	for _, m := range msgs {
		b.WriteString(m.Content)
		b.WriteString("\n")
	}
	return b.String()
}
