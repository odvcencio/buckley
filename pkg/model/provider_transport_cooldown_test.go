package model

import (
	"context"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type stubTransportFunc func(*http.Request) (*http.Response, error)

func (f stubTransportFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestParseRetryAfterHint(t *testing.T) {
	for _, tc := range []struct {
		msg  string
		want time.Duration
	}{
		{"Rate limit reached. Please try again in 215ms.", 215 * time.Millisecond},
		{"Please try again in 1.5s.", 1500 * time.Millisecond},
		{"Please try again in 2s", 2 * time.Second},
		{"unrelated error", 0},
	} {
		if got := parseRetryAfterHint(tc.msg); got != tc.want {
			t.Fatalf("parseRetryAfterHint(%q) = %v, want %v", tc.msg, got, tc.want)
		}
	}
}

func TestProviderTransport_Shared429CooldownAndReset(t *testing.T) {
	tr := NewProviderTransport(ProviderTransportOptions{
		RateLimit: 1000,
		BurstSize: 1000,
		RetryConfig: &RetryConfig{
			MaxRetries:      1,
			InitialInterval: 5 * time.Millisecond,
			MaxInterval:     50 * time.Millisecond,
		},
	})
	var calls atomic.Int32
	client := &http.Client{Transport: stubTransportFunc(func(_ *http.Request) (*http.Response, error) {
		n := calls.Add(1)
		if n == 1 {
			return &http.Response{
				StatusCode: http.StatusTooManyRequests,
				Status:     "429 Too Many Requests",
				Header:     make(http.Header),
				Body:       io.NopCloser(strings.NewReader(`{"error":{"message":"TPM limit. Please try again in 120ms."}}`)),
			}, nil
		}
		return &http.Response{
			StatusCode: http.StatusOK,
			Status:     "200 OK",
			Header:     make(http.Header),
			Body:       io.NopCloser(strings.NewReader(`{"ok":true}`)),
		}, nil
	})}

	if _, err := tr.Do(context.Background(), client, http.MethodPost, "https://example.invalid/v1", map[string]any{}, nil); err != nil {
		t.Fatalf("Do: %v", err)
	}
	if tr.cooldownStreak != 0 {
		t.Fatalf("expected cooldownStreak reset on 200 OK, got %d", tr.cooldownStreak)
	}

	// Verify concurrent callers wait on the shared cooldown without tripping breaker.
	tr.recordRateLimitCooldown(80 * time.Millisecond)
	start := time.Now()
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := tr.waitForRateLimit(context.Background()); err != nil {
				t.Errorf("waitForRateLimit: %v", err)
			}
		}()
	}
	wg.Wait()
	if elapsed := time.Since(start); elapsed < 60*time.Millisecond {
		t.Fatalf("expected concurrent callers to wait for shared cooldown, elapsed=%v", elapsed)
	}
}

func TestProviderTransport_WaitCancellationIsPreDispatchAdmission(t *testing.T) {
	tr := NewProviderTransport(ProviderTransportOptions{RateLimit: 1000, BurstSize: 1000})
	tr.recordRateLimitCooldown(5 * time.Second)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Millisecond)
	defer cancel()
	err := tr.waitForRateLimit(ctx)
	if !isPreDispatchAdmissionError(err) {
		t.Fatalf("expected pre-dispatch admission error on cooldown cancel, got %v", err)
	}
}

func TestParseRateLimitReset_CappedAtMaxCooldown(t *testing.T) {
	farFutureSec := "4102444800"    // 2100-01-01
	farFutureMs := "4102444800000"  // 2100-01-01 in ms
	overflowEpoch := "99999999999999999"

	for _, tc := range []struct {
		name   string
		header string
	}{
		{"far_future_seconds", farFutureSec},
		{"far_future_millis", farFutureMs},
		{"overflow_epoch", overflowEpoch},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := parseRateLimitReset(tc.header)
			if got != maxRateLimitCooldown {
				t.Fatalf("parseRateLimitReset(%q) = %v, want %v", tc.header, got, maxRateLimitCooldown)
			}
		})
	}
}

func TestProviderTransport_RecordRateLimitCooldownCapped(t *testing.T) {
	tr := NewProviderTransport(ProviderTransportOptions{RateLimit: 1000, BurstSize: 1000})
	before := time.Now()
	tr.recordRateLimitCooldown(24 * time.Hour)
	tr.cooldownMu.Lock()
	until := tr.cooldownUntil
	tr.cooldownMu.Unlock()
	delay := until.Sub(before)
	if delay > maxRateLimitCooldown+2*time.Second || delay < maxRateLimitCooldown-2*time.Second {
		t.Fatalf("cooldown delay = %v, want ~%v", delay, maxRateLimitCooldown)
	}
}
