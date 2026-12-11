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

// InProcessRetriever 是语料上的词频词袋余弦索引(注意:不是 TF-IDF,改进计划任务8澄清),
// 零外部依赖。万级条目内够用;超过该量级应迁移到向量库实现(接口边界由调用方定义)。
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

// TfidfRetriever 是带 IDF 权重的 TF-IDF 检索(任务8:实现并验证 IDF,而不是只改注释)。
// 稀有判别词(如 x509、OOMKilled)获得更高权重,高频通用词被压制。
type TfidfRetriever struct {
	docs []indexedRunbook
	idf  map[string]float64
}

// NewTfidfRetriever 构建带 IDF 的索引:idf = ln((N+1)/(df+1)) + 1(平滑,全有词也有基权)。
func NewTfidfRetriever(rbs []*Runbook) *TfidfRetriever {
	r := &TfidfRetriever{idf: map[string]float64{}}
	var tokenSets []map[string]bool
	for _, rb := range rbs {
		text := strings.ToLower(rb.Title + " " + strings.Join(rb.Keywords, " "))
		tokenSets = append(tokenSets, setOf(tokenize(text)))
	}
	n := float64(len(tokenSets))
	df := map[string]float64{}
	for _, ts := range tokenSets {
		for t := range ts {
			df[t]++
		}
	}
	for t, c := range df {
		r.idf[t] = math.Log((n+1)/(c+1)) + 1
	}
	for _, rb := range rbs {
		v := termVec(tokenize(strings.ToLower(rb.Title + " " + strings.Join(rb.Keywords, " "))))
		for t, tf := range v {
			v[t] = tf * r.idf[t]
		}
		r.docs = append(r.docs, indexedRunbook{rb: rb, vec: v, norm: vecNorm(v)})
	}
	return r
}

// Search 与词袋检索同契约;查询向量同样乘 IDF。
func (r *TfidfRetriever) Search(query string, topK int) []Match {
	if topK <= 0 {
		return nil
	}
	qv := termVec(tokenize(strings.ToLower(query)))
	for t, tf := range qv {
		qv[t] = tf * r.idf[t]
	}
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

func setOf(tokens []string) map[string]bool {
	m := make(map[string]bool, len(tokens))
	for _, t := range tokens {
		m[t] = true
	}
	return m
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
