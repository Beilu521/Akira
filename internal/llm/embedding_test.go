package llm

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// 客户端必须带 Bearer 头、请求体含 model/input、URL 去掉 trailing slash,
// 并按回包 index 对齐向量(这里故意倒序回包)。
func TestEmbeddingClientSuccess(t *testing.T) {
	var gotAuth, gotPath string
	var gotBody embeddingRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		gotPath = r.URL.Path
		if err := json.NewDecoder(r.Body).Decode(&gotBody); err != nil {
			t.Errorf("decode request body: %v", err)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": []map[string]any{
				{"index": 1, "embedding": []float64{0.3, 0.4, 0.5}},
				{"index": 0, "embedding": []float64{0.1, 0.2, 0.3}},
			},
			"usage": map[string]int{"total_tokens": 9},
		})
	}))
	defer srv.Close()

	c := NewEmbeddingClient(EmbeddingConfig{BaseURL: srv.URL + "/", APIKey: "test-key", Model: "test-embedding"})
	c.Backoff = time.Millisecond
	vecs, err := c.Embed(context.Background(), []string{"alpha", "beta"})
	if err != nil {
		t.Fatalf("Embed failed: %v", err)
	}
	if gotAuth != "Bearer test-key" {
		t.Errorf("Authorization = %q, want Bearer test-key", gotAuth)
	}
	if gotPath != "/embeddings" {
		t.Errorf("path = %q, want /embeddings (trailing slash must be trimmed)", gotPath)
	}
	if gotBody.Model != "test-embedding" || len(gotBody.Input) != 2 ||
		gotBody.Input[0] != "alpha" || gotBody.Input[1] != "beta" {
		t.Errorf("request body = %+v", gotBody)
	}
	if len(vecs) != 2 || len(vecs[0]) != 3 || vecs[0][0] != 0.1 || vecs[1][0] != 0.3 {
		t.Errorf("vectors not aligned by index: %+v", vecs)
	}
	if v, err := c.Embed(context.Background(), nil); err != nil || v != nil {
		t.Errorf("empty input should return (nil, nil), got (%v, %v)", v, err)
	}
}

// 500 后 200:按指数退避重试成功。
func TestEmbeddingClientRetryOn5xx(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls++
		w.Header().Set("Content-Type", "application/json")
		if calls == 1 {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte("boom"))
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": []map[string]any{{"index": 0, "embedding": []float64{1, 2}}},
		})
	}))
	defer srv.Close()

	c := NewEmbeddingClient(EmbeddingConfig{BaseURL: srv.URL, APIKey: "k", Model: "m"})
	c.Backoff = time.Millisecond
	vecs, err := c.Embed(context.Background(), []string{"x"})
	if err != nil {
		t.Fatalf("retry should recover from 500: %v", err)
	}
	if calls != 2 {
		t.Errorf("calls = %d, want 2", calls)
	}
	if len(vecs) != 1 || len(vecs[0]) != 2 || vecs[0][0] != 1 {
		t.Errorf("vectors = %+v", vecs)
	}
}

// 回包条数与输入不符必须报错;该错误不是 APIError,按 DiagnosisClient 风格会重试到上限(3 次)。
func TestEmbeddingClientCountMismatch(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls++
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": []map[string]any{{"index": 0, "embedding": []float64{1, 2}}}, // 输入两条,只回一条
		})
	}))
	defer srv.Close()

	c := NewEmbeddingClient(EmbeddingConfig{BaseURL: srv.URL, APIKey: "k", Model: "m"})
	c.Backoff = time.Millisecond
	_, err := c.Embed(context.Background(), []string{"a", "b"})
	if err == nil {
		t.Fatal("count mismatch should fail")
	}
	if calls != 3 {
		t.Errorf("calls = %d, want 3 (retries exhausted)", calls)
	}
}

// 401 不可重试:一次即失败,错误是带状态码的 *APIError。
func TestEmbeddingClient401NoRetry(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls++
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte("bad key"))
	}))
	defer srv.Close()

	c := NewEmbeddingClient(EmbeddingConfig{BaseURL: srv.URL, APIKey: "wrong", Model: "m"})
	c.Backoff = time.Millisecond
	_, err := c.Embed(context.Background(), []string{"x"})
	if err == nil {
		t.Fatal("401 should fail")
	}
	if calls != 1 {
		t.Errorf("calls = %d, want 1 (401 must not retry)", calls)
	}
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusUnauthorized {
		t.Errorf("err = %v, want *APIError with status 401", err)
	}
}
