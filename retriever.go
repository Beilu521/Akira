package main

import (
	"math"
	"sort"
	"strings"
	"unicode"
)

// Retriever 按 query 选出最相关的 runbook。
// 接口边界使进程内索引可在语料/部署规模上来后平滑替换为远端向量库(Milvus 等),
// 调用方无感知。
type Retriever interface {
	Search(query string, topK int) []Match
}

// Match 是一次检索命中。
type Match struct {
	Runbook *Runbook
	Score   float64
}

// InProcessRetriever 是语料上的词袋余弦索引,零外部依赖。
// 万级条目内够用;超过该量级应迁移到向量库实现。
type InProcessRetriever struct {
	docs []indexedRunbook
}

type indexedRunbook struct {
	rb   *Runbook
	vec  map[string]float64
	norm float64
}

func NewInProcessRetriever(rbs []*Runbook) *InProcessRetriever {
	r := &InProcessRetriever{}
	for _, rb := range rbs {
		text := strings.ToLower(rb.Title + " " + strings.Join(rb.Keywords, " "))
		v := termVec(tokenize(text))
		r.docs = append(r.docs, indexedRunbook{rb: rb, vec: v, norm: vecNorm(v)})
	}
	return r
}

func (r *InProcessRetriever) Search(query string, topK int) []Match {
	qv := termVec(tokenize(strings.ToLower(query)))
	var hits []Match
	for _, d := range r.docs {
		hits = append(hits, Match{Runbook: d.rb, Score: cosine(qv, d.vec)})
	}
	sort.Slice(hits, func(i, j int) bool { return hits[i].Score > hits[j].Score })
	if len(hits) > topK {
		hits = hits[:topK]
	}
	return hits
}

// tokenize 切分 ASCII 词元与中文二字 bigram。
func tokenize(s string) []string {
	rs := []rune(s)
	var out []string
	var word strings.Builder
	var cjk []rune
	flushWord := func() {
		if word.Len() > 0 {
			out = append(out, word.String())
			word.Reset()
		}
	}
	flushCjk := func() {
		for i := 0; i+1 < len(cjk); i++ {
			out = append(out, string(cjk[i:i+2]))
		}
		cjk = cjk[:0]
	}
	for _, r := range rs {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			flushCjk()
			word.WriteRune(r)
		case unicode.Is(unicode.Han, r):
			flushWord()
			cjk = append(cjk, r)
		default:
			flushWord()
			flushCjk()
		}
	}
	flushWord()
	flushCjk()
	return out
}

func termVec(tokens []string) map[string]float64 {
	v := make(map[string]float64, len(tokens))
	for _, t := range tokens {
		v[t]++
	}
	return v
}

func vecNorm(v map[string]float64) float64 {
	sum := 0.0
	for _, x := range v {
		sum += x * x
	}
	return math.Sqrt(sum)
}

func dotVec(a, b map[string]float64) float64 {
	sum := 0.0
	for k, x := range a {
		sum += x * b[k]
	}
	return sum
}

func cosine(a, b map[string]float64) float64 {
	na, nb := vecNorm(a), vecNorm(b)
	if na == 0 || nb == 0 {
		return 0
	}
	return dotVec(a, b) / (na * nb)
}
