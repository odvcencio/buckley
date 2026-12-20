package model

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestStreamHeaderTimeout_RetriesAndSucceeds(t *testing.T) {
	orig := streamResponseHeaderTimeout
	streamResponseHeaderTimeout = 60 * time.Millisecond
	t.Cleanup(func() { streamResponseHeaderTimeout = orig })

	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		if n == 1 {
			// Hang before writing response headers until client cancels.
			select {
			case <-r.Context().Done():
			case <-time.After(2 * time.Second):
			}
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "data: ok\n\n")
	}))
	defer srv.Close()

	tr := NewProviderTransport(ProviderTransportOptions{
		RateLimit: 1000,
		BurstSize: 1000,
		RetryConfig: &RetryConfig{
			MaxRetries:      2,
			InitialInterval: 5 * time.Millisecond,
			MaxInterval:     20 * time.Millisecond,
		},
	})
	body, err := tr.DoStream(context.Background(), srv.Client(), http.MethodPost, srv.URL, map[string]any{}, nil)
	if err != nil {
		t.Fatalf("DoStream failed: %v", err)
	}
	defer body.Close()
	data, err := io.ReadAll(body)
	if err != nil {
		t.Fatalf("ReadAll: %v", err)
	}
	if calls.Load() != 2 {
		t.Fatalf("expected 2 attempts (1 header timeout + 1 success), got %d", calls.Load())
	}
	if !strings.Contains(string(data), "data: ok") {
		t.Fatalf("unexpected stream data: %q", string(data))
	}
}

func TestStreamHeaderTimeout_CallerCancelDoesNotRetry(t *testing.T) {
	orig := streamResponseHeaderTimeout
	streamResponseHeaderTimeout = 500 * time.Millisecond
	t.Cleanup(func() { streamResponseHeaderTimeout = orig })

	var calls atomic.Int32
	stop := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		select {
		case <-r.Context().Done():
		case <-stop:
		}
	}))
	defer func() {
		close(stop)
		srv.Close()
	}()

	tr := NewProviderTransport(ProviderTransportOptions{
		RateLimit: 1000,
		BurstSize: 1000,
		RetryConfig: &RetryConfig{
			MaxRetries:      3,
			InitialInterval: 5 * time.Millisecond,
			MaxInterval:     20 * time.Millisecond,
		},
	})
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
	defer cancel()
	_, err := tr.DoStream(ctx, srv.Client(), http.MethodPost, srv.URL, map[string]any{}, nil)
	if err == nil {
		t.Fatal("expected cancellation error, got nil")
	}
	if calls.Load() != 1 {
		t.Fatalf("expected 1 attempt on caller cancel, got %d", calls.Load())
	}
}

func TestStreamHeaderTimeout_NormalStreamNotCanceledAfterHeaders(t *testing.T) {
	orig := streamResponseHeaderTimeout
	streamResponseHeaderTimeout = 60 * time.Millisecond
	t.Cleanup(func() { streamResponseHeaderTimeout = orig })

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		time.Sleep(110 * time.Millisecond)
		_, _ = io.WriteString(w, "data: late-ok\n\n")
	}))
	defer srv.Close()

	tr := NewProviderTransport(ProviderTransportOptions{RateLimit: 1000, BurstSize: 1000})
	body, err := tr.DoStream(context.Background(), srv.Client(), http.MethodPost, srv.URL, map[string]any{}, nil)
	if err != nil {
		t.Fatalf("DoStream: %v", err)
	}
	defer body.Close()
	data, err := io.ReadAll(body)
	if err != nil {
		t.Fatalf("ReadAll: %v", err)
	}
	if !strings.Contains(string(data), "late-ok") {
		t.Fatalf("expected stream to survive past header timeout, got %q", string(data))
	}
}
