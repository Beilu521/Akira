// embedding.go 为 runbook 混合检索提供 OpenAI 兼容的 /embeddings 客户端。
// 与旧链路 EmbedClient(依赖 config.LLMConfig)并存;本文件面向 diagnosis 装配,
// 凭据显式传入、不读环境变量,风格与 DiagnosisClient 对称:
// 5xx/429 指数退避重试,其余 4xx 直接失败,复用同一个 APIError。
package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"time"

	"akira-reference/internal/metrics"
)

// EmbeddingConfig embedding 客户端配置。
// embedding 模型与 chat 模型不是同一个;网关地址与 key 可与诊断客户端共用。
type EmbeddingConfig struct {
	BaseURL string
	APIKey  string
	Model   string
}

// EmbeddingClient 调 /embeddings 接口把文本变成稠密向量。
// 结构化实现 runbook.Embedder:Embed(ctx, texts) ([][]float64, error)。
type EmbeddingClient struct {
	cfg     EmbeddingConfig
	http    *http.Client
	Backoff time.Duration // 重试退避基数;测试可调小,生产默认 1s
}

// NewEmbeddingClient 构造 embedding 客户端;30s 超时(批量向量比单轮对话慢,给宽一点)。
func NewEmbeddingClient(cfg EmbeddingConfig) *EmbeddingClient {
	return &EmbeddingClient{cfg: cfg, http: &http.Client{Timeout: 30 * time.Second}, Backoff: time.Second}
}

// embeddingRequest / embeddingResponse 对应 /embeddings 协议
// (旧链路 embeddings.go 已占用 embedRequest/embedResponse 同形名字,这里另起名)。
type embeddingRequest struct {
	Model string   `json:"model"`
	Input []string `json:"input"`
}

type embeddingResponse struct {
	Data []struct {
		Index     int       `json:"index"`
		Embedding []float64 `json:"embedding"`
	} `json:"data"`
	Usage struct {
		TotalTokens int `json:"total_tokens"`
	} `json:"usage"`
}

// Embed 批量向量化,返回与 texts 等长且按输入顺序对齐的向量。
// 可靠性策略与 DiagnosisClient 对称:网络错误/5xx/429 最多 3 次指数退避重试,
// 其余 4xx 直接失败(模型名写错重试一百次也是错),ctx 取消立即返回。
func (c *EmbeddingClient) Embed(ctx context.Context, texts []string) ([][]float64, error) {
	if len(texts) == 0 {
		return nil, nil
	}
	var lastErr error
	for attempt := 0; attempt < 3; attempt++ {
		if attempt > 0 {
			backoff := c.Backoff << (attempt - 1)
			if backoff > 5*time.Second {
				backoff = 5 * time.Second
			}
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(backoff):
			}
		}
		vecs, err := c.embedOnce(ctx, texts)
		if err == nil {
			return vecs, nil
		}
		lastErr = err
		var apiErr *APIError
		if errors.As(err, &apiErr) && !apiErr.Retryable() {
			return nil, err
		}
	}
	return nil, lastErr
}

// embedOnce 执行一次 /embeddings 调用(不含重试逻辑)。
// 状态码错误统一包成 APIError(与 chat 同一类型),重试判定复用同一份逻辑。
func (c *EmbeddingClient) embedOnce(ctx context.Context, texts []string) ([][]float64, error) {
	buf, err := json.Marshal(embeddingRequest{Model: c.cfg.Model, Input: texts})
	if err != nil {
		metrics.RecordEmbedRequest("error", 0)
		return nil, fmt.Errorf("序列化请求失败: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, "POST",
		strings.TrimRight(c.cfg.BaseURL, "/")+"/embeddings", bytes.NewReader(buf))
	if err != nil {
		metrics.RecordEmbedRequest("error", 0)
		return nil, fmt.Errorf("创建请求失败: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+c.cfg.APIKey)
	req.Header.Set("Content-Type", "application/json")

	resp, err := c.http.Do(req)
	if err != nil {
		metrics.RecordEmbedRequest("error", 0)
		return nil, fmt.Errorf("请求 embeddings 失败: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 500))
		metrics.RecordEmbedRequest("error", 0)
		return nil, &APIError{StatusCode: resp.StatusCode, Body: string(b)}
	}
	var out embeddingResponse
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		metrics.RecordEmbedRequest("error", 0)
		return nil, fmt.Errorf("解析响应失败: %w", err)
	}
	if len(out.Data) != len(texts) {
		metrics.RecordEmbedRequest("error", 0)
		return nil, fmt.Errorf("向量条数不符: 期望 %d 实际 %d", len(texts), len(out.Data))
	}
	metrics.RecordEmbedRequest("ok", out.Usage.TotalTokens)
	// 协议不保证 data 按请求顺序返回,带 index —— 按 index 对齐;
	// 稳定排序:服务端不发 index(全为 0)时保持原顺序
	sort.SliceStable(out.Data, func(i, j int) bool { return out.Data[i].Index < out.Data[j].Index })
	vecs := make([][]float64, len(texts))
	for i, d := range out.Data {
		vecs[i] = d.Embedding
	}
	return vecs, nil
}
