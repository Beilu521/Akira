package httpapi

// D03:分级访问控制 —— viewer 仅查询、operator 可写、无令牌 401;两传输层一致。

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"akira-reference/internal/app"
)

func roleFixture(t *testing.T) (stdlib, ginH http.Handler) {
	t.Helper()
	f := newFixture(t)
	stdMux := http.NewServeMux()
	app.NewDashboard(f.svc).SetAuth("op-token", "view-token").Register(stdMux)
	ginRoles := NewWithRoles(f.svc, "op-token", "view-token")
	return stdMux, ginRoles
}

func reqWith(method, url, token string) *http.Request {
	r := httptest.NewRequest(method, url, nil)
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	return r
}

func TestD03RoleMatrix(t *testing.T) {
	std, ginH := roleFixture(t)
	for name, h := range map[string]http.Handler{"stdlib": std, "gin": ginH} {
		t.Run(name, func(t *testing.T) {
			cases := []struct {
				method, url, token string
				want               int
			}{
				{"GET", "/api/incidents", "", 401},           // 无令牌
				{"GET", "/api/incidents", "view-token", 200}, // viewer 可查询
				{"GET", "/api/incidents", "op-token", 200},   // operator 可查询
				{"GET", "/api/incidents", "wrong", 401},
				{"POST", "/api/approve", "view-token", 403}, // viewer 不可写
				{"POST", "/api/approve", "", 401},
			}
			for _, tc := range cases {
				w := httptest.NewRecorder()
				h.ServeHTTP(w, reqWith(tc.method, tc.url, tc.token))
				if w.Code != tc.want {
					t.Fatalf("%s %s token=%q => %d, want %d", tc.method, tc.url, tc.token, w.Code, tc.want)
				}
			}
			// operator 写操作:走完整审批(200/400/409 由业务决定,这里只要不是 401/403)
			w := httptest.NewRecorder()
			r := httptest.NewRequest("POST", "/api/approve", strings.NewReader(`{"incident_id":"inc-hx-1","action_index":0,"approver":"a"}`))
			r.Header.Set("Authorization", "Bearer op-token")
			r.Header.Set("Content-Type", "application/json")
			h.ServeHTTP(w, r)
			if w.Code == 401 || w.Code == 403 {
				t.Fatalf("operator must pass auth: %d", w.Code)
			}
		})
	}
}

func TestD03NoAuthConfigStillOpen(t *testing.T) {
	f := newFixture(t)
	w := httptest.NewRecorder()
	f.std.ServeHTTP(w, httptest.NewRequest("GET", "/api/incidents", nil))
	if w.Code != 200 {
		t.Fatalf("no auth configured must stay open for loopback: %d", w.Code)
	}
}

func TestHealthEndpointBothTransports(t *testing.T) {
	// B07 迭代:/api/health 免认证暴露 alive 与 db_ready 分离字段
	f := newFixture(t)
	ginHealth := NewWithRoles(f.svc, "op", "view")
	for name, h := range map[string]http.Handler{"gin": ginHealth, "stdlib": f.std} {
		t.Run(name, func(t *testing.T) {
			w := httptest.NewRecorder()
			h.ServeHTTP(w, httptest.NewRequest("GET", "/api/health", nil)) // 无令牌也可探活
			if w.Code != 200 {
				t.Fatalf("health = %d", w.Code)
			}
			body := w.Body.String()
			if !strings.Contains(body, `"alive":true`) || !strings.Contains(body, `"db_ready"`) {
				t.Fatalf("health body wrong: %s", body)
			}
		})
	}
}
