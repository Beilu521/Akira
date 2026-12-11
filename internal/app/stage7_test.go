package app_test

// 阶段7 验收:通知 jobs(Lite 记账不外呼 / Full webhook)、仪表盘 REST + 审批、
// K8s 采集器(注入 fake kubectl,声明资源)。

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"akira-reference/internal/app"
	"akira-reference/internal/model"
	"akira-reference/internal/storage"
)

// ---------- 通知 ----------

func TestNotifierSuppressedWithoutChannel(t *testing.T) {
	store, err := storage.OpenPlatform(filepath.Join(t.TempDir(), "p.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	id, err := store.CreateNotification("inc-1", "job-1", "webhook", `{"summary":"x"}`)
	if err != nil {
		t.Fatal(err)
	}
	n := app.NewNotifier(store, app.NotifierConfig{PollInterval: 30 * time.Millisecond})
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	_ = n.Run(ctx)

	notices, err := store.RecentNotifications(10)
	if err != nil || len(notices) == 0 {
		t.Fatalf("notifications = %v err=%v", notices, err)
	}
	if notices[0].Status != storage.NotifySuppressed || notices[0].ID != id {
		t.Fatalf("lite must suppress, got %+v", notices[0])
	}
}

func TestNotifierWebhookDelivery(t *testing.T) {
	var mu sync.Mutex
	var bodies []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var b map[string]any
		_ = json.NewDecoder(r.Body).Decode(&b)
		mu.Lock()
		bodies = append(bodies, b)
		mu.Unlock()
		w.WriteHeader(200)
	}))
	defer srv.Close()

	store, err := storage.OpenPlatform(filepath.Join(t.TempDir(), "p.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if _, err := store.CreateNotification("inc-1", "job-1", "webhook", `{"summary":"磁盘写满"}`); err != nil {
		t.Fatal(err)
	}
	n := app.NewNotifier(store, app.NotifierConfig{WebhookURL: srv.URL, PollInterval: 30 * time.Millisecond})
	ctx, cancel := context.WithTimeout(context.Background(), 800*time.Millisecond)
	defer cancel()
	_ = n.Run(ctx)

	mu.Lock()
	defer mu.Unlock()
	if len(bodies) != 1 {
		t.Fatalf("webhook calls = %d, want 1", len(bodies))
	}
	notices, _ := store.RecentNotifications(10)
	if notices[0].Status != storage.NotifySent {
		t.Fatalf("status = %q, want sent", notices[0].Status)
	}
}

// TestSchedulerCreatesNotificationOnTerminal 终态事件产生通知流水。
func TestSchedulerCreatesNotificationOnTerminal(t *testing.T) {
	store, err := storage.OpenPlatform(filepath.Join(t.TempDir(), "p.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	eng := mustEngine(t)
	s := app.NewScheduler(store, eng, testSchedulerConfig(1, 4, 30*time.Second, 50*time.Millisecond))
	s.SetNotifier(app.NewNotifier(store, app.NotifierConfig{}))

	id, _, err := s.SubmitAlert(diskFullAlert("disk_full", "write /data: no space left on device"), nil)
	if err != nil {
		t.Fatal(err)
	}
	runSchedulerFor(t, s, 1500*time.Millisecond)

	inc, _ := store.GetIncident(id)
	if inc.Status != model.IncidentSucceeded {
		t.Fatalf("status = %q", inc.Status)
	}
	notices, _ := store.RecentNotifications(10)
	if len(notices) != 1 || notices[0].IncidentID != id || notices[0].Status != storage.NotifyPending {
		t.Fatalf("notifications = %+v", notices)
	}
}

// ---------- 仪表盘 + 审批 ----------

func setupDashboard(t *testing.T) (*app.Dashboard, *storage.SQLiteStore, string) {
	t.Helper()
	store, err := storage.OpenPlatform(filepath.Join(t.TempDir(), "p.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	// 造一条 succeeded 事件 + 报告
	_, _ = store.SubmitIncident(&model.Incident{
		ID: "inc-dash-1", SchemaVersion: 1, SourceID: "src", RuleID: "disk_full",
		Fingerprint: "fp1", Severity: "P2", Title: "磁盘写满",
		FirstSeenMS: 1, LastSeenMS: 2, Count: 1, Status: model.IncidentSucceeded, Version: 1,
	}, "job-1", 0, time.Now())
	job, err := store.ClaimJob("owner-1", time.Now(), time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	payload := `{"summary":"磁盘写满","root_cause":"写入持续失败","severity":"P2","evidence":["ev-1"],"actions":["清理过期数据","扩容数据盘"]}`
	if err := store.CompleteJob(job.ID, "owner-1", job.Attempt, 1, payload); err != nil {
		t.Fatal(err)
	}
	return app.NewDashboard(store), store, payload
}

func TestDashboardIncidentsAndDetail(t *testing.T) {
	dash, store, _ := setupDashboard(t)
	mux := http.NewServeMux()
	dash.Register(mux)
	mux.HandleFunc("/", dash.Index)

	srv := httptest.NewServer(mux)
	defer srv.Close()

	resp, err := http.Get(srv.URL + "/api/incidents?limit=10")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var body struct {
		Counts    map[string]int64              `json:"counts"`
		Incidents []struct{ ID, Status string } `json:"incidents"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	if body.Counts[model.IncidentSucceeded] != 1 || len(body.Incidents) != 1 {
		t.Fatalf("bad payload: %+v", body)
	}

	resp2, err := http.Get(srv.URL + "/api/incident/inc-dash-1")
	if err != nil {
		t.Fatal(err)
	}
	defer resp2.Body.Close()
	var detail struct {
		Incident  struct{ Status string }       `json:"incident"`
		Report    struct{ Actions []string }    `json:"report"`
		Approvals []struct{ ActionIndex int64 } `json:"approvals"`
	}
	if err := json.NewDecoder(resp2.Body).Decode(&detail); err != nil {
		t.Fatal(err)
	}
	if detail.Incident.Status != model.IncidentSucceeded || len(detail.Report.Actions) != 2 {
		t.Fatalf("detail wrong: %+v", detail)
	}

	// 首页 HTML
	resp3, _ := http.Get(srv.URL + "/")
	page, _ := io.ReadAll(resp3.Body)
	resp3.Body.Close()
	if !strings.Contains(string(page), "Akira 平台仪表盘") {
		t.Fatal("dashboard page missing")
	}
	_ = store
}

func TestDashboardApproveFlow(t *testing.T) {
	dash, store, _ := setupDashboard(t)
	mux := http.NewServeMux()
	dash.Register(mux)
	srv := httptest.NewServer(mux)
	defer srv.Close()

	post := func(body string) (int, map[string]any) {
		resp, err := http.Post(srv.URL+"/api/approve", "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var out map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&out)
		return resp.StatusCode, out
	}

	// 合法审批
	code, out := post(`{"incident_id":"inc-dash-1","action_index":1,"approver":"beilu","note":"ok"}`)
	if code != 200 || out["status"] != "granted" || out["action"] != "扩容数据盘" {
		t.Fatalf("approve = %d %v", code, out)
	}
	// 重复审批 → 409
	if code, _ := post(`{"incident_id":"inc-dash-1","action_index":1,"approver":"beilu"}`); code != 409 {
		t.Fatalf("duplicate approve = %d, want 409", code)
	}
	// 越界动作 → 400
	if code, _ := post(`{"incident_id":"inc-dash-1","action_index":9,"approver":"x"}`); code != 400 {
		t.Fatalf("out-of-range approve = %d, want 400", code)
	}
	// 台账
	granted, err := store.HasApproval("inc-dash-1", 1)
	if err != nil || !granted {
		t.Fatalf("HasApproval = %v err=%v", granted, err)
	}
}

// ---------- K8s 采集器 ----------

const fakeEventsJSON = `{"items":[
 {"metadata":{"name":"pod-x.1"},"type":"Warning","reason":"BackOff","message":"Back-off restarting failed container","count":7,"lastTimestamp":"2026-12-10T09:00:00Z"},
 {"metadata":{"name":"pod-x.1"},"type":"Warning","reason":"BackOff","message":"Back-off restarting failed container","count":7,"lastTimestamp":"2026-12-10T09:00:00Z"}
]}`
const fakePodsJSON = `{"items":[
 {"metadata":{"name":"pod-crashy"},"status":{"phase":"Running","containerStatuses":[
   {"ready":false,"state":{"waiting":{"reason":"CrashLoopBackOff"}}}]}}
]}`

func TestK8sCollectorEmitsAndDedupes(t *testing.T) {
	c := app.NewK8sCollector(app.K8sCollectorConfig{Namespace: "prod", Context: "ctx-1", PollInterval: time.Hour})
	call := 0
	c.SetRunner(func(ctx context.Context, args []string) (string, error) {
		call++
		if contains(args, "get") && contains(args, "events") {
			return fakeEventsJSON, nil
		}
		return fakePodsJSON, nil
	})
	var lines []string
	collect := func(line string) { lines = append(lines, line) }
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	_ = c.Run(ctx, collect)

	// 重复事件去重 + pod waiting 产出
	var backoffs, crashloops int
	for _, l := range lines {
		if strings.Contains(l, "reason=BackOff") {
			backoffs++
		}
		if strings.Contains(l, "CrashLoopBackOff") {
			crashloops++
		}
	}
	if backoffs != 1 {
		t.Fatalf("duplicate event not deduped: %d", backoffs)
	}
	if crashloops != 1 {
		t.Fatalf("pod waiting line missing: %d", crashloops)
	}
}

func TestK8sCollectorRunnerErrorIsTolerated(t *testing.T) {
	c := app.NewK8sCollector(app.K8sCollectorConfig{Namespace: "ns", PollInterval: time.Hour})
	c.SetRunner(func(ctx context.Context, args []string) (string, error) {
		return "", context.DeadlineExceeded
	})
	ctx, cancel := context.WithCancel(context.Background())
	go func() { time.Sleep(50 * time.Millisecond); cancel() }()
	done := make(chan struct{})
	go func() { _ = c.Run(ctx, func(string) {}); close(done) }()
	select {
	case <-done:
	case <-time.After(300 * time.Millisecond):
		t.Fatal("collector must tolerate runner errors")
	}
}

func contains(xs []string, want string) bool {
	for _, x := range xs {
		if x == want {
			return true
		}
	}
	return false
}

// TestEnforceLiteRejectsNewNetworkChannels Lite 硬策略覆盖新通道。
func TestEnforceLiteRejectsNewNetworkChannels(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "platform.yaml")
	base := "mode: lite\nstorage:\n  path: data/akira.db\nwatch:\n  paths: [app.log]\n"
	for _, extra := range []string{
		"webhook",
		"k8s",
	} {
		var cfgText string
		if extra == "webhook" {
			cfgText = base + "\nnotifications:\n  enabled: true\n  webhook_url: http://example.invalid/hook\n"
		} else {
			cfgText = "mode: lite\nstorage:\n  path: data/akira.db\nwatch:\n  paths: [app.log]\n  k8s:\n    enabled: true\n"
		}
		if err := os.WriteFile(cfgPath, []byte(cfgText), 0o644); err != nil {
			t.Fatal(err)
		}
		cfg, err := app.LoadConfig(cfgPath)
		if err != nil {
			t.Fatal(err)
		}
		if err := cfg.EnforceLite(); err == nil {
			t.Fatalf("lite must reject %q", extra)
		}
	}
}
