package model

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/time/rate"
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

func TestClient_PacingWaitExemptFromCircuitBreaker(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		_ = json.NewEncoder(w).Encode(ChatResponse{
			ID:      "ok",
			Choices: []Choice{{Message: Message{Role: "assistant", Content: "ok"}}},
		})
	}))
	defer srv.Close()

	newTestClient := func(opts ClientOptions) *Client {
		if opts.CircuitBreakerConfig == nil {
			opts.CircuitBreakerConfig = &CircuitBreakerConfig{MaxFailures: 1, ResetTimeout: time.Minute}
		}
		if opts.RetryConfig == nil {
			opts.RetryConfig = &RetryConfig{MaxRetries: 0, MaxRateLimitRetries: 0, InitialInterval: time.Millisecond, MaxInterval: time.Millisecond, Multiplier: 1}
		}
		return NewClientWithOptions("k", srv.URL, opts)
	}

	t.Run("free pacing cooldown wait", func(t *testing.T) {
		hits.Store(0)
		c := newTestClient(ClientOptions{})
		c.forceFreePacer = true
		p := c.freePacerForModel("openrouter/meta/muse-ember-1.1:free")
		p.mu.Lock()
		p.cooldownUntil = time.Now().Add(10 * time.Second)
		p.mu.Unlock()

		ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
		defer cancel()
		_, err := c.ChatCompletion(ctx, ChatRequest{Model: "openrouter/meta/muse-ember-1.1:free"})
		if err == nil {
			t.Fatal("expected pacing wait error, got nil")
		}
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("err = %v, want wrapped context.DeadlineExceeded", err)
		}
		if !isPreDispatchAdmissionError(err) {
			t.Fatalf("err = %v, want pre-dispatch admission error", err)
		}
		if got := c.circuitBreaker.FailureCount(); got != 0 {
			t.Fatalf("FailureCount = %d, want 0 (pacing wait must not count)", got)
		}
		if state := c.CircuitBreakerState(); state != "closed" {
			t.Fatalf("CircuitBreakerState = %q, want closed", state)
		}
		if got := hits.Load(); got != 0 {
			t.Fatalf("upstream hits = %d, want 0 (no dispatch)", got)
		}
	})

	t.Run("paid shared limiter wait", func(t *testing.T) {
		hits.Store(0)
		c := newTestClient(ClientOptions{RateLimit: rate.Limit(0.01), BurstSize: 1})
		// Drain the burst token so the next Wait must block.
		for c.rateLimiter.Allow() {
		}

		ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
		defer cancel()
		_, err := c.ChatCompletion(ctx, ChatRequest{Model: "anthropic/claude-opus-4-6"})
		if err == nil {
			t.Fatal("expected rate limiter wait error, got nil")
		}
		if !isPreDispatchAdmissionError(err) {
			t.Fatalf("err = %v, want pre-dispatch admission error", err)
		}
		if got := c.circuitBreaker.FailureCount(); got != 0 {
			t.Fatalf("FailureCount = %d, want 0 (limiter wait must not count)", got)
		}
		if state := c.CircuitBreakerState(); state != "closed" {
			t.Fatalf("CircuitBreakerState = %q, want closed", state)
		}
		if got := hits.Load(); got != 0 {
			t.Fatalf("upstream hits = %d, want 0 (no dispatch)", got)
		}
	})
}

func TestClient_WaitOutFreeCooldown_RechecksExtensionAndCancel(t *testing.T) {
	c := NewClient("k", "https://openrouter.ai/api/v1")
	c.forceFreePacer = true
	p := c.freePacerForModel("openrouter/meta/muse-ember-1.1:free")
	setCooldown := func(until time.Time) {
		p.mu.Lock()
		p.cooldownUntil = until
		p.mu.Unlock()
	}
	const model = "openrouter/meta/muse-ember-1.1:free"

	// Basic wait until expiry.
	setCooldown(time.Now().Add(300 * time.Millisecond))
	start := time.Now()
	if err := c.waitOutFreeCooldown(context.Background(), model); err != nil {
		t.Fatalf("waitOutFreeCooldown: %v", err)
	}
	if elapsed := time.Since(start); elapsed < 250*time.Millisecond {
		t.Fatalf("elapsed = %v, want >= 250ms cooldown wait", elapsed)
	}

	// Extension while waiting must be re-checked, not slept through once.
	setCooldown(time.Now().Add(400 * time.Millisecond))
	done := make(chan error, 1)
	start = time.Now()
	go func() { done <- c.waitOutFreeCooldown(context.Background(), model) }()
	time.Sleep(100 * time.Millisecond)
	setCooldown(time.Now().Add(900 * time.Millisecond))
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("waitOutFreeCooldown (extended): %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("waitOutFreeCooldown did not return after extended cooldown")
	}
	if elapsed := time.Since(start); elapsed < 950*time.Millisecond {
		t.Fatalf("elapsed = %v, want >= 950ms (extension must be honored)", elapsed)
	}

	// Cancellation during the wait is an admission error.
	setCooldown(time.Now().Add(10 * time.Second))
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Millisecond)
	defer cancel()
	err := c.waitOutFreeCooldown(ctx, model)
	if !isPreDispatchAdmissionError(err) || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("cancelled wait err = %v, want admission-wrapped DeadlineExceeded", err)
	}
}

func TestClient_FreePacer_RechecksCooldownAfterSharedLimiterWait(t *testing.T) {
	t.Setenv("BUCKLEY_OPENROUTER_FREE_QPS", "50")
	t.Setenv("BUCKLEY_OPENROUTER_FREE_CONCURRENCY", "4")

	var hits atomic.Int32
	entered := make(chan struct{}, 1)
	releaseFirst := make(chan struct{})
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(releaseFirst) }) }
	defer release()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if hits.Add(1) == 1 {
			entered <- struct{}{}
			<-releaseFirst
			w.Header().Set("Retry-After", "0")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"error":{"message":"rate limit","code":"429"}}`))
			return
		}
		_ = json.NewEncoder(w).Encode(ChatResponse{
			ID:      "ok",
			Choices: []Choice{{Message: Message{Role: "assistant", Content: "ok"}}},
		})
	}))
	defer srv.Close()

	c := NewClientWithOptions("k", srv.URL, ClientOptions{
		RateLimit:   rate.Limit(2), // shared limiter: ~500ms per token after burst
		BurstSize:   1,
		RetryConfig: &RetryConfig{MaxRetries: 0, MaxRateLimitRetries: 0, InitialInterval: time.Millisecond, MaxInterval: time.Millisecond, Multiplier: 1},
	})
	c.forceFreePacer = true
	const model = "openrouter/meta/muse-ember-1.1:free"

	errA := make(chan error, 1)
	go func() {
		_, err := c.ChatCompletion(context.Background(), ChatRequest{Model: model})
		errA <- err
	}()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("first worker never reached upstream")
	}

	// Worker B passes the (still clear) free gates, then blocks on the
	// shared paid limiter while A is in flight.
	errB := make(chan error, 1)
	var respBID atomic.Value
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		resp, err := c.ChatCompletion(ctx, ChatRequest{Model: model})
		if resp != nil {
			respBID.Store(resp.ID)
		}
		errB <- err
	}()
	time.Sleep(120 * time.Millisecond)

	// Release A with a 429: the shared cooldown (>=2s floor) now applies
	// to B even though B already passed acquireFreeSlot.
	releaseBase := time.Now()
	release()
	if err := <-errA; err == nil {
		t.Fatal("worker A: expected 429 error, got nil")
	}

	// B's paid-limiter token arrives ~380ms after release, but the
	// shared cooldown must hold its dispatch past release+900ms.
	if d := time.Until(releaseBase.Add(900 * time.Millisecond)); d > 0 {
		time.Sleep(d)
	}
	if got := hits.Load(); got != 1 {
		t.Fatalf("upstream hits at release+900ms = %d, want 1 (worker B must wait out shared cooldown)", got)
	}

	select {
	case err := <-errB:
		if err != nil {
			t.Fatalf("worker B: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("worker B never completed")
	}
	if elapsed := time.Since(releaseBase); elapsed < 1800*time.Millisecond {
		t.Fatalf("worker B dispatched after %v, want >= 1.8s (shared 429 cooldown)", elapsed)
	}
	if got := hits.Load(); got != 2 {
		t.Fatalf("upstream hits = %d, want 2", got)
	}
	if id, _ := respBID.Load().(string); id != "ok" {
		t.Fatalf("worker B response ID = %q, want ok", id)
	}
}

func TestClient_PerModelFreePacersScaleIndependently(t *testing.T) {
	t.Setenv("BUCKLEY_OPENROUTER_FREE_QPS", "50")
	t.Setenv("BUCKLEY_OPENROUTER_FREE_CONCURRENCY", "3")

	c := NewClient("k", "https://openrouter.ai/api/v1")
	c.forceFreePacer = true
	c.freePacer = nil // ensure per-model routing, not singleton override
	const modelA = "vendor/model-a:free"
	const modelB = "vendor/model-b:free"

	if c.freePacerForModel(modelA) == c.freePacerForModel(modelB) {
		t.Fatal("distinct :free models must get distinct pacers")
	}
	if c.freePacerForModel(" Vendor/Model-A:Free ") != c.freePacerForModel(modelA) {
		t.Fatal("model key normalization must coalesce case/space variants")
	}

	// Fill model A's 3-slot semaphore.
	var releasesA []func()
	for i := 0; i < 3; i++ {
		rel, err := c.acquireFreeSlot(context.Background(), modelA)
		if err != nil {
			t.Fatalf("acquire A[%d]: %v", i, err)
		}
		releasesA = append(releasesA, rel)
	}
	defer func() {
		for _, rel := range releasesA {
			rel()
		}
	}()

	// A 4th A acquire blocks (its semaphore is full)...
	ctxA, cancelA := context.WithTimeout(context.Background(), 100*time.Millisecond)
	_, err := c.acquireFreeSlot(ctxA, modelA)
	cancelA()
	if err == nil {
		t.Fatal("4th acquire for model A should block on full semaphore")
	}

	// ...but model B acquires promptly on its own semaphore/limiter.
	ctxB, cancelB := context.WithTimeout(context.Background(), 2*time.Second)
	relB, err := c.acquireFreeSlot(ctxB, modelB)
	cancelB()
	if err != nil {
		t.Fatalf("model B must not block on model A's semaphore: %v", err)
	}
	defer relB()

	// 200 + Remaining:0 is model-scoped: B is not cooled down.
	hdr := http.Header{}
	hdr.Set("X-RateLimit-Remaining", "0")
	hdr.Set("X-RateLimit-Reset", strconv.FormatInt(time.Now().Add(300*time.Millisecond).UnixMilli(), 10))
	c.observeFreeResponse(modelA, http.StatusOK, hdr)
	ctxB2, cancelB2 := context.WithTimeout(context.Background(), 100*time.Millisecond)
	if err := c.waitOutFreeCooldown(ctxB2, modelB); err != nil {
		cancelB2()
		t.Fatalf("200 Remaining:0 for A must not cool down B: %v", err)
	}
	cancelB2()
	ctxA2, cancelA2 := context.WithTimeout(context.Background(), 50*time.Millisecond)
	if err := c.waitOutFreeCooldown(ctxA2, modelA); err == nil {
		cancelA2()
		t.Fatal("200 Remaining:0 for A should cool down A")
	}
	cancelA2()

	// HTTP 429 is account-wide: B (and A) now wait out the shared cooldown.
	c.observeFreeResponse(modelA, http.StatusTooManyRequests, http.Header{"Retry-After": {"1"}})
	c.freePacerMu.Lock()
	accountUntil := c.freeAccountCooldownUntil
	c.freePacerMu.Unlock()
	if !accountUntil.After(time.Now()) {
		t.Fatalf("429 must advance freeAccountCooldownUntil, got %v", accountUntil)
	}
	for _, m := range []string{modelA, modelB} {
		ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
		err := c.waitOutFreeCooldown(ctx, m)
		cancel()
		if !isPreDispatchAdmissionError(err) || !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("429 for A must cool down %s: err=%v", m, err)
		}
	}
}
