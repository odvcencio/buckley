package model

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestParseRateLimitReset(t *testing.T) {
	now := time.Now()
	msTarget := strconv.FormatInt(now.Add(1500*time.Millisecond).UnixMilli(), 10)
	if got := parseRateLimitReset(msTarget); got < 800*time.Millisecond || got > 2*time.Second {
		t.Fatalf("parseRateLimitReset(ms) = %v, want ~1.5s", got)
	}
	sTarget := strconv.FormatInt(now.Add(2*time.Second).Unix(), 10)
	if got := parseRateLimitReset(sTarget); got < 500*time.Millisecond || got > 3*time.Second {
		t.Fatalf("parseRateLimitReset(s) = %v, want ~2s", got)
	}
	past := strconv.FormatInt(now.Add(-5*time.Second).UnixMilli(), 10)
	if got := parseRateLimitReset(past); got != 0 {
		t.Fatalf("parseRateLimitReset(past) = %v, want 0", got)
	}
	if got := parseRateLimitReset("not-a-number"); got != 0 {
		t.Fatalf("parseRateLimitReset(invalid) = %v, want 0", got)
	}
}

func TestRetryConfig_CapsHugeRetryAfter(t *testing.T) {
	cfg := DefaultRetryConfig()
	delay := cfg.retryDelay(1, &APIError{
		StatusCode: http.StatusTooManyRequests,
		RetryAfter: time.Hour,
	})
	if delay != maxHonoredRetryAfter {
		t.Fatalf("retryDelay(1h) = %v, want %v", delay, maxHonoredRetryAfter)
	}
}

func TestClient_FreePacer_ProactiveRemainingZeroDelaysNextRequest(t *testing.T) {
	t.Setenv("BUCKLEY_OPENROUTER_FREE_QPS", "50")
	t.Setenv("BUCKLEY_OPENROUTER_FREE_CONCURRENCY", "4")

	var reqNum atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := reqNum.Add(1)
		if n == 1 {
			w.Header().Set("X-RateLimit-Remaining", "0")
			w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(time.Now().Add(250*time.Millisecond).UnixMilli(), 10))
		}
		_ = json.NewEncoder(w).Encode(ChatResponse{
			ID:      "ok",
			Choices: []Choice{{Message: Message{Role: "assistant", Content: "ok"}}},
		})
	}))
	defer srv.Close()

	c := NewClient("k", srv.URL)
	c.forceFreePacer = true

	if _, err := c.ChatCompletion(context.Background(), ChatRequest{Model: "openrouter/meta/muse-ember-1.1:free"}); err != nil {
		t.Fatalf("first call: %v", err)
	}
	start := time.Now()
	if _, err := c.ChatCompletion(context.Background(), ChatRequest{Model: "openrouter/meta/muse-ember-1.1:free"}); err != nil {
		t.Fatalf("second call: %v", err)
	}
	if elapsed := time.Since(start); elapsed < 180*time.Millisecond {
		t.Fatalf("second call elapsed = %v, want proactive cooldown >= 180ms", elapsed)
	}
}

func TestClient_FreePacer_SharedCooldownAndCircuitBreakerIsolation(t *testing.T) {
	t.Setenv("BUCKLEY_OPENROUTER_FREE_QPS", "50")
	t.Setenv("BUCKLEY_OPENROUTER_FREE_CONCURRENCY", "4")

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body ChatRequest
		_ = json.NewDecoder(r.Body).Decode(&body)
		if isFreeModelID(body.Model) {
			w.Header().Set("Retry-After", "0")
			w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(time.Now().Add(150*time.Millisecond).UnixMilli(), 10))
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"error":{"message":"rate limit","code":"429"}}`))
			return
		}
		_ = json.NewEncoder(w).Encode(ChatResponse{
			ID:      "paid-ok",
			Choices: []Choice{{Message: Message{Role: "assistant", Content: "ok"}}},
		})
	}))
	defer srv.Close()

	c := NewClientWithOptions("k", srv.URL, ClientOptions{
		CircuitBreakerConfig: &CircuitBreakerConfig{MaxFailures: 2, ResetTimeout: time.Minute},
		RetryConfig:          &RetryConfig{MaxRetries: 0, MaxRateLimitRetries: 0, InitialInterval: time.Millisecond, MaxInterval: time.Millisecond, Multiplier: 1},
	})
	c.forceFreePacer = true

	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _ = c.ChatCompletion(context.Background(), ChatRequest{Model: "openrouter/meta/muse-ember-1.1:free"})
		}()
	}
	wg.Wait()

	if state := c.CircuitBreakerState(); state != "closed" {
		t.Fatalf("CircuitBreakerState after :free 429s = %q, want closed", state)
	}
	paidResp, err := c.ChatCompletion(context.Background(), ChatRequest{Model: "anthropic/claude-opus-4-6"})
	if err != nil {
		t.Fatalf("paid call failed: %v", err)
	}
	if paidResp == nil || paidResp.ID != "paid-ok" {
		t.Fatalf("paidResp = %+v", paidResp)
	}
}
