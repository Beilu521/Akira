package main

// UTC 环境回归:time.Local=UTC 模拟 CI/生产 UTC 部署,
// 24h 时间线的当前小时桶必须命中(修复 map[time.Time] 按 Location 指针判等的缺陷)。

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestServeStatsUnderUTC(t *testing.T) {
	orig := time.Local
	time.Local = time.UTC
	defer func() { time.Local = orig }()

	s, _ := newTestServer(t) // 自带一条 time.Now() 的告警
	srv := httptest.NewServer(s.routes())
	defer srv.Close()

	resp, err := http.Get(srv.URL + "/api/stats")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var got statsResponse
	if err := json.NewDecoder(resp.Body).Decode(&got); err != nil {
		t.Fatal(err)
	}
	if len(got.AlertsByHour) != 24 {
		t.Fatalf("应 24 桶,实际 %d", len(got.AlertsByHour))
	}
	last := got.AlertsByHour[len(got.AlertsByHour)-1]
	if last.Count != 1 {
		t.Fatalf("UTC 下当前小时桶应有 1 条,实际 %+v", last)
	}
}
