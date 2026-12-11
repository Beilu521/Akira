package runbook

import (
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"math"
	"strings"
	"testing"
)

// fakeEmbedder 确定性 fake:文本词元按 FNV 哈希落到 dim 维桶,
// 共享关键词越多夹角越小,足以驱动混合排序断言。
// queryErr/queryDim 只作用于单文本(查询)调用,用于驱动降级分支;
// ragged 让语料各条向量维度渐增,用于驱动装配失败分支。
type fakeEmbedder struct {
	dim      int
	queryDim int
	queryErr error
	ragged   bool
	err      error
	calls    int
}

func (f *fakeEmbedder) Embed(_ context.Context, texts []string) ([][]float64, error) {
	f.calls++
	if f.err != nil {
		return nil, f.err
	}
	if len(texts) == 1 {
		if f.queryErr != nil {
			return nil, f.queryErr
		}
		if f.queryDim > 0 {
			return [][]float64{hashVec(texts[0], f.queryDim)}, nil
		}
	}
	out := make([][]float64, len(texts))
	for i, t := range texts {
		d := f.dim
		if f.ragged {
			d += i
		}
		out[i] = hashVec(t, d)
	}
	return out, nil
}

func hashVec(s string, dim int) []float64 {
	v := make([]float64, dim)
	for _, tok := range tokenize(strings.ToLower(s)) {
		h := fnv.New32a()
		h.Write([]byte(tok))
		v[h.Sum32()%uint32(dim)]++
	}
	return v
}

// 混合检索:disk-full 查询应排 rb-disk-full 第一(向量分与词袋分同向);
// 语料只在构造时向量化一次,查询不重算语料。
func TestEmbeddingHybridRanking(t *testing.T) {
	emb := &fakeEmbedder{dim: 8}
	r, err := NewEmbeddingRetriever(Defaults(), emb, EmbeddingOptions{})
	if err != nil {
		t.Fatalf("构造失败: %v", err)
	}
	if emb.calls != 1 {
		t.Errorf("语料应只在构造时向量化一次,实际 %d 次", emb.calls)
	}
	hits := r.Search("应用日志持续报 no space left on device,/data 分区使用率 97%", 1)
	if len(hits) == 0 || hits[0].Runbook.ID != "rb-disk-full" {
		t.Fatalf("disk query should rank rb-disk-full first, got %+v", hits)
	}
	if emb.calls != 2 {
		t.Errorf("一次查询只应触发一次 embedding,实际累计 %d 次", emb.calls)
	}
}

// Embedder 查询期报错时降级:结果与纯 TF-IDF 逐条一致,且记了 Logf(链路不死)。
func TestEmbeddingFallbackOnEmbedderError(t *testing.T) {
	rbs := Defaults()
	base := NewInProcessRetriever(rbs)
	var logs []string
	r, err := NewEmbeddingRetriever(rbs, &fakeEmbedder{dim: 8, queryErr: errors.New("embedding api down")},
		EmbeddingOptions{Logf: func(f string, a ...any) { logs = append(logs, fmt.Sprintf(f, a...)) }})
	if err != nil {
		t.Fatalf("构造失败: %v", err)
	}
	q := "应用日志持续报 no space left on device,/data 分区使用率 97%"
	assertSameAsTFIDF(t, r.Search(q, 3), base.Search(q, 3))
	if len(logs) == 0 {
		t.Error("降级时应记 Logf")
	}
}

// 查询向量维度与语料不齐时同样降级为纯 TF-IDF。
func TestEmbeddingFallbackOnDimMismatch(t *testing.T) {
	rbs := Defaults()
	base := NewInProcessRetriever(rbs)
	var logs []string
	r, err := NewEmbeddingRetriever(rbs, &fakeEmbedder{dim: 8, queryDim: 4},
		EmbeddingOptions{Logf: func(f string, a ...any) { logs = append(logs, fmt.Sprintf(f, a...)) }})
	if err != nil {
		t.Fatalf("构造失败: %v", err)
	}
	assertSameAsTFIDF(t, r.Search("磁盘写满", 2), base.Search("磁盘写满", 2))
	if len(logs) == 0 {
		t.Error("维度不齐降级时应记 Logf")
	}
}

// topK<=0 必须返回 nil,与 InProcessRetriever 契约一致。
func TestEmbeddingSearchTopKNonPositive(t *testing.T) {
	r, err := NewEmbeddingRetriever(Defaults(), &fakeEmbedder{dim: 8}, EmbeddingOptions{})
	if err != nil {
		t.Fatalf("构造失败: %v", err)
	}
	for _, k := range []int{0, -1} {
		if hits := r.Search("磁盘", k); hits != nil {
			t.Errorf("topK=%d should return nil, got %d hits", k, len(hits))
		}
	}
}

// 同分条目(向量分与词袋分都相同)按 ID 升序稳定排序,结果可复现。
func TestEmbeddingSearchStableTiebreak(t *testing.T) {
	corpus := []*Runbook{
		{ID: "rb-b", Title: "identical issue", Keywords: []string{"same"}},
		{ID: "rb-a", Title: "identical issue", Keywords: []string{"same"}},
	}
	r, err := NewEmbeddingRetriever(corpus, &fakeEmbedder{dim: 8}, EmbeddingOptions{})
	if err != nil {
		t.Fatalf("构造失败: %v", err)
	}
	for i := 0; i < 2; i++ {
		hits := r.Search("same issue", 2)
		if len(hits) != 2 || hits[0].Runbook.ID != "rb-a" || hits[1].Runbook.ID != "rb-b" {
			t.Fatalf("tie not ordered by ID: %+v", hits)
		}
	}
}

// 语料 embedding 失败/维度不齐/nil embedder 都是装配期错误,构造必须返回 error。
func TestNewEmbeddingRetrieverErrors(t *testing.T) {
	if _, err := NewEmbeddingRetriever(Defaults(), nil, EmbeddingOptions{}); err == nil {
		t.Error("nil embedder should fail construction")
	}
	if _, err := NewEmbeddingRetriever(Defaults(), &fakeEmbedder{dim: 8, err: errors.New("corpus boom")}, EmbeddingOptions{}); err == nil {
		t.Error("corpus embedding failure should fail construction")
	}
	if _, err := NewEmbeddingRetriever(Defaults(), &fakeEmbedder{dim: 8, ragged: true}, EmbeddingOptions{}); err == nil {
		t.Error("ragged corpus dims should fail construction")
	}
}

// Alpha 非正数取默认 0.6:与显式 0.6 的结果完全一致。
func TestEmbeddingAlphaDefault(t *testing.T) {
	rbs := Defaults()
	q := "kafka 消费积压 lag 上涨"
	r1, err := NewEmbeddingRetriever(rbs, &fakeEmbedder{dim: 8}, EmbeddingOptions{Alpha: 0})
	if err != nil {
		t.Fatalf("构造失败: %v", err)
	}
	r2, err := NewEmbeddingRetriever(rbs, &fakeEmbedder{dim: 8}, EmbeddingOptions{Alpha: 0.6})
	if err != nil {
		t.Fatalf("构造失败: %v", err)
	}
	h1, h2 := r1.Search(q, 3), r2.Search(q, 3)
	if len(h1) != len(h2) {
		t.Fatalf("hits count mismatch: %d vs %d", len(h1), len(h2))
	}
	for i := range h1 {
		if h1[i].Runbook.ID != h2[i].Runbook.ID || math.Abs(h1[i].Score-h2[i].Score) > 1e-12 {
			t.Errorf("Alpha=0 should equal 0.6: hit %d %.6f vs %.6f", i, h1[i].Score, h2[i].Score)
		}
	}
}

// assertSameAsTFIDF 逐条比对降级结果与纯 TF-IDF 结果的 ID 与得分。
func assertSameAsTFIDF(t *testing.T, hits, want []Match) {
	t.Helper()
	if len(hits) != len(want) {
		t.Fatalf("fallback hits count = %d, want %d", len(hits), len(want))
	}
	for i := range hits {
		if hits[i].Runbook.ID != want[i].Runbook.ID || math.Abs(hits[i].Score-want[i].Score) > 1e-12 {
			t.Errorf("fallback hit %d = {%s %.6f}, want {%s %.6f}",
				i, hits[i].Runbook.ID, hits[i].Score, want[i].Runbook.ID, want[i].Score)
		}
	}
}
