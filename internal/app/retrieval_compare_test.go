package app_test

// C02:冻结语料下的检索策略对比(词袋 vs TF-IDF) —— Top1/Top3/误匹配/漏匹配/误例分项输出。
// 默认策略由 Assemble 决定;本测试只产出可复现数字,不在指标差时盲切默认。

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"akira-reference/internal/runbook"
)

type retrievalCase struct {
	ID              string `json:"id"`
	Title           string `json:"title"`
	ExpectedRunbook string `json:"expected_runbook"`
	Lang            string `json:"lang"`
}

type retrievalScore struct {
	Top1, Top3, WrongMatch, Miss int
	Examples                     []string
}

func scoreRetriever(r interface {
	Search(string, int) []runbook.Match
}, cases []retrievalCase, threshold float64) retrievalScore {
	var s retrievalScore
	for _, c := range cases {
		if c.ExpectedRunbook == "" {
			continue // 应拒绝对本不计入命中分子分母
		}
		hits := r.Search(c.Title, 3)
		if len(hits) == 0 || hits[0].Score < threshold {
			s.Miss++
			s.Examples = append(s.Examples, "miss:"+c.ID)
			continue
		}
		if hits[0].Runbook.ID == c.ExpectedRunbook {
			s.Top1++
		} else {
			s.WrongMatch++
			s.Examples = append(s.Examples, "wrong:"+c.ID+" got="+hits[0].Runbook.ID)
		}
		top3 := false
		for _, h := range hits {
			if h.Runbook.ID == c.ExpectedRunbook {
				top3 = true
			}
		}
		if top3 {
			s.Top3++
		}
	}
	return s
}

func TestC02RetrievalComparison(t *testing.T) {
	f, err := os.Open(filepath.Join("..", "..", "testdata", "platform", "eval_cases.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var cases []retrievalCase
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		if strings.TrimSpace(sc.Text()) == "" {
			continue
		}
		var c retrievalCase
		if err := json.Unmarshal(sc.Bytes(), &c); err != nil {
			t.Fatal(err)
		}
		cases = append(cases, c)
	}
	rbs := runbook.Defaults()
	bag := scoreRetriever(runbook.NewInProcessRetriever(rbs), cases, 0.2)
	tfidf := scoreRetriever(runbook.NewTfidfRetriever(rbs), cases, 0.2)
	t.Logf("C02 检索对比(有标签案例 %d): bag top1=%d top3=%d wrong=%d miss=%d | tfidf top1=%d top3=%d wrong=%d miss=%d",
		len(cases)-2, bag.Top1, bag.Top3, bag.WrongMatch, bag.Miss,
		tfidf.Top1, tfidf.Top3, tfidf.WrongMatch, tfidf.Miss)
	if len(bag.Examples) > 0 {
		t.Logf("bag 误例(前5): %v", bag.Examples[:minInt(5, len(bag.Examples))])
	}
	if len(tfidf.Examples) > 0 {
		t.Logf("tfidf 误例(前5): %v", tfidf.Examples[:minInt(5, len(tfidf.Examples))])
	}
	// 结构性底线:两种策略都必须可用,且至少有命中
	if bag.Top1 == 0 || tfidf.Top1 == 0 {
		t.Fatalf("both retrievers must produce hits: bag=%d tfidf=%d", bag.Top1, tfidf.Top1)
	}
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}
