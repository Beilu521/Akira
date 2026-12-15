package app_test

// 告警/诊断解耦:notifications.alert_on_detect 开启后,事件持久化成功立即产生
// "已检测"通知(与诊断终态通知同一事件编号关联);默认关闭保持原行为。

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"akira/internal/app"
	"akira/internal/storage"
)

func schedWithAlert(t *testing.T, alertOn bool) (*app.Scheduler, *storage.SQLiteStore) {
	t.Helper()
	store, err := storage.OpenPlatform(filepath.Join(t.TempDir(), "p.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	cfg := testSchedulerConfig(1, 4, 30*time.Second, 30*time.Millisecond)
	cfg.AlertOnDetect = alertOn
	return app.NewScheduler(store, mustEngine(t), cfg), store
}

func pendingCount(store *storage.SQLiteStore) (int, string) {
	list, _ := store.PendingNotifications(50)
	kind := ""
	for _, n := range list {
		if n.JobID == "detection" {
			kind = n.Payload
		}
	}
	return len(list), kind
}

func TestAlertOnDetectCreatesImmediateNotice(t *testing.T) {
	s, store := schedWithAlert(t, true)
	if _, _, err := s.SubmitAlert(diskFullAlert("oom", "pod web-1 OOMKilled"), nil); err != nil {
		t.Fatal(err)
	}
	n, payload := pendingCount(store)
	if n != 1 {
		t.Fatalf("detection notice missing: %d pending", n)
	}
	if !strings.Contains(payload, "OOMKilled") || !strings.Contains(payload, "排队诊断") {
		t.Fatalf("payload wrong: %s", payload)
	}
}

func TestAlertOnDetectDisabledByDefault(t *testing.T) {
	s, store := schedWithAlert(t, false)
	if _, _, err := s.SubmitAlert(diskFullAlert("oom", "pod web-1 OOMKilled"), nil); err != nil {
		t.Fatal(err)
	}
	if n, _ := pendingCount(store); n != 0 {
		t.Fatalf("default off must not create detection notice, got %d", n)
	}
}
