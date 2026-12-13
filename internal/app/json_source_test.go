package app_test

// D01:JSON 结构化日志来源适配 —— 归一化进检测管线,坏行不丢,跨来源同名对象不串案。

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"akira-reference/internal/app"
	"akira-reference/internal/model"
	"akira-reference/internal/storage"
)

func TestD01NormalizeJSONLine(t *testing.T) {
	cases := []struct {
		in, want, notWant string
	}{
		{`{"level":"error","msg":"OOMKilled: container web-1 died","component":"api"}`,
			"JSON level=error component=api msg=OOMKilled", ""},
		{`{"message":"no space left on device","pod":"web-1"}`,
			"JSON pod=web-1 msg=no space left on device", ""},
		{`{"event":"unrelated","data":{"x":1}}`, `{"event":"unrelated"`, ""}, // 无 msg 原样
		{"plain text ERROR line", "plain text ERROR line", ""},               // 纯文本原样
		{`{"broken json`, `{"broken json`, ""},                               // 坏 JSON 原样
	}
	for _, tc := range cases {
		got := app.NormalizeSourceLine(tc.in)
		if tc.want != "" && !strings.Contains(got, tc.want) {
			t.Fatalf("input %s => %q, want contains %q", tc.in, got, tc.want)
		}
		if tc.notWant != "" && strings.Contains(got, tc.notWant) {
			t.Fatalf("input %s must not contain %q", tc.in, tc.notWant)
		}
	}
}

func TestD01JSONSourceEndToEnd(t *testing.T) {
	root := t.TempDir()
	jsonLog := `{"level":"info","msg":"request served ok"}
{"level":"error","msg":"OOMKilled: pod web-7f9d terminated","pod":"web-7f9d"}
{"broken line without json"
`
	if err := os.WriteFile(filepath.Join(root, "app.log"), []byte(jsonLog), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := writePlatformConfig(t, root, true)
	dataDir := cfg.DataDir()
	rt, err := app.StartRuntime(cfg, app.Credentials{})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { _ = rt.Run(context.Background()); close(done) }()

	deadline := time.Now().Add(10 * time.Second)
	var status string
	for time.Now().Before(deadline) {
		snap, err := app.LoadStatus(dataDir, 10)
		if err == nil && snap.Incidents[model.IncidentSucceeded]+snap.Incidents[model.IncidentNeedsReview] > 0 {
			store, e := storage.OpenPlatform(filepath.Join(dataDir, "akira.db"))
			if e == nil {
				inc, e2 := store.GetIncident(listFirstID(t, store))
				_ = store.Close()
				if e2 == nil {
					status = inc.Status
					break
				}
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	_ = app.RequestStop(dataDir)
	<-done
	if status == "" {
		t.Fatal("JSON OOM line must produce an incident")
	}
}

// listFirstID 返回最近事件 ID(测试辅助)。
func listFirstID(t *testing.T, store *storage.SQLiteStore) string {
	t.Helper()
	jobs, err := store.RecentJobs(1)
	if err != nil || len(jobs) == 0 {
		t.Fatalf("no jobs: %v", err)
	}
	return jobs[0].IncidentID
}

func TestD01SameObjectAcrossSourcesDoNotCross(t *testing.T) {
	dir := t.TempDir()
	line := `{"level":"error","msg":"OOMKilled: pod web-1","pod":"web-1"}`
	for _, name := range []string{"a.log", "b.log"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(line+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	store, err := storage.OpenPlatform(filepath.Join(dir, "p.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	s := app.NewScheduler(store, mustEngine(t), testSchedulerConfig(1, 4, 30*time.Second, time.Second))
	for _, name := range []string{"a.log", "b.log"} {
		a := diskFullAlert("oom", app.NormalizeSourceLine(line))
		a.File = filepath.Join(dir, name)
		if _, _, err := s.SubmitAlert(a, nil); err != nil {
			t.Fatal(err)
		}
	}
	jobs, _ := store.RecentJobs(10)
	if len(jobs) != 2 || jobs[0].SnapshotID == jobs[1].SnapshotID {
		t.Fatalf("same pod name in different JSON sources must stay isolated: %+v", jobs)
	}
}
