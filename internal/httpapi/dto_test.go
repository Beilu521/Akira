package httpapi

// A05:HTTP 边界 DTO 契约 —— 空集合非 null、两个传输层一致。

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"akira-reference/internal/app"
	"akira-reference/internal/storage"
)

func TestEmptyCollectionsAreArrays(t *testing.T) {
	store, err := storage.OpenPlatform(filepath.Join(t.TempDir(), "p.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	svc := app.NewPlatformService(store)

	mux := http.NewServeMux()
	app.NewDashboard(svc).Register(mux)
	for name, h := range map[string]http.Handler{"stdlib": mux, "gin": New(svc, "")} {
		t.Run(name, func(t *testing.T) {
			for _, path := range []string{"/api/incidents", "/api/jobs", "/api/notifications", "/api/approvals"} {
				req := httptest.NewRequest("GET", path, nil)
				w := httptest.NewRecorder()
				h.ServeHTTP(w, req)
				body := w.Body.String()
				var obj map[string]json.RawMessage
				if err := json.Unmarshal([]byte(body), &obj); err != nil {
					t.Fatalf("%s: %v", path, err)
				}
				for key, raw := range obj {
					if key == "counts" {
						continue
					}
					if strings.TrimSpace(string(raw)) == "null" {
						t.Fatalf("%s.%s must be [] not null: %s", path, key, body)
					}
				}
			}
		})
	}
}
