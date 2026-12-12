package main

// 一键启动验收:quickstart 不读外部配置、不依赖外部服务,
// 内置 Lite 配置 + 自带演示日志,事件与报告沿真实 Runtime 产出。

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestQuickstartConfigIsOfflineSelfContained(t *testing.T) {
	work := t.TempDir()
	cfg, logPaths := buildQuickstartConfig(work)

	if cfg.Mode != "lite" {
		t.Fatalf("mode=%q, want lite", cfg.Mode)
	}
	if cfg.LLM.Provider != "mock" || cfg.Executor.Type != "mock" {
		t.Fatalf("not offline: llm=%s executor=%s", cfg.LLM.Provider, cfg.Executor.Type)
	}
	if cfg.Server.Enabled || cfg.Notifications.WebhookURL != "" || cfg.Watch.K8s.Enabled || cfg.LLM.Embedding.Enabled {
		t.Fatalf("lite config has external deps: %+v", cfg)
	}
	if !cfg.Watch.FromStart {
		t.Fatal("quickstart must process demo log from start")
	}
	if len(logPaths) != 3 || len(cfg.Watch.Paths) != 3 {
		t.Fatalf("expected 3 independent demo logs, got paths=%v watch=%v", logPaths, cfg.Watch.Paths)
	}
	for _, p := range logPaths {
		if !filepath.IsAbs(p) || !strings.HasPrefix(p, filepath.Join(work, "logs")+string(filepath.Separator)) {
			t.Fatalf("log path escapes work logs dir: %s", p)
		}
	}
	// 数据目录落在工作目录内,不碰仓库 configs/data
	if !strings.HasPrefix(cfg.DataDir(), work) {
		t.Fatalf("data dir escapes work dir: %s", cfg.DataDir())
	}
}

func TestQuickstartDemoLogTriggersAllScenarios(t *testing.T) {
	work := t.TempDir()
	_, logPaths := buildQuickstartConfig(work)
	if err := ensureQuickstartLog(work, logPaths); err != nil {
		t.Fatal(err)
	}
	// 每个日志文件只含一类故障(快照纯净是正确诊断的前提)
	wantPerFile := map[string]string{
		"app.log":         "no space left on device",
		"oom-service.log": "OOMKilled",
		"cert-gw.log":     "x509",
	}
	all := ""
	for _, p := range logPaths {
		data, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		kw := wantPerFile[filepath.Base(p)]
		if kw == "" || !strings.Contains(string(data), kw) {
			t.Fatalf("log %s missing expected %q: %s", p, kw, data)
		}
		all += string(data)
	}
	for _, kw := range []string{"OOMKilled", "no space left on device", "x509"} {
		if !strings.Contains(all, kw) {
			t.Fatalf("demo logs missing %q", kw)
		}
	}
	// 幂等:再次调用不覆盖用户后续追加的行
	first := logPaths[0]
	data, _ := os.ReadFile(first)
	if err := os.WriteFile(first, append(data, []byte("extra user line\n")...), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := ensureQuickstartLog(work, logPaths); err != nil {
		t.Fatal(err)
	}
	again, _ := os.ReadFile(first)
	if !strings.Contains(string(again), "extra user line") {
		t.Fatal("ensureQuickstartLog overwrote existing log")
	}
}

func TestQuickstartRenderReportReadable(t *testing.T) {
	// 渲染函数对一份 schema2 载荷输出摘要/根因/证据,而不是原始 JSON 噪音
	payload := `{"schema_version":2,"summary":"磁盘写满","root_cause":"写入持续失败","severity":"P2",` +
		`"evidence":[{"id":"ev-00000000000000aa","start_line":2,"end_line":2,"excerpt":"no space left on device"}],"actions":["清理"]}`
	out := formatQuickstartReport(payload)
	for _, kw := range []string{"磁盘写满", "写入持续失败", "no space left on device", "P2"} {
		if !strings.Contains(out, kw) {
			t.Fatalf("render missing %q: %s", kw, out)
		}
	}
}

func TestQuickstartCommandRegistered(t *testing.T) {
	found := false
	for _, c := range rootQuickstartCommandsForTest() {
		if c == "quickstart" {
			found = true
		}
	}
	if !found {
		t.Fatal("quickstart command not registered on root")
	}
}

func TestB11EntrypointMatrixRegistered(t *testing.T) {
	got := map[string]bool{}
	for _, c := range rootQuickstartCommandsForTest() {
		got[c] = true
	}
	// B11 入口矩阵声明的所有命令都必须在根命令上可发现
	for _, name := range []string{
		"quickstart", "start", "stop", "status", "approve", "approvals", "diagnose",
		"watch", "demo", "analyze", "serve", "mcp", "tray", "init", "version",
	} {
		if !got[name] {
			t.Fatalf("documented entrypoint %q not registered", name)
		}
	}
}
