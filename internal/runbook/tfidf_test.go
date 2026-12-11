package runbook

import "testing"

// 任务8:真 TF-IDF 检索(IDF 权重实现并验证)。

func TestTfidfRetrieverRanking(t *testing.T) {
	r := NewTfidfRetriever(Defaults())
	hits := r.Search("应用日志持续报 no space left on device,/data 分区使用率 97%", 3)
	if len(hits) == 0 || hits[0].Runbook.ID != "rb-disk-full" {
		t.Fatalf("tfidf top1 = %+v, want rb-disk-full", hits)
	}
	oom := r.Search("pod killed: OOMKilled out of memory", 1)
	if len(oom) == 0 || oom[0].Runbook.ID != "rb-oom" {
		t.Fatalf("tfidf oom top1 = %+v", oom)
	}
}

// IDF 效果:稀有判别词的权重高于高频通用词。
func TestTfidfIDFWeighting(t *testing.T) {
	r := NewTfidfRetriever(Defaults())
	rare, okRare := r.idf["crashloop"]
	common, okCommon := r.idf["内存"] // 出现在 rb-oom 与 rb-redis-mem 两个条目
	if !okRare || !okCommon {
		t.Fatalf("idf missing terms: rare=%v common=%v", okRare, okCommon)
	}
	if rare <= common {
		t.Fatalf("rare term idf (%.3f) should exceed common (%.3f)", rare, common)
	}
}

// 与词袋检索同契约:topK<=0 返回空。
func TestTfidfTopKNonPositive(t *testing.T) {
	r := NewTfidfRetriever(Defaults())
	if hits := r.Search("磁盘", 0); len(hits) != 0 {
		t.Fatal("topK=0 must return empty")
	}
}
