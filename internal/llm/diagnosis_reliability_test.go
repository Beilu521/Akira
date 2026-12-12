package llm

// C05:模型调用可靠性 —— 逻辑调用与 HTTP 请求分别统计,限流重试,响应大小与错误分类。

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestC05RateLimitRetriedCountedSeparately(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if hits.Add(1) == 1 {
			w.WriteHeader(429)
			return
		}
		fmt.Fprint(w, `{"choices":[{"message":{"content":"ok"}}]}`)
	}))
	defer srv.Close()
	c := NewDiagnosisClient(DiagnosisConfig{BaseURL: srv.URL, APIKey: "k", Model: "m", PromptVersion: "v1"})
	c.Backoff = time.Millisecond
	// 一次逻辑 Chat,内部因 429 重试 → 2 次 HTTP
	reply, err := c.Chat(context.Background(), []Message{{Role: "user", Content: "hi"}}, nil)
	if err != nil || reply.Content != "ok" {
		t.Fatalf("chat: %+v err=%v", reply, err)
	}
	if got := c.HTTPRequests(); got != 2 {
		t.Fatalf("HTTP requests = %d, want 2 (逻辑 1 / HTTP 2)", got)
	}
}

func TestC05PermanentErrorNoRetry(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(401)
	}))
	defer srv.Close()
	c := NewDiagnosisClient(DiagnosisConfig{BaseURL: srv.URL, APIKey: "k"})
	c.Backoff = time.Millisecond
	_, err := c.Chat(context.Background(), []Message{{Role: "user", Content: "hi"}}, nil)
	var apiErr *APIError
	if err == nil || !asAPIError(err, &apiErr) || apiErr.StatusCode != 401 {
		t.Fatalf("want permanent APIError 401, got %v", err)
	}
	if got := c.HTTPRequests(); got != 1 {
		t.Fatalf("4xx must not retry, HTTP=%d", got)
	}
}

func TestC05ResponseSizeLimit(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, strings.Repeat("x", MaxDiagResponseBytes+10))
	}))
	defer srv.Close()
	c := NewDiagnosisClient(DiagnosisConfig{BaseURL: srv.URL, APIKey: "k"})
	c.Backoff = time.Millisecond
	_, err := c.Chat(context.Background(), []Message{{Role: "user", Content: "hi"}}, nil)
	if err == nil || !strings.Contains(err.Error(), "too large") {
		t.Fatalf("oversized response must be rejected clearly, got %v", err)
	}
	if got := c.HTTPRequests(); got != 1 {
		t.Fatalf("oversized body must not retry, HTTP=%d", got)
	}
}

func TestC05TimeoutAndCancelled(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(200 * time.Millisecond)
		fmt.Fprint(w, `{"choices":[]}`)
	}))
	defer srv.Close()
	c := NewDiagnosisClient(DiagnosisConfig{BaseURL: srv.URL, APIKey: "k"})
	c.Backoff = time.Millisecond
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	_, err := c.Chat(ctx, []Message{{Role: "user", Content: "hi"}}, nil)
	if err == nil {
		t.Fatal("timeout must fail")
	}
	if got := c.HTTPRequests(); got < 1 {
		t.Fatalf("expected at least one HTTP attempt, got %d", got)
	}
}

// asAPIError 避免测试文件重复 errors.As 的导入风格。
func asAPIError(err error, target **APIError) bool {
	for err != nil {
		if e, ok := err.(*APIError); ok {
			*target = e
			return true
		}
		u, ok := err.(interface{ Unwrap() error })
		if !ok {
			return false
		}
		err = u.Unwrap()
	}
	return false
}
