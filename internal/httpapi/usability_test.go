package httpapi

// C08:筛选、稳定排序与脱敏导出 —— 两传输层合同一致。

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

func usabilityFixture(t *testing.T) (*app.PlatformService, http.Handler, http.Handler) {
	t.Helper()
	store, err := storage.OpenPlatform(filepath.Join(t.TempDir(), "p.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	now := time.Now()
	for i, tc := range []struct {
		id, rule, severity string
	}{
		{"inc-1", "disk_full", "P2"},
		{"inc-2", "oom", "P1"},
		{"inc-3", "cert", "P1"},
	} {
		inc := &model.Incident{ID: tc.id, SchemaVersion: 1, SourceID: "src", RuleID: tc.rule,
			Fingerprint: "fp" + tc.id, Severity: tc.severity, Title: "title-" + tc.id, Count: 1,
			Status: model.IncidentQueued, Version: 1, LastSeenMS: model.UnixMS(now.Add(time.Duration(i) * time.Second))}
		if _, err := store.SubmitIncident(inc, "job-"+tc.id, 0, now); err != nil {
			t.Fatal(err)
		}
	}
	svc := app.NewPlatformService(store)
	mux := http.NewServeMux()
	app.NewDashboard(svc).Register(mux)
	return svc, mux, New(svc, "")
}

func TestC08FilteringBothTransports(t *testing.T) {
	_, std, ginH := usabilityFixture(t)
	for name, h := range map[string]http.Handler{"stdlib": std, "gin": ginH} {
		t.Run(name, func(t *testing.T) {
			for _, tc := range []struct {
				query, wantID string
				wantCount     int
			}{
				{"rule_id=oom", "inc-2", 1},
				{"severity=P1", "", 2},
				{"status=queued", "", 3},
			} {
				w := httptest.NewRecorder()
				h.ServeHTTP(w, httptest.NewRequest("GET", "/api/incidents?"+tc.query, nil))
				if w.Code != 200 {
					t.Fatalf("%s => %d", tc.query, w.Code)
				}
				var body struct {
					Incidents []struct {
						ID string `json:"id"`
					} `json:"incidents"`
				}
				_ = json.Unmarshal(w.Body.Bytes(), &body)
				if len(body.Incidents) != tc.wantCount {
					t.Fatalf("%s count=%d want %d: %s", tc.query, len(body.Incidents), tc.wantCount, w.Body.String())
				}
				if tc.wantID != "" && body.Incidents[0].ID != tc.wantID {
					t.Fatalf("%s wrong id=%s want %s", tc.query, body.Incidents[0].ID, tc.wantID)
				}
			}
		})
	}
}

func TestC08ExportIsAttachedAndSanitized(t *testing.T) {
	_, std, ginH := usabilityFixture(t)
	for name, h := range map[string]http.Handler{"stdlib": std, "gin": ginH} {
		t.Run(name, func(t *testing.T) {
			w := httptest.NewRecorder()
			h.ServeHTTP(w, httptest.NewRequest("GET", "/api/export?rule_id=disk_full", nil))
			if w.Code != 200 {
				t.Fatalf("export = %d", w.Code)
			}
			if !strings.Contains(w.Header().Get("Content-Disposition"), "attachment") {
				t.Fatalf("missing download header: %v", w.Header())
			}
			body := w.Body.String()
			if !strings.Contains(body, "inc-1") || strings.Contains(body, "inc-2") {
				t.Fatalf("export filter wrong: %s", body)
			}
			for _, leaked := range []string{`"ID"`, `"SourceID"`, `LastSeenMS`} {
				if strings.Contains(body, leaked) {
					t.Fatalf("export leaked Go field name %s: %s", leaked, body)
				}
			}
		})
	}
}
