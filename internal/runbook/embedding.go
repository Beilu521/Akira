// embedding.go 在词袋检索之上叠加稠密向量召回,构成混合检索:
// 稀疏分(TF-IDF 余弦)抓关键词精确命中,稠密分(向量余弦)抓语义相似。
// 语料向量在构造时一次性算好 —— embedding 失败属装配期错误,直接返回 error
// 由装配层决定去留;查询期故障则降级为纯 TF-IDF,检索链路不死。
package runbook

import (
	"context"
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"
)

// Embedder 把一批文本变成等长且按输入顺序对齐的稠密向量。
// llm.EmbeddingClient 与测试 fake 均以结构化方式满足本接口,无需显式依赖。
type Embedder interface {
	Embed(ctx context.Context, texts []string) ([][]float64, error)
}

// defaultEmbeddingAlpha 是未配置 Alpha 时的向量分权重。
const defaultEmbeddingAlpha = 0.6

// EmbeddingOptions 混合检索配置。
type EmbeddingOptions struct {
	// Alpha 是向量分权重:混合分 = Alpha*向量余弦 + (1-Alpha)*TF-IDF 分;非正数取默认 0.6。
	Alpha float64
	// Logf 是降级等事件的通知钩子;nil 时静默。
	Logf func(string, ...any)
}

// EmbeddingRetriever 包装 InProcessRetriever 与 Embedder 的混合检索器。
type EmbeddingRetriever struct {
	base     *InProcessRetriever
	embedder Embedder
	alpha    float64
	logf     func(string, ...any)
	docs     []vecDoc             // 语料向量,构造时一次性计算
	byRb     map[*Runbook]*vecDoc // 命中条目 → 语料向量;base.Search 按得分排序,靠指针回查
	dim      int
}

// vecDoc 是一条语料的稠密向量及其 L2 范数。
type vecDoc struct {
	rb   *Runbook
	vec  []float64
	norm float64
}

// NewEmbeddingRetriever 构造混合检索器:先建 TF-IDF 索引,再把语料一次性向量化。
// 语料 embedding 失败/条数不符/维度不齐都是装配期错误,返回 error,不带病进入运行时。
func NewEmbeddingRetriever(rbs []*Runbook, embedder Embedder, opts EmbeddingOptions) (*EmbeddingRetriever, error) {
	if embedder == nil {
		return nil, errors.New("embedding retriever: embedder 为 nil")
	}
	alpha := opts.Alpha
	if alpha <= 0 {
		alpha = defaultEmbeddingAlpha
	}
	r := &EmbeddingRetriever{
		base:     NewInProcessRetriever(rbs),
		embedder: embedder,
		alpha:    alpha,
		logf:     opts.Logf,
		byRb:     make(map[*Runbook]*vecDoc, len(rbs)),
	}
	if len(rbs) == 0 {
		return r, nil
	}
	// 与 InProcessRetriever 用同一段语料文本:标题 + 关键词
	texts := make([]string, len(rbs))
	for i, rb := range rbs {
		texts[i] = strings.ToLower(rb.Title + " " + strings.Join(rb.Keywords, " "))
	}
	// 检索接口不带 ctx(与 diagnosis 的 Retriever 契约一致),超时由 embedder 内部的 http.Client 兜底
	vecs, err := embedder.Embed(context.Background(), texts)
	if err != nil {
		return nil, fmt.Errorf("语料向量化失败: %w", err)
	}
	if len(vecs) != len(rbs) {
		return nil, fmt.Errorf("语料向量条数不符: 期望 %d 实际 %d", len(rbs), len(vecs))
	}
	r.docs = make([]vecDoc, len(rbs))
	for i, rb := range rbs {
		if len(vecs[i]) == 0 {
			return nil, fmt.Errorf("语料向量 %s 为空", rb.ID)
		}
		if i > 0 && len(vecs[i]) != len(vecs[0]) {
			return nil, fmt.Errorf("语料向量维度不齐: %s 是 %d 维,首条 %s 是 %d 维",
				rb.ID, len(vecs[i]), rbs[0].ID, len(vecs[0]))
		}
		r.docs[i] = vecDoc{rb: rb, vec: vecs[i], norm: sliceNorm(vecs[i])}
		r.byRb[rb] = &r.docs[i]
	}
	r.dim = len(vecs[0])
	return r, nil
}

// Search 混合检索。topK<=0 返回 nil;查询向量不可用(失败/条数不符/维度不齐)时
// 降级为纯 TF-IDF 结果并记 Logf。混合分 = alpha*向量余弦 + (1-alpha)*TF-IDF 分;
// 同分按 Runbook.ID 升序稳定排序,两次检索结果可复现。
func (r *EmbeddingRetriever) Search(query string, topK int) []Match {
	if topK <= 0 {
		return nil
	}
	// 混合需要每个条目的稀疏分:取全量再截断,而不是只拿 base 的 topK
	tfidf := r.base.Search(query, len(r.base.docs))
	if len(tfidf) == 0 {
		return nil
	}
	qvec, err := r.embedQuery(query)
	if err != nil {
		if r.logf != nil {
			r.logf("查询向量化失败,降级为纯 TF-IDF: %v", err)
		}
		return truncateHits(tfidf, topK)
	}
	if len(qvec) != r.dim {
		if r.logf != nil {
			r.logf("查询向量维度 %d 与语料维度 %d 不齐,降级为纯 TF-IDF", len(qvec), r.dim)
		}
		return truncateHits(tfidf, topK)
	}
	hits := make([]Match, len(tfidf))
	for i, m := range tfidf {
		vec := 0.0
		if doc := r.byRb[m.Runbook]; doc != nil {
			vec = sliceCosine(qvec, doc.vec, doc.norm)
		}
		hits[i] = Match{Runbook: m.Runbook, Score: r.alpha*vec + (1-r.alpha)*m.Score}
	}
	sort.Slice(hits, func(i, j int) bool {
		if hits[i].Score != hits[j].Score {
			return hits[i].Score > hits[j].Score
		}
		return hits[i].Runbook.ID < hits[j].Runbook.ID
	})
	return truncateHits(hits, topK)
}

// embedQuery 向量化单条查询,并校验回包形状。
func (r *EmbeddingRetriever) embedQuery(query string) ([]float64, error) {
	vecs, err := r.embedder.Embed(context.Background(), []string{query})
	if err != nil {
		return nil, err
	}
	if len(vecs) != 1 {
		return nil, fmt.Errorf("查询向量条数不符: 期望 1 实际 %d", len(vecs))
	}
	if len(vecs[0]) == 0 {
		return nil, errors.New("查询向量为空")
	}
	return vecs[0], nil
}

// sliceNorm / sliceCosine 是 []float64 版向量工具,与 retriever.go 的 map 版互不影响。
func sliceNorm(v []float64) float64 {
	sum := 0.0
	for _, x := range v {
		sum += x * x
	}
	return math.Sqrt(sum)
}

func sliceCosine(a, b []float64, bnorm float64) float64 {
	if len(a) != len(b) {
		return 0
	}
	dot := 0.0
	for i := range a {
		dot += a[i] * b[i]
	}
	an := sliceNorm(a)
	if an == 0 || bnorm == 0 {
		return 0
	}
	return dot / (an * bnorm)
}

// truncateHits 按检索契约截断结果。
func truncateHits(hits []Match, topK int) []Match {
	if len(hits) > topK {
		return hits[:topK]
	}
	return hits
}
