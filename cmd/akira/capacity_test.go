package main

// C06:可复现容量基线 —— 合成日志测扫描吞吐与逐行匹配延迟分布(P50/P95),
// 记录环境/Go 版本/样例规模/CPU,供他人按同配置复跑并对照。

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"testing"
	"time"

	"akira-reference/internal/detector"
	"akira-reference/internal/model"
)

func TestC06CapacityBaseline(t *testing.T) {
	if testing.Short() {
		t.Skip("short mode")
	}
	const lines = 100000
	dir := t.TempDir()
	path := filepath.Join(dir, "capacity.log")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < lines; i++ {
		// 2% 异常率:规则层要处理的命中行约 2000
		if i%50 == 0 {
			fmt.Fprintf(f, "2026-12-12 10:00:00 ERROR [disk] write /data: no space left on device seg=%d\n", i)
		} else {
			fmt.Fprintf(f, "2026-12-12 10:00:00 INFO [api] request served path=/api/items id=%d cost=3ms\n", i)
		}
	}
	_ = f.Close()

	rules := []model.Rule{
		{ID: "disk_full", Pattern: "no space left on device", Component: "disk", Severity: "P2"},
		{ID: "oom", Pattern: "OOMKilled|out of memory", Component: "app", Severity: "P1"},
	}
	eng, err := detector.New(rules)
	if err != nil {
		t.Fatal(err)
	}

	// 整体扫描吞吐(含文件 IO)
	start := time.Now()
	matches, err := eng.ScanFile(path, nil, nil)
	scanDur := time.Since(start)
	if err != nil {
		t.Fatal(err)
	}
	rate := float64(lines) / scanDur.Seconds()

	// 逐行匹配延迟分布(纯规则引擎,反映稳态成本)
	sample := []string{
		"2026-12-12 10:00:00 ERROR [disk] no space left on device",
		"2026-12-12 10:00:00 INFO [api] request served cost=3ms",
	}
	// 单次 Match 在世界时钟分辨率下约为 0(纳秒级),按 1000 次一批测延迟分布
	const batch = 1000
	var lat []int64 // 每批纳秒
	for b := 0; b < 100; b++ {
		t0 := time.Now()
		for i := 0; i < batch; i++ {
			_ = eng.Match(sample[(b+i)%2])
		}
		lat = append(lat, time.Since(t0).Nanoseconds())
	}
	sort.Slice(lat, func(i, j int) bool { return lat[i] < lat[j] })
	p50 := lat[len(lat)*50/100]
	p95 := lat[len(lat)*95/100]

	t.Logf("C06 容量基线: GOOS=%s GOARCH=%s Go=%s CPU=%d lines=%d matches=%d scan=%s rate=%.0f lines/s match_%dx_p50=%dns match_%dx_p95=%dns",
		runtime.GOOS, runtime.GOARCH, runtime.Version(), runtime.NumCPU(), lines, len(matches),
		scanDur.Round(time.Millisecond), rate, batch, p50, batch, p95)
	if len(matches) != lines/50 {
		t.Fatalf("matches=%d, want %d", len(matches), lines/50)
	}
}
