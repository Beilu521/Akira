package app

// B06:通知可靠性 —— 暂时错误退避重试、永久错误终态、稳定幂等键、重启后待发一致。

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"akira-reference/internal/storage"
)

func newNotifyStore(t *testing.T) *storage.SQLiteStore {
	t.Helper()
	store, err := storage.OpenPlatform(filepath.Join(t.TempDir(), "p.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	return store
}

func TestB06CreateNotificationIdempotent(t *testing.T) {
	store := newNotifyStore(t)
	id1, err := store.CreateNotification("inc", "job", "webhook", "payload")
	if err != nil {
		t.Fatal(err)
	}
	id2, err := store.CreateNotification("inc", "job", "webhook", "payload")
	if err != nil {
		t.Fatal(err)
	}
	if id1 != id2 {
		t.Fatalf("same key created duplicate notification: %d vs %d", id1, id2)
	}
	pending, _ := store.PendingNotifications(10)
	if len(pending) != 1 {
		t.Fatalf("pending=%d, want 1", len(pending))
	}
}

func TestB06RetryOnServerError(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if hits.Add(1) == 1 {
			w.WriteHeader(503)
			return
		}
		w.WriteHeader(200)
	}))
	defer srv.Close()
	store := newNotifyStore(t)
	n := NewNotifier(store, NotifierConfig{WebhookURL: srv.URL, Backoff: time.Millisecond, MaxAttempts: 3})
	id, _ := store.CreateNotification("inc", "job", "webhook", "payload")

	notice := pendingByID(t, store, id)
	n.deliver(context.Background(), notice) // 503 → 重试写回 pending+退避
	notice = pendingByID(t, store, id)
	if notice.Attempts != 1 || notice.Status != storage.NotifyPending {
		t.Fatalf("after 503: %+v", notice)
	}
	// 退避到点后再次投递 → 成功
	time.Sleep(5 * time.Millisecond)
	notice = pendingByID(t, store, id)
	n.deliver(context.Background(), notice)
	all, _ := store.RecentNotifications(10)
	if len(all) != 1 || all[0].Status != storage.NotifySent {
		t.Fatalf("after retry: %+v", all)
	}
}

func TestB06PermanentErrorIsTerminal(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(400) }))
	defer srv.Close()
	store := newNotifyStore(t)
	n := NewNotifier(store, NotifierConfig{WebhookURL: srv.URL, MaxAttempts: 3})
	id, _ := store.CreateNotification("inc", "job", "webhook", "payload")
	n.deliver(context.Background(), pendingByID(t, store, id))
	all, _ := store.RecentNotifications(10)
	if len(all) != 1 || all[0].Status != storage.NotifyFailed {
		t.Fatalf("4xx must be terminal: %+v", all)
	}
}

func TestB06MaxAttemptsReached(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(500) }))
	defer srv.Close()
	store := newNotifyStore(t)
	n := NewNotifier(store, NotifierConfig{WebhookURL: srv.URL, Backoff: time.Millisecond, MaxAttempts: 2})
	id, _ := store.CreateNotification("inc", "job", "webhook", "payload")
	for i := 0; i < 2; i++ {
		notice := pendingByID(t, store, id)
		if notice == nil {
			break
		}
		n.deliver(context.Background(), notice)
	}
	all, _ := store.RecentNotifications(10)
	if len(all) != 1 || all[0].Status != storage.NotifyFailed || all[0].Attempts < 2 {
		t.Fatalf("must end failed after max attempts: %+v", all[0])
	}
}

func pendingByID(t *testing.T, store *storage.SQLiteStore, id int64) *storage.Notification {
	t.Helper()
	all, err := store.RecentNotifications(10)
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range all {
		if n.ID == id && n.Status == storage.NotifyPending {
			return n
		}
	}
	return nil
}
