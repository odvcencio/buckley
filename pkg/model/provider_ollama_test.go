package model

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func TestOllamaProvider_DiscoversContextLengthAndCachesTagsAndShow(t *testing.T) {
	var tagsCalls atomic.Int32
	var showCalls atomic.Int32

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/tags":
			tagsCalls.Add(1)
			_, _ = io.WriteString(w, `{"models":[{"name":"llama3.3:70b"},{"name":"qwen3:8b"},{"name":"legacy:latest"}]}`)
		case "/api/show":
			showCalls.Add(1)
			var req struct {
				Name  string `json:"name"`
				Model string `json:"model"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			name := req.Name
			if name == "" {
				name = req.Model
			}
			switch name {
			case "llama3.3:70b":
				_, _ = io.WriteString(w, `{"model_info":{"general.architecture":"llama","llama.context_length":131072},"capabilities":["completion","tools","vision"]}`)
			case "qwen3:8b":
				_, _ = io.WriteString(w, `{"parameters":"temperature 0.6\nnum_ctx 40960\n","model_info":{"general.architecture":"qwen3","qwen3.context_length":32768}}`)
			default:
				http.Error(w, `{"error":"not found"}`, http.StatusNotFound)
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	provider := NewOllamaProvider(server.URL, false)
	provider.httpClient = server.Client()
	provider.nowFunc = func() time.Time { return now }

	catalog, err := provider.FetchCatalog()
	if err != nil {
		t.Fatalf("FetchCatalog() error = %v", err)
	}
	if len(catalog.Data) != 3 {
		t.Fatalf("catalog len = %d, want 3", len(catalog.Data))
	}

	byID := map[string]ModelInfo{}
	for _, m := range catalog.Data {
		byID[m.ID] = m
	}
	if got := byID["ollama/llama3.3:70b"].ContextLength; got != 131072 {
		t.Fatalf("llama3.3 context length = %d, want 131072", got)
	}
	if got := byID["ollama/llama3.3:70b"].Architecture.Modality; got != "text+image" {
		t.Fatalf("llama3.3 modality = %q, want text+image", got)
	}
	if got := byID["ollama/qwen3:8b"].ContextLength; got != 40960 {
		t.Fatalf("qwen3 context length = %d, want 40960 (num_ctx override)", got)
	}
	if got := byID["ollama/legacy:latest"].ContextLength; got != ollamaDefaultContextLen {
		t.Fatalf("legacy fallback context length = %d, want %d", got, ollamaDefaultContextLen)
	}
	if tagsCalls.Load() != 1 || showCalls.Load() != 3 {
		t.Fatalf("initial calls tags=%d show=%d, want 1/3", tagsCalls.Load(), showCalls.Load())
	}

	// Second call within tags TTL hits cache without network calls.
	info, err := provider.GetModelInfo("ollama/llama3.3:70b")
	if err != nil || info.ContextLength != 131072 {
		t.Fatalf("GetModelInfo() = %+v, %v; want context 131072", info, err)
	}
	if tagsCalls.Load() != 1 || showCalls.Load() != 3 {
		t.Fatalf("cached calls tags=%d show=%d, want 1/3", tagsCalls.Load(), showCalls.Load())
	}

	// Expire tags cache while keeping show cache warm: /api/tags re-queries,
	// /api/show only re-queries the previously failed model.
	now = now.Add(ollamaTagsCacheTTL + time.Second)
	if _, err := provider.FetchCatalog(); err != nil {
		t.Fatalf("FetchCatalog() after tags TTL error = %v", err)
	}
	if tagsCalls.Load() != 2 {
		t.Fatalf("tags calls after expiry = %d, want 2", tagsCalls.Load())
	}
	if showCalls.Load() != 4 {
		t.Fatalf("show calls after tags expiry = %d, want 4 (2 cached + 1 uncached failure retry)", showCalls.Load())
	}

	// RefreshCatalog invalidates both caches.
	if _, err := provider.RefreshCatalog(); err != nil {
		t.Fatalf("RefreshCatalog() error = %v", err)
	}
	if tagsCalls.Load() != 3 || showCalls.Load() != 7 {
		t.Fatalf("calls after RefreshCatalog tags=%d show=%d, want 3/7", tagsCalls.Load(), showCalls.Load())
	}
}

func TestOllamaProvider_ChatCompletionRetriesTransientErrorViaTransport(t *testing.T) {
	var attempts atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/chat" {
			http.NotFound(w, r)
			return
		}
		if attempts.Add(1) == 1 {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = io.WriteString(w, `{"error":{"message":"model loading"}}`)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"model":"qwen3:8b","message":{"role":"assistant","content":"ready"},"done":true,"done_reason":"stop","prompt_eval_count":10,"eval_count":5}`)
	}))
	defer server.Close()

	provider := NewOllamaProvider(server.URL, false)
	provider.httpClient = server.Client()
	provider.transport.SetRetryConfig(RetryConfig{
		MaxRetries:          2,
		MaxRateLimitRetries: 2,
		InitialInterval:     time.Millisecond,
		MaxInterval:         2 * time.Millisecond,
		Multiplier:          2,
	})

	resp, err := provider.ChatCompletion(context.Background(), ChatRequest{
		Model:    "qwen3:8b",
		Messages: []Message{{Role: "user", Content: "ping"}},
	})
	if err != nil {
		t.Fatalf("ChatCompletion() error = %v", err)
	}
	if attempts.Load() != 2 {
		t.Fatalf("attempts = %d, want 2", attempts.Load())
	}
	if len(resp.Choices) != 1 || resp.Choices[0].Message.Content != "ready" {
		t.Fatalf("unexpected response: %+v", resp)
	}
}

func TestOllamaProvider_ChatCompletionStreamRetriesTransientAndStreamsChunks(t *testing.T) {
	var attempts atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if attempts.Add(1) == 1 {
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = io.WriteString(w, `{"error":{"message":"busy"}}`)
			return
		}
		w.Header().Set("Content-Type", "application/x-ndjson")
		_, _ = io.WriteString(w, "{\"model\":\"qwen3:8b\",\"message\":{\"role\":\"assistant\",\"content\":\"hello \"},\"done\":false}\n")
		_, _ = io.WriteString(w, "{\"model\":\"qwen3:8b\",\"message\":{\"role\":\"assistant\",\"content\":\"world\"},\"done\":true,\"done_reason\":\"stop\",\"prompt_eval_count\":7,\"eval_count\":3}\n")
	}))
	defer server.Close()

	provider := NewOllamaProvider(server.URL, false)
	provider.httpClient = server.Client()
	provider.transport.SetRetryConfig(RetryConfig{
		MaxRetries:          2,
		MaxRateLimitRetries: 2,
		InitialInterval:     time.Millisecond,
		MaxInterval:         2 * time.Millisecond,
		Multiplier:          2,
	})

	chunks, errs := provider.ChatCompletionStream(context.Background(), ChatRequest{
		Model:    "qwen3:8b",
		Messages: []Message{{Role: "user", Content: "hi"}},
	})

	var content string
	var sawUsage bool
	for chunk := range chunks {
		if len(chunk.Choices) > 0 {
			content += chunk.Choices[0].Delta.Content
		}
		if chunk.Usage != nil && chunk.Usage.TotalTokens == 10 {
			sawUsage = true
		}
	}
	if err := <-errs; err != nil {
		t.Fatalf("stream error = %v", err)
	}
	if attempts.Load() != 2 || content != "hello world" || !sawUsage {
		t.Fatalf("attempts=%d content=%q sawUsage=%v", attempts.Load(), content, sawUsage)
	}
}

func TestOllamaProvider_SurfacesStructuredAPIError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"error":{"message":"invalid model name"}}`)
	}))
	defer server.Close()

	provider := NewOllamaProvider(server.URL, false)
	provider.httpClient = server.Client()

	_, err := provider.ChatCompletion(context.Background(), ChatRequest{
		Model:    "bad",
		Messages: []Message{{Role: "user", Content: "hi"}},
	})
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusBadRequest {
		t.Fatalf("error = %v (%T), want *APIError with 400", err, err)
	}
}
