package app_test

// B10:K8s 采集来源归属、部分错误与只读权限声明。真实集群未验收(无环境)。

import (
	"context"
	"strings"
	"testing"
	"time"

	"akira-reference/internal/app"
)

const onePodCrash = `{"items":[{"metadata":{"name":"web-1"},"status":{"phase":"Running",` +
	`"containerStatuses":[{"ready":false,"state":{"waiting":{"reason":"CrashLoopBackOff"}}}]}}]}`

func TestB10SourceIdentityInEmittedLines(t *testing.T) {
	for _, ns := range []string{"prod", "staging"} {
		c := app.NewK8sCollector(app.K8sCollectorConfig{Namespace: ns, PollInterval: time.Hour})
		c.SetRunner(func(ctx context.Context, args []string) (string, error) {
			if strings.Contains(strings.Join(args, " "), "events") {
				return `{"items":[]}`, nil
			}
			return onePodCrash, nil
		})
		var lines []string
		ctx, cancel := context.WithTimeout(context.Background(), 120*time.Millisecond)
		_ = c.Run(ctx, func(l string) { lines = append(lines, l) })
		cancel()
		if len(lines) == 0 || !strings.Contains(lines[0], "source=k8s://"+ns) {
			t.Fatalf("namespace %s line missing source identity: %v", ns, lines)
		}
	}
}

func TestB10PartialErrorStillEmitsOtherResource(t *testing.T) {
	c := app.NewK8sCollector(app.K8sCollectorConfig{Namespace: "ns", PollInterval: time.Hour})
	c.SetRunner(func(ctx context.Context, args []string) (string, error) {
		if strings.Contains(strings.Join(args, " "), "events") {
			return "", context.DeadlineExceeded // 权限/超时:events 失败
		}
		return onePodCrash, nil // pods 仍成功
	})
	var lines []string
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Millisecond)
	_ = c.Run(ctx, func(l string) { lines = append(lines, l) })
	cancel()
	if len(lines) == 0 || !strings.Contains(strings.Join(lines, "\n"), "CrashLoopBackOff") {
		t.Fatalf("pods must still emit when events fails: %v", lines)
	}
}

func TestB10DeclaresReadOnlyPermissions(t *testing.T) {
	c := app.NewK8sCollector(app.K8sCollectorConfig{Namespace: "ns"})
	res := c.Resources()
	for _, kw := range []string{"get events", "get pods", "只读", "读权限"} {
		if !strings.Contains(res, kw) {
			t.Fatalf("resources missing %q: %s", kw, res)
		}
	}
}
