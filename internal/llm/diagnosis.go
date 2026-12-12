package llm

// 诊断适配层:为 internal/diagnosis 提供 OpenAI 兼容的对话客户端(真实 + Mock)。
// 与旧 Client(面向 internal/tools 的 ChatCtx)并存,不改动旧协议路径。
// 本库不解析 flags、不读取环境变量、不调用 os.Exit;凭据由调用方显式传入。

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"sync/atomic"
	"time"
)

// DiagnosisConfig 诊断客户端配置。
type DiagnosisConfig struct {
	BaseURL       string
	APIKey        string
	Model         string
	PromptVersion string // 提示词版本标识(C05):随调用记账,便于对比不同提示词的效果
}

// MaxDiagResponseBytes 单次响应体硬上限(C05):防止异常模型回包撑爆内存。
const MaxDiagResponseBytes = 1 << 20 // 1MiB

// ErrResponseTooLarge 表示模型回包超过上限(C05):确定性错误,不重试。
var ErrResponseTooLarge = errors.New("LLM response too large")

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
	cfg      DiagnosisConfig
	http     *http.Client
	Backoff  time.Duration // 重试退避基数;测试可调小,生产默认 1s
	httpReqs atomic.Int64  // 实际 HTTP 请求数(C05):区别于逻辑 Chat 调用数
}

// HTTPRequests 返回实际发出的 HTTP 请求次数(C05):重试会让它大于逻辑调用数。
func (r *DiagnosisClient) HTTPRequests() int64 { return r.httpReqs.Load() }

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
		// 确定性错误不重试:超大回包/取消/超时/响应解析失败重试也不会变好
		if errors.Is(err, ErrResponseTooLarge) || ctx.Err() != nil ||
			strings.Contains(err.Error(), "read LLM response") ||
			strings.Contains(err.Error(), "invalid character") {
			return LLMReply{}, err
		}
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

	r.httpReqs.Add(1) // C05:每次实际 HTTP 请求计数(含重试)
	resp, err := r.http.Do(req)
	if err != nil {
		return LLMReply{}, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 500))
		return LLMReply{}, &APIError{StatusCode: resp.StatusCode, Body: string(b)}
	}
	// C05:响应体硬上限;超限明确报错,不把异常大包整读进内存
	limited := io.LimitReader(resp.Body, MaxDiagResponseBytes+1)
	b, err := io.ReadAll(limited)
	if err != nil {
		return LLMReply{}, fmt.Errorf("read LLM response: %w", err)
	}
	if len(b) > MaxDiagResponseBytes {
		return LLMReply{}, fmt.Errorf("%w: >%d bytes", ErrResponseTooLarge, MaxDiagResponseBytes)
	}
	var out diagChatResp
	if err := json.Unmarshal(b, &out); err != nil {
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
// 任务3/5:react/plan 脚本为白名单动作;报告为草稿协议(evidence 为对象数组,行号取自真实取证输出)。
const (
	// DiagnosisMockSearchArgsPattern 是 react 循环 mock 的检索动作模板(占位符为 evidence_id)。
	DiagnosisMockSearchArgsPattern = `{"action":"search_lines","evidence_id":%q,"pattern":"oom|no space|error|panic|expired|certificate","max_lines":20}`
	// DiagnosisMockPlanActions 是 planner 分支的动作计划(target 由任务上下文解析)。
	DiagnosisMockPlanActions = `{"steps":[{"name":"scan disk errors in evidence","action":"search_lines","pattern":"oom|no space|error|panic|expired","max_lines":20},{"name":"inspect recent evidence tail","action":"tail_lines","max_lines":5}]}`
	// DiagnosisMockLegacyReport 是旧格式报告(协议兼容测试夹具;mock 本体走草稿协议)。
	DiagnosisMockLegacyReport = `{"summary":"legacy disk report","root_cause":"legacy","severity":"P2","evidence":["app.log:1 legacy"],"actions":["legacy"]}`
)

// DiagnosisMock 是零外呼的剧本客户端:即使环境残留真实凭据也绝不联网。
type DiagnosisMock struct{}

func NewDiagnosisMock() *DiagnosisMock { return &DiagnosisMock{} }

var (
	diagEvIDPattern = regexp.MustCompile(`ev-[0-9a-f]{16}`)
	diagOOMLine     = regexp.MustCompile(`(?m)^(\d+):.*(OOMKilled|out of memory)`)
	diagNoSpaceLine = regexp.MustCompile(`(?m)^(\d+):.*no space`)
	diagCertLine    = regexp.MustCompile(`(?m)^(\d+):.*(x509|certificate|expired)`)
)

func diagExtractEvidenceID(text string) string {
	return diagEvIDPattern.FindString(text)
}

func diagExtractLine(re *regexp.Regexp, text string) int64 {
	if m := re.FindStringSubmatch(text); m != nil {
		var n int64
		if _, err := fmt.Sscanf(m[1], "%d", &n); err == nil && n > 0 {
			return n
		}
	}
	return 1
}

// diagPickReport 依据真实取证输出构造草稿报告(场景由数据决定,不由输入文件名决定)。
func diagPickReport(id, text string) string {
	actionsDisk := []string{"清理 /data 过期缓存段或对数据盘扩容", "为 /data 增加 90% 水位告警"}
	actionsOOM := []string{"限制进程内存或提高限额", "排查泄漏与并发峰值"}
	actionsCert := []string{"轮换证书", "加证书到期监控"}
	if m := diagNoSpaceLine.FindStringSubmatch(text); m != nil {
		return diagDraftJSON(id, diagExtractLine(diagNoSpaceLine, text), "磁盘空间告警:/data 分区写满导致写入失败",
			"证据显示应用写入持续报 no space left on device,GC 驱逐未能缓解", "P2", actionsDisk)
	}
	if m := diagOOMLine.FindStringSubmatch(text); m != nil {
		return diagDraftJSON(id, diagExtractLine(diagOOMLine, text), "进程因内存超限被终止(OOM)",
			"证据显示进程 OOMKilled/内存耗尽,与磁盘容量无关", "P1", actionsOOM)
	}
	if m := diagCertLine.FindStringSubmatch(text); m != nil {
		return diagDraftJSON(id, diagExtractLine(diagCertLine, text), "证书过期/校验失败",
			"证据显示 x509 证书已过期或校验失败,与内存和磁盘无关", "P1", actionsCert)
	}
	return diagDraftJSON(id, 0, "取证未命中目标症状,无法产出结论",
		"取证输出中未出现已知症状关键词", "P3", []string{"人工复核证据范围"})
}

func diagDraftJSON(id string, line int64, summary, root, sev string, actions []string) string {
	ev := "[]"
	if line > 0 {
		ev = fmt.Sprintf(`[{"id":%q,"start_line":%d,"end_line":%d}]`, id, line, line)
	}
	acts, _ := json.Marshal(actions)
	return fmt.Sprintf(`{"summary":%q,"root_cause":%q,"severity":%q,"evidence":%s,"actions":%s}`,
		summary, root, sev, ev, acts)
}

func (m *DiagnosisMock) Chat(ctx context.Context, msgs []Message, tools []ToolDefinition) (LLMReply, error) {
	sys := msgs[0].Content
	last := msgs[len(msgs)-1]
	id := diagExtractEvidenceID(sys)
	switch {
	case strings.Contains(sys, "ROLE: planner"):
		return LLMReply{Content: DiagnosisMockPlanActions}, nil
	case strings.Contains(sys, "ROLE: synthesis"):
		return LLMReply{Content: diagPickReport(id, diagMsgText(msgs))}, nil
	default: // react 循环
		if last.Role == "tool" {
			return LLMReply{Content: diagPickReport(id, last.Content)}, nil
		}
		return LLMReply{
			ToolName: "evidence_actions",
			ToolArgs: fmt.Sprintf(DiagnosisMockSearchArgsPattern, id),
		}, nil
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
