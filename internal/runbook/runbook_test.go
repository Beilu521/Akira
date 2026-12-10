package runbook

import "testing"

func TestRetrieverRanking(t *testing.T) {
	r := NewInProcessRetriever(Defaults())
	hits := r.Search("应用日志持续报 no space left on device,/data 分区使用率 97%", 1)
	if len(hits) == 0 || hits[0].Runbook.ID != "rb-disk-full" {
		t.Fatalf("disk alert should rank rb-disk-full first, got %+v", hits)
	}
	if hits[0].Score < 0.2 {
		t.Errorf("disk hit score %.2f below threshold", hits[0].Score)
	}
	miss := r.Search("办公室考勤机离线", 1)
	if len(miss) > 0 && miss[0].Score >= 0.2 {
		t.Errorf("unrelated query should miss, got %.2f for %s", miss[0].Score, miss[0].Runbook.ID)
	}
}

// topK<=0 必须返回空,不允许负切片 panic。
func TestSearchTopKNonPositive(t *testing.T) {
	r := NewInProcessRetriever(Defaults())
	for _, k := range []int{0, -1} {
		if hits := r.Search("磁盘", k); len(hits) != 0 {
			t.Errorf("topK=%d should return empty, got %d hits", k, len(hits))
		}
	}
}

// 同分条目按 ID 升序稳定排序:两次检索结果可复现。
func TestSearchStableTiebreak(t *testing.T) {
	corpus := []*Runbook{
		{ID: "rb-b", Title: "identical issue", Keywords: []string{"same"}},
		{ID: "rb-a", Title: "identical issue", Keywords: []string{"same"}},
	}
	r := NewInProcessRetriever(corpus)
	for i := 0; i < 2; i++ {
		hits := r.Search("same issue", 2)
		if len(hits) != 2 || hits[0].Runbook.ID != "rb-a" || hits[1].Runbook.ID != "rb-b" {
			t.Fatalf("tie not ordered by ID: %+v", hits)
		}
	}
}

func TestDefaultsCompiled(t *testing.T) {
	rbs := Defaults()
	if len(rbs) == 0 {
		t.Fatal("empty corpus")
	}
	var diskFull *Runbook
	for _, rb := range rbs {
		for _, s := range rb.Steps {
			if s.Evidence != "" && s.EvidenceRE() == nil {
				t.Errorf("runbook %s step %q: evidence regex not compiled", rb.ID, s.Name)
			}
		}
		if rb.ID == "rb-disk-full" {
			diskFull = rb
		}
	}
	if diskFull == nil || len(diskFull.Steps) == 0 {
		t.Fatal("rb-disk-full missing or has no executable steps")
	}
}

func TestTokenize(t *testing.T) {
	got := tokenize("磁盘disk-full oom 97")
	for _, want := range []string{"磁盘", "disk", "full", "oom", "97"} {
		if !containsToken(got, want) {
			t.Errorf("tokenize missing %q in %v", want, got)
		}
	}
}

func containsToken(tokens []string, want string) bool {
	for _, t := range tokens {
		if t == want {
			return true
		}
	}
	return false
}
