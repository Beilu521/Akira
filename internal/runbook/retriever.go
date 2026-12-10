package runbook

import (
	"math"
	"sort"
	"strings"
	"unicode"
)

// Match 是一次检索命中。
type Match struct {
	Runbook *Runbook
	Score   float64
}

// InProcessRetriever 是语料上的词袋余弦索引,零外部依赖。
// 万级条目内够用;超过该量级应迁移到向量库实现(接口边界由调用方定义)。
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

// Search 返回得分最高的 topK 个命中;topK<=0 返回空而非负切片 panic。
// 同分条目按 ID 升序稳定排序,保证两次检索结果可复现。
func (r *InProcessRetriever) Search(query string, topK int) []Match {
	if topK <= 0 {
		return nil
	}
	qv := termVec(tokenize(strings.ToLower(query)))
	hits := make([]Match, 0, len(r.docs))
	for _, d := range r.docs {
		hits = append(hits, Match{Runbook: d.rb, Score: cosine(qv, d.vec)})
	}
	sort.Slice(hits, func(i, j int) bool {
		if hits[i].Score != hits[j].Score {
			return hits[i].Score > hits[j].Score
		}
		return hits[i].Runbook.ID < hits[j].Runbook.ID
	})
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
