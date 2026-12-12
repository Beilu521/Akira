package httpapi

// 任务10:HTTP 合同测试 —— 同一份断言在 stdlib 仪表盘与 Gin 传输层上都必须通过;
// 迁移框架不改变 URL/状态码/审批语义。gin 自带 panic 恢复与请求日志中间件。

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"akira-reference/internal/app"
	"akira-reference/internal/model"
	"akira-reference/internal/storage"
)

type fixture struct {
	svc  *app.PlatformService
	std  http.Handler
	gin  http.Handler
	auth http.Handler // 配置了 token 的 gin
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	store, err := storage.OpenPlatform(filepath.Join(t.TempDir(), "p.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	// 造一条 succeeded 事件 + schema2 报告
	if _, err := store.SubmitIncident(&model.Incident{
		ID: "inc-hx-1", SchemaVersion: 1, SourceID: "src", RuleID: "disk_full",
		Fingerprint: "fp", Severity: "P2", Title: "磁盘写满",
		FirstSeenMS: 1, LastSeenMS: 2, Count: 1, Status: model.IncidentSucceeded, Version: 1,
	}, "job-1", 0, time.Now()); err != nil {
		t.Fatal(err)
	}
	job, err := store.ClaimJob("owner-1", time.Now(), time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	payload := `{"summary":"磁盘写满","root_cause":"写入持续失败","severity":"P2","evidence":[{"id":"ev-1","start_line":1,"end_line":1}],"actions":["清理过期数据","扩容数据盘"]}`
	if err := store.CompleteJob(job.ID, "owner-1", job.Attempt, 2, payload); err != nil {
		t.Fatal(err)
	}

	svc := app.NewPlatformService(store)
	stdMux := http.NewServeMux()
	app.NewDashboard(svc).Register(stdMux)
	return &fixture{
		svc:  svc,
		std:  stdMux,
		gin:  New(svc, ""),
		auth: New(svc, "secret-token"),
	}
}

func do(t *testing.T, h http.Handler, method, url, body string) (int, string) {
	t.Helper()
	var rd *strings.Reader
	if body != "" {
		rd = strings.NewReader(body)
	} else {
		rd = strings.NewReader("")
	}
	var req *http.Request
	if method == http.MethodPost {
		req = httptest.NewRequest(method, url, rd)
		req.Header.Set("Content-Type", "application/json")
	} else {
		req = httptest.NewRequest(method, url, nil)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	return w.Code, w.Body.String()
}

// contractAssertions 两种传输层共用的合同断言。
func contractAssertions(t *testing.T, h http.Handler) {
	t.Helper()
	code, body := do(t, h, "GET", "/api/incidents?limit=10", "")
	if code != 200 {
		t.Fatalf("incidents = %d", code)
	}
	var list struct {
		Counts    map[string]int64 `json:"counts"`
		Incidents []struct {
			ID         string `json:"id"`
			Status     string `json:"status"`
			RuleID     string `json:"rule_id"`
			SourceID   string `json:"source_id"`
			Severity   string `json:"severity"`
			LastSeenMS int64  `json:"last_seen_ms"`
		} `json:"incidents"`
	}
	if err := json.Unmarshal([]byte(body), &list); err != nil {
		t.Fatalf("incidents body: %v", body)
	}
	if list.Counts[model.IncidentSucceeded] != 1 || len(list.Incidents) != 1 {
		t.Fatalf("incidents payload: %s", body)
	}
	inc := list.Incidents[0]
	if inc.ID != "inc-hx-1" || inc.Status != "succeeded" || inc.RuleID != "disk_full" ||
		inc.SourceID != "src" || inc.Severity != "P2" || inc.LastSeenMS <= 0 {
		t.Fatalf("incident DTO fields wrong (snake_case required): %+v body=%s", inc, body)
	}
	// 旧 Go 字段名不得再泄漏到响应
	for _, leaked := range []string{`"ID"`, `"LastSeenMS"`, `"RuleID"`, `"SourceID"`, `"SchemaVersion"`} {
		if strings.Contains(body, leaked) {
			t.Fatalf("Go field name leaked %s: %s", leaked, body)
		}
	}

	code, body = do(t, h, "GET", "/api/incident/inc-hx-1", "")
	if code != 200 || !strings.Contains(body, "磁盘写满") || !strings.Contains(body, "start_line") {
		t.Fatalf("incident detail: %d %s", code, body)
	}
	var detail struct {
		Incident struct {
			ID     string `json:"id"`
			RuleID string `json:"rule_id"`
		} `json:"incident"`
		Report struct {
			Summary string `json:"summary"`
		} `json:"report"`
		Approvals []struct {
			ActionIndex int64 `json:"action_index"`
		} `json:"approvals"`
	}
	if err := json.Unmarshal([]byte(body), &detail); err != nil {
		t.Fatalf("detail body: %v", body)
	}
	if detail.Incident.ID != "inc-hx-1" || detail.Incident.RuleID != "disk_full" || detail.Report.Summary != "磁盘写满" {
		t.Fatalf("detail DTO fields wrong: %+v", detail)
	}
	code, body = do(t, h, "GET", "/api/incident/no-such", "")
	if code != 404 {
		t.Fatalf("missing incident = %d", code)
	}
	code, _ = do(t, h, "GET", "/api/jobs", "")
	if code != 200 {
		t.Fatalf("jobs = %d", code)
	}
	code, _ = do(t, h, "GET", "/api/notifications", "")
	if code != 200 {
		t.Fatalf("notifications = %d", code)
	}
	code, _ = do(t, h, "GET", "/api/approvals", "")
	if code != 200 {
		t.Fatalf("approvals = %d", code)
	}

	// 审批语义:成功 / 重复 409 / 越界 400 / 缺参 400
	code, body = do(t, h, "POST", "/api/approve", `{"incident_id":"inc-hx-1","action_index":1,"approver":"beilu","note":"ok"}`)
	if code != 200 || !strings.Contains(body, "扩容数据盘") {
		t.Fatalf("approve = %d %s", code, body)
	}
	if code, _ = do(t, h, "POST", "/api/approve", `{"incident_id":"inc-hx-1","action_index":1,"approver":"beilu"}`); code != 409 {
		t.Fatalf("duplicate approve = %d, want 409", code)
	}
	if code, _ = do(t, h, "POST", "/api/approve", `{"incident_id":"inc-hx-1","action_index":9,"approver":"x"}`); code != 400 {
		t.Fatalf("out-of-range approve = %d, want 400", code)
	}
	if code, _ = do(t, h, "POST", "/api/approve", `{"action_index":1}`); code != 400 {
		t.Fatalf("missing params approve = %d, want 400", code)
	}
}

func TestContractParity(t *testing.T) {
	// 每个子测试独立 fixture:审批会落库,共享 store 会让第二个子测试重复审批命中 409。
	t.Run("stdlib", func(t *testing.T) {
		f := newFixture(t)
		contractAssertions(t, f.std)
	})
	t.Run("gin", func(t *testing.T) {
		f := newFixture(t)
		contractAssertions(t, f.gin)
	})
}

// TestGinAuthRequired 配置 token 后:/api 未带 Bearer → 401;带错 → 401;带对 → 200。
func TestGinAuthRequired(t *testing.T) {
	f := newFixture(t)
	req := httptest.NewRequest("GET", "/api/incidents", nil)
	w := httptest.NewRecorder()
	f.auth.ServeHTTP(w, req)
	if w.Code != 401 {
		t.Fatalf("no token = %d, want 401", w.Code)
	}
	req2 := httptest.NewRequest("GET", "/api/incidents", nil)
	req2.Header.Set("Authorization", "Bearer wrong")
	w2 := httptest.NewRecorder()
	f.auth.ServeHTTP(w2, req2)
	if w2.Code != 401 {
		t.Fatalf("wrong token = %d, want 401", w2.Code)
	}
	req3 := httptest.NewRequest("GET", "/api/incidents", nil)
	req3.Header.Set("Authorization", "Bearer secret-token")
	w3 := httptest.NewRecorder()
	f.auth.ServeHTTP(w3, req3)
	if w3.Code != 200 {
		t.Fatalf("correct token = %d, want 200", w3.Code)
	}
}
