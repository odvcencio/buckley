package model

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestProviderTransportStreamRetriesBeforeFirstEvent(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			io.WriteString(w, "data: ")
			return
		}
		io.WriteString(w, "data: [DONE]\n\n")
	}))
	defer server.Close()

	transport := NewProviderTransport(ProviderTransportOptions{RateLimit: 1000, BurstSize: 2})
	cfg := DefaultRetryConfig()
	cfg.MaxRetries = 1
	cfg.InitialInterval = 0
	cfg.MaxInterval = 0
	transport.SetRetryConfig(cfg)
	if err := transport.Stream(context.Background(), server.Client(), http.MethodPost, server.URL, map[string]bool{"stream": true}, nil, make(chan StreamChunk, 1)); err != nil {
		t.Fatalf("Stream: %v", err)
	}
	if got := calls.Load(); got != 2 {
		t.Fatalf("request count = %d, want 2", got)
	}
}

func TestProviderTransportStreamDoesNotRetryAfterFirstEvent(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		io.WriteString(w, "data: {}\n\n")
	}))
	defer server.Close()

	transport := NewProviderTransport(ProviderTransportOptions{RateLimit: 1000, BurstSize: 2})
	cfg := DefaultRetryConfig()
	cfg.MaxRetries = 2
	cfg.InitialInterval = 0
	cfg.MaxInterval = 0
	transport.SetRetryConfig(cfg)
	chunks := make(chan StreamChunk, 2)
	err := transport.Stream(context.Background(), server.Client(), http.MethodPost, server.URL, map[string]bool{"stream": true}, nil, chunks)
	if err == nil || !strings.Contains(err.Error(), "unexpected EOF") {
		t.Fatalf("Stream error = %v, want unexpected EOF", err)
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("request count = %d, want 1", got)
	}
	if len(chunks) != 1 {
		t.Fatalf("delivered chunks = %d, want 1", len(chunks))
	}
}

func TestProviderTransportStreamDoStreamPreResponseRetry(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		io.WriteString(w, "data: [DONE]\n\n")
	}))
	defer server.Close()
	transport := NewProviderTransport(ProviderTransportOptions{RateLimit: 1000, BurstSize: 2})
	cfg := DefaultRetryConfig()
	cfg.MaxRetries = 1
	cfg.InitialInterval = 0
	cfg.MaxInterval = 0
	transport.SetRetryConfig(cfg)
	body, err := transport.DoStream(context.Background(), server.Client(), http.MethodPost, server.URL, map[string]bool{"stream": true}, nil)
	if err != nil {
		t.Fatalf("DoStream: %v", err)
	}
	body.Close()
	if got := calls.Load(); got != 2 {
		t.Fatalf("request count = %d, want 2", got)
	}
}
