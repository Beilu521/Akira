package app_test

// 任务6:场景化端到端(真实 StartRuntime 入口,固定答案已被数据驱动的 mock 替换)。
// 场景文件在 testdata/platform/;断言事件类型、快照内容、报告引用与"不应出现的根因"。

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"akira-reference/internal/app"
	"akira-reference/internal/evidence"
	"akira-reference/internal/model"
	"akira-reference/internal/storage"
)

// writeScenarioConfig 生成 watch 自定义文件名的 Lite 配置。
func writeScenarioConfig(t *testing.T, root, logName string, fromStart bool) *app.Config {
	t.Helper()
	dir := filepath.Join(root, "configs")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	cfgText := "mode: lite\nstorage:\n  path: data/akira.db\nwatch:\n  paths: [../" + logName + "]\n  from_start: " + boolText(fromStart) + "\n"
	path := filepath.Join(dir, "platform.yaml")
	if err := os.WriteFile(path, []byte(cfgText), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := app.LoadConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

func readScenarioFile(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "testdata", "platform", name))
	if err != nil {
		t.Fatalf("read testdata/platform/%s: %v", name, err)
	}
	return string(b)
}

func latestPayload(t *testing.T, dataDir string) string {
	t.Helper()
	store, err := storage.OpenPlatform(filepath.Join(dataDir, "akira.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	jobs, err := store.RecentJobs(1)
	if err != nil || len(jobs) == 0 {
		t.Fatalf("no jobs: %v", err)
	}
	payload, err := store.LatestReportByIncident(jobs[0].IncidentID)
	if err != nil {
		t.Fatal(err)
	}
	return payload
}

func waitAnySucceeded(t *testing.T, dataDir string, d time.Duration) {
	t.Helper()
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		store, err := storage.OpenPlatform(filepath.Join(dataDir, "akira.db"))
		if err == nil {
			st, err := store.CountIncidentsByStatus()
			_ = store.Close()
			if err == nil && st[model.IncidentSucceeded] >= 1 {
				return
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("no succeeded incident within %s", d)
}

// TestEvidencePipelineScenarios 磁盘/OOM/证书:各自引用真实行,不借用其他场景根因。
func TestEvidencePipelineScenarios(t *testing.T) {
	cases := []struct {
		name, logName, want, notWant string
	}{
		{"oom", "oom-service.log", "OOM", "no space"},
		{"disk", "data-app.log", "no space", "OOM"},
		{"cert", "cert-gw.log", "证书", "OOM"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			if err := os.WriteFile(filepath.Join(root, tc.logName), []byte(readScenarioFile(t, tc.logName)), 0o644); err != nil {
				t.Fatal(err)
			}
			cfg := writeScenarioConfig(t, root, tc.logName, true)
			dataDir := cfg.DataDir()
			rt, err := app.StartRuntime(cfg, app.Credentials{})
			if err != nil {
				t.Fatal(err)
			}
			done := make(chan struct{})
			go func() { _ = rt.Run(context.Background()); close(done) }()

			waitAnySucceeded(t, dataDir, 10*time.Second)
			payload := latestPayload(t, dataDir)
			if !strings.Contains(payload, tc.want) {
				t.Errorf("payload missing %q: %s", tc.want, payload)
			}
			if strings.Contains(payload, tc.notWant) {
				t.Errorf("payload leaked wrong-scenario conclusion %q: %s", tc.notWant, payload)
			}
			// 引用可由快照重新生成:schema2 + 起止行
			if !strings.Contains(payload, `"schema_version":2`) || !strings.Contains(payload, "start_line") {
				t.Errorf("payload not schema2 with refs: %s", payload)
			}
			_ = app.RequestStop(dataDir)
			<-done
		})
	}
}

// TestEvidencePipelineHealthyNoEvents 正常日志:不产生诊断事件。
func TestEvidencePipelineHealthyNoEvents(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "healthy.log"), []byte(readScenarioFile(t, "healthy.log")), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := writeScenarioConfig(t, root, "healthy.log", true)
	dataDir := cfg.DataDir()
	rt, err := app.StartRuntime(cfg, app.Credentials{})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { _ = rt.Run(context.Background()); close(done) }()
	time.Sleep(1500 * time.Millisecond)
	_ = app.RequestStop(dataDir)
	<-done

	store, err := storage.OpenPlatform(filepath.Join(dataDir, "akira.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	st, err := store.CountIncidentsByStatus()
	if err != nil {
		t.Fatal(err)
	}
	total := int64(0)
	for _, n := range st {
		total += n
	}
	if total != 0 {
		t.Fatalf("healthy log must not create incidents: %v", st)
	}
}

// TestEvidencePipelineSnapshotStillReadable 快照绑定贯穿:报告引用可由快照重建(任务5 闭环)。
func TestEvidencePipelineSnapshotStillReadable(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "data-app.log"), []byte(readScenarioFile(t, "data-app.log")), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := writeScenarioConfig(t, root, "data-app.log", true)
	dataDir := cfg.DataDir()
	rt, err := app.StartRuntime(cfg, app.Credentials{})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { _ = rt.Run(context.Background()); close(done) }()
	waitAnySucceeded(t, dataDir, 10*time.Second)
	_ = app.RequestStop(dataDir)
	<-done

	store, err := storage.OpenPlatform(filepath.Join(dataDir, "akira.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	jobs, err := store.RecentJobs(1)
	if err != nil || len(jobs) == 0 {
		t.Fatal("no jobs")
	}
	svc := &app.EvidenceService{Root: filepath.Join(dataDir, "evidence")}
	set, err := svc.Load(jobs[0].SnapshotID)
	if err != nil {
		t.Fatalf("snapshot reload: %v", err)
	}
	ref, err := set.MakeRef(set.Items()[0].EvidenceID, 1, 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := set.Verify(ref); err != nil {
		t.Fatalf("snapshot verify after run: %v", err)
	}
	_ = evidence.MaxSnapshotBytes
}
