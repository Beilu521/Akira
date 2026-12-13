package app

// 迭代 D:Runbook 候选批准前的独立评估 —— 冻结标注集上对齐基线,
// 合并候选后 Top-1 下降即拒绝批准,防止"知识改善"变成检索回退。

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"akira-reference/internal/runbook"
)

// RetrievalCase 是评测集一行(与 testdata/platform/eval_cases.jsonl 同格式)。
type RetrievalCase struct {
	ID              string `json:"id"`
	Title           string `json:"title"`
	ExpectedRunbook string `json:"expected_runbook"` // 空 = 应拒绝,不进命中分母
}

// LoadRetrievalCases 读 JSONL 标注集;坏行报错,不静默跳过。
func LoadRetrievalCases(path string) ([]RetrievalCase, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("读评测集失败: %w", err)
	}
	defer f.Close()
	var out []RetrievalCase
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := sc.Text()
		if strings.TrimSpace(line) == "" {
			continue
		}
		var c RetrievalCase
		if err := json.Unmarshal([]byte(line), &c); err != nil {
			return nil, fmt.Errorf("评测集行损坏: %w", err)
		}
		out = append(out, c)
	}
	return out, sc.Err()
}

// RetrievalScore 是同一口径的分项得分(与 C02 对比口径一致)。
type RetrievalScore struct {
	Labeled int
	Top1    int
	Top3    int
	Wrong   int
	Miss    int
}

// ScoreRetrieval 对标注集打分;threshold 与 workflow 命中阈值一致(0.2)。
func ScoreRetrieval(rbs []*runbook.Runbook, cases []RetrievalCase, threshold float64) RetrievalScore {
	r := runbook.NewInProcessRetriever(rbs)
	var s RetrievalScore
	for _, c := range cases {
		if c.ExpectedRunbook == "" {
			continue // 应拒绝样本不进命中分子分母(见 C04 口径)
		}
		s.Labeled++
		hits := r.Search(c.Title, 3)
		if len(hits) == 0 || hits[0].Score < threshold {
			s.Miss++
			continue
		}
		if hits[0].Runbook.ID == c.ExpectedRunbook {
			s.Top1++
		} else {
			s.Wrong++
		}
		for _, h := range hits {
			if h.Runbook.ID == c.ExpectedRunbook {
				s.Top3++
				break
			}
		}
	}
	return s
}
