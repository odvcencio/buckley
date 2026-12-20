package model

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"math/rand"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/time/rate"
)

const (
	defaultBaseURL = "https://openrouter.ai/api/v1"
	// defaultTimeout is the read deadline for the underlying http.Client
	// (Client, and every other provider adapter's own client -- see
	// provider_openai.go, provider_anthropic.go, provider_google.go,
	// provider_ollama.go, provider_openai_compatible.go). It must stay at or above 300s:
	// the stealth/ox-alpha empty-response incident observed a healthy-but-queued
	// response take 249s. The goal path additionally calls SetTimeout(0) to
	// disable this deadline entirely (see cmd/buckley/goal_engine.go), so a
	// durable goal run is never bound by it at all.
	defaultTimeout             = 5 * time.Minute
	defaultCatalogFetchTimeout = 30 * time.Second

	// Default per-provider rate limiting: 10 requests/second with a burst of 20
	// so parallel shards and subagents are not serialized at 1 req/s while still
	// bounding runaway request loops. Upstream 429s remain governed by retries.
	defaultRateLimit = rate.Limit(10)
	defaultBurstSize = 20

	// OpenRouter :free models share a tight account-level quota (commonly
	// ~20 RPM / low daily caps) that a 429 storm makes worse. The pacer
	// below therefore paces :free traffic far more conservatively than
	// paid traffic, honours proactive X-RateLimit-* signals, and backs
	// off multiplicatively (AIMD) on 429s.
	defaultFreeQPS          = 0.32
	defaultFreeBurst        = 2
	defaultFreeConcurrency  = 3
	minFreeQPS              = 0.15
	maxFreeQPSRecovery      = 0.35
	maxFreeCooldown         = 90 * time.Second
	freeRateLimitFloorDelay = 2 * time.Second
)

// openRouterFreePacer is the shared, mutex-guarded pacing state for all
// :free models on a Client. A single instance per Client means a
// cooldown or AIMDthrottle learned from one goroutine's 429 applies to
// every other concurrent :free caller on that Client.
type openRouterFreePacer struct {
	mu sync.Mutex

	limiter *rate.Limiter
	// sem bounds in-flight :free requests (request issued -> response
	// head/body read). Nil means unbounded (manually built pacers in
	// tests); pacers built by newOpenRouterFreePacer always set it.
	sem           chan struct{}
	maxInFlight   int
	qps           float64
	maxQPS        float64
	cooldownUntil time.Time
	// consecutive200s counts successful :free responses since the last
	// 429; every third one earns a small AIMD recovery step.
	consecutive200s int
}

func newOpenRouterFreePacer() *openRouterFreePacer {
	qps := envFloat64("BUCKLEY_OPENROUTER_FREE_QPS", defaultFreeQPS)
	concurrency := envInt("BUCKLEY_OPENROUTER_FREE_CONCURRENCY", defaultFreeConcurrency)
	return &openRouterFreePacer{
		limiter:     rate.NewLimiter(rate.Limit(qps), defaultFreeBurst),
		sem:         make(chan struct{}, concurrency),
		maxInFlight: concurrency,
		qps:         qps,
		// Recovery may climb slightly above the default (0.32 -> 0.35)
		// but an explicit env override above that stays the ceiling.
		maxQPS: max(maxFreeQPSRecovery, qps),
	}
}

func envFloat64(name string, fallback float64) float64 {
	raw := strings.TrimSpace(os.Getenv(name))
	if raw == "" {
		return fallback
	}
	v, err := strconv.ParseFloat(raw, 64)
	if err != nil || v <= 0 || math.IsNaN(v) || math.IsInf(v, 0) {
		return fallback
	}
	return v
}

func envInt(name string, fallback int) int {
	raw := strings.TrimSpace(os.Getenv(name))
	if raw == "" {
		return fallback
	}
	v, err := strconv.Atoi(raw)
	if err != nil || v <= 0 {
		return fallback
	}
	return v
}

// isFreeModelID reports whether modelID names an OpenRouter :free variant.
func isFreeModelID(modelID string) bool {
	return strings.HasSuffix(strings.ToLower(strings.TrimSpace(modelID)), ":free")
}

// isLoopbackURL reports whether rawURL points at a loopback host (the
// httptest servers used throughout the test-suite). Such traffic bypasses
// the :free pacer by default so unit tests stay fast and deterministic;
// Client.forceFreePacer opts back in.
func isLoopbackURL(rawURL string) bool {
	rawURL = strings.TrimSpace(rawURL)
	if rawURL == "" {
		return false
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		return false
	}
	host := strings.ToLower(strings.TrimSpace(u.Hostname()))
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func freePacerJitter() time.Duration {
	// 100-350ms of spread so goroutines released by the same cooldown
	// do not thunder back into the upstream in lockstep.
	return 100*time.Millisecond + time.Duration(rand.Float64()*250*float64(time.Millisecond))
}

// DefaultTransport returns an optimized http.Transport with tuned connection pool settings.
func DefaultTransport() *http.Transport {
	return &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		MaxIdleConns:          256,
		MaxIdleConnsPerHost:   128,
		MaxConnsPerHost:       128,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
		// Additional recommended settings
		ForceAttemptHTTP2:  true,
		DisableKeepAlives:  false,
		DisableCompression: false,
	}
}

// Client is an OpenRouter API client
type Client struct {
	apiKey         string
	baseURL        string
	httpClient     *http.Client
	transport      *LoggingTransport
	catalog        *ModelCatalog
	catalogAge     time.Time
	catalogMu      sync.RWMutex
	catalogFetchMu sync.Mutex
	rateLimiter    *rate.Limiter
	circuitBreaker *CircuitBreaker
	retryConfig    RetryConfig
	// freePacer paces :free model traffic; see openRouterFreePacer.
	// Guarded by freePacerMu for safe lazy initialization when a Client
	// was not built through NewClientWithOptions. When non-nil it acts
	// as a backward-compatible single-pacer override for all models
	// (existing tests set/inspect it via freePacerOrInit); production
	// clients normally leave it nil and use per-model freePacers.
	freePacer  *openRouterFreePacer
	freePacers map[string]*openRouterFreePacer
	// freeAccountCooldownUntil is the account-wide :free cooldown
	// advanced on HTTP 429 (shared across :free models). Guarded by
	// freePacerMu; never held while acquiring a pacer's mu in the
	// reverse order (see effectiveFreeCooldown).
	freeAccountCooldownUntil time.Time
	freePacerMu              sync.Mutex
	// forceFreePacer disables the loopback bypass for the :free pacer.
	// Unit tests set it to exercise pacing against httptest servers;
	// production code never does.
	forceFreePacer bool
}

type ClientOptions struct {
	NetworkLogsEnabled bool
	// RateLimit and BurstSize configure per-client request pacing. Non-positive
	// values fall back to defaultRateLimit and defaultBurstSize.
	RateLimit rate.Limit
	BurstSize int
	// CircuitBreakerConfig is optional; if nil, default config is used
	CircuitBreakerConfig *CircuitBreakerConfig
	// RetryConfig is optional; if nil, default config is used
	RetryConfig *RetryConfig
}

// NewClient creates a new OpenRouter client
func NewClient(apiKey string, baseURL string) *Client {
	return NewClientWithOptions(apiKey, baseURL, ClientOptions{NetworkLogsEnabled: false})
}

func NewClientWithOptions(apiKey string, baseURL string, opts ClientOptions) *Client {
	if baseURL == "" {
		baseURL = defaultBaseURL
	}

	// Use optimized transport as base
	baseTransport := DefaultTransport()
	transport := NewLoggingTransportWithEnabled(baseTransport, opts.NetworkLogsEnabled)

	// Configure circuit breaker
	var cbConfig CircuitBreakerConfig
	if opts.CircuitBreakerConfig != nil {
		cbConfig = *opts.CircuitBreakerConfig
	} else {
		cbConfig = DefaultCircuitBreakerConfig()
	}

	// Configure retry
	var retryConfig RetryConfig
	if opts.RetryConfig != nil {
		retryConfig = *opts.RetryConfig
	} else {
		retryConfig = DefaultRetryConfig()
	}

	rateLimit := opts.RateLimit
	if rateLimit <= 0 {
		rateLimit = defaultRateLimit
	}
	burst := opts.BurstSize
	if burst <= 0 {
		burst = defaultBurstSize
	}

	return &Client{
		apiKey:         apiKey,
		baseURL:        baseURL,
		transport:      transport,
		rateLimiter:    rate.NewLimiter(rateLimit, burst),
		circuitBreaker: NewCircuitBreaker(cbConfig),
		httpClient: &http.Client{
			Timeout:   defaultTimeout,
			Transport: transport,
		},
		retryConfig: retryConfig,
		// freePacer intentionally left nil: per-model pacers are lazily
		// created by freePacerForModel. Eagerly setting the singleton
		// would route every model through it (see freePacerForModel).
	}
}

// Close closes the client and its resources
func (c *Client) Close() error {
	if c.transport != nil {
		return c.transport.Close()
	}
	return nil
}

// CircuitBreakerState returns the current state of the circuit breaker
func (c *Client) CircuitBreakerState() string {
	if c.circuitBreaker != nil {
		return c.circuitBreaker.State()
	}
	return "disabled"
}

// ResetCircuitBreaker manually resets the circuit breaker to closed state
func (c *Client) ResetCircuitBreaker() {
	if c.circuitBreaker != nil {
		c.circuitBreaker.Reset()
	}
}

// SetTimeout updates the underlying HTTP client timeout (0 disables timeout).
func (c *Client) SetTimeout(timeout time.Duration) {
	if c.httpClient != nil {
		c.httpClient.Timeout = timeout
	}
}

// SetRateLimit updates the client's request rate limit (QPS) and burst size.
func (c *Client) SetRateLimit(qps float64, burst int) {
	if c == nil || c.rateLimiter == nil || qps <= 0 || math.IsNaN(qps) || math.IsInf(qps, 0) {
		return
	}
	if burst <= 0 {
		burst = defaultBurstForQPS(qps)
	}
	c.rateLimiter.SetLimit(rate.Limit(qps))
	c.rateLimiter.SetBurst(burst)
}

func defaultBurstForQPS(qps float64) int {
	burst := int(math.Ceil(qps * 2))
	if burst < 1 {
		return 1
	}
	return burst
}

// SetRetryConfig updates the retry configuration.
func (c *Client) SetRetryConfig(config RetryConfig) {
	c.retryConfig = config
}

const maxFreeModelPacers = 64

// freePacerForModel returns the pacer scoped to modelID (normalized
// lower-case/trimmed; empty means "default"), lazily allocating it.
// If the legacy singleton c.freePacer is set it wins for every model,
// preserving behavior for tests that set/inspect c.freePacer directly.
func (c *Client) freePacerForModel(modelID string) *openRouterFreePacer {
	if c == nil {
		return nil
	}
	c.freePacerMu.Lock()
	defer c.freePacerMu.Unlock()
	if c.freePacer != nil {
		return c.freePacer
	}
	key := strings.ToLower(strings.TrimSpace(modelID))
	if key == "" {
		key = "default"
	}
	if c.freePacers == nil {
		c.freePacers = make(map[string]*openRouterFreePacer)
	}
	p, ok := c.freePacers[key]
	if !ok {
		if len(c.freePacers) >= maxFreeModelPacers {
			key = "default"
			p, ok = c.freePacers[key]
		}
		if !ok {
			p = newOpenRouterFreePacer()
			c.freePacers[key] = p
		}
	}
	return p
}

// effectiveFreeCooldown is the later of the pacer's model-scoped
// cooldown and the account-wide cooldown. Locks are taken sequentially
// (never nested in the opposite order to observeFreeResponse, which
// holds p.mu while taking freePacerMu).
func (c *Client) effectiveFreeCooldown(p *openRouterFreePacer) time.Time {
	p.mu.Lock()
	until := p.cooldownUntil
	p.mu.Unlock()
	c.freePacerMu.Lock()
	accountUntil := c.freeAccountCooldownUntil
	c.freePacerMu.Unlock()
	if !c.forceFreePacer && c.baseURL != "" {
		if shared := readSharedCooldown(c.baseURL); shared.After(accountUntil) {
			accountUntil = shared
		}
	}
	if accountUntil.After(until) {
		return accountUntil
	}
	return until
}

// shouldUseFreePacer reports whether pacing applies to modelID on this
// Client: only :free models, and never loopback base URLs unless a test
// forced the pacer on.
func (c *Client) shouldUseFreePacer(modelID string) bool {
	if c == nil || !isFreeModelID(modelID) {
		return false
	}
	if c.forceFreePacer {
		return true
	}
	return !isLoopbackURL(c.baseURL)
}

// acquireFreeSlot waits for the shared :free pacing gates -- cooldown,
// the dedicated rate limiter, and the bounded in-flight semaphore, in
// that order -- and returns the release func for the semaphore slot.
// Cooldown is re-checked after every wakeup (with 100-350ms jitter) so
// a 429 observed by another goroutine while this one waited on the
// limiter still delays the request. Non-:free models (and loopback
// servers, unless forced) get a no-op release immediately.
func (c *Client) acquireFreeSlot(ctx context.Context, modelID string) (func(), error) {
	noop := func() {}
	if !c.shouldUseFreePacer(modelID) {
		return noop, nil
	}
	p := c.freePacerForModel(modelID)
	if p == nil {
		return noop, nil
	}
	for {
		cooldownUntil := c.effectiveFreeCooldown(p)
		if wait := time.Until(cooldownUntil); wait > 0 {
			timer := time.NewTimer(wait + freePacerJitter())
			select {
			case <-ctx.Done():
				timer.Stop()
				return nil, wrapPreDispatchAdmission(ctx.Err())
			case <-timer.C:
			}
			continue
		}

		if p.sem != nil {
			select {
			case p.sem <- struct{}{}:
			case <-ctx.Done():
				return nil, wrapPreDispatchAdmission(ctx.Err())
			}
		}
		var once sync.Once
		release := func() {
			once.Do(func() {
				if p.sem != nil {
					<-p.sem
				}
			})
		}

		if p.limiter != nil {
			if err := p.limiter.Wait(ctx); err != nil {
				release()
				return nil, wrapPreDispatchAdmission(err)
			}
		}

		// A concurrent goroutine may have observed a 429 (or a
		// proactive Remaining: 0) while we waited above.
		cooldownUntil = c.effectiveFreeCooldown(p)
		if time.Now().Before(cooldownUntil) {
			release()
			continue
		}
		return release, nil
	}
}

// acquireRequestSlot admits a model request through free-model pacing,
// the shared client limiter, and the final cooldown recheck. The returned
// release callback owns any free-model semaphore permit until dispatch ends.
func (c *Client) acquireRequestSlot(ctx context.Context, modelID string) (func(), error) {
	releaseFree, err := c.acquireFreeSlot(ctx, modelID)
	if err != nil {
		return nil, fmt.Errorf("waiting for free-model pacing: %w", err)
	}
	if c.rateLimiter != nil {
		if err := c.rateLimiter.Wait(ctx); err != nil {
			releaseFree()
			return nil, wrapPreDispatchAdmission(fmt.Errorf("rate limit wait: %w", err))
		}
	}
	if err := c.waitOutFreeCooldown(ctx, modelID); err != nil {
		releaseFree()
		return nil, fmt.Errorf("waiting for free-model pacing: %w", err)
	}
	return releaseFree, nil
}

// waitOutFreeCooldown blocks until the shared :free cooldown expires,
// re-checking after every wakeup. Callers invoke it immediately before
// upstream dispatch -- after the shared (paid) limiter wait -- so a 429
// observed by a concurrent worker while this caller waited on that
// limiter still cools down this dispatch instead of racing into the
// upstream during the shared backoff window. A context failure while
// waiting is a pre-dispatch admission error (see
// wrapPreDispatchAdmission), exempt from circuit-breaker accounting.
func (c *Client) waitOutFreeCooldown(ctx context.Context, modelID string) error {
	if !c.shouldUseFreePacer(modelID) {
		return nil
	}
	p := c.freePacerForModel(modelID)
	if p == nil {
		return nil
	}
	for {
		cooldownUntil := c.effectiveFreeCooldown(p)
		wait := time.Until(cooldownUntil)
		if wait <= 0 {
			return nil
		}
		timer := time.NewTimer(wait + freePacerJitter())
		select {
		case <-ctx.Done():
			timer.Stop()
			return wrapPreDispatchAdmission(ctx.Err())
		case <-timer.C:
		}
	}
}

// observeFreeResponse folds a :free response's rate-limit signals into
// the shared pacer state. It parses X-RateLimit-Remaining /
// X-RateLimit-Reset on both 200 and 429 responses:
//
//   - 200 with Remaining == "0": advance cooldownUntil to the reset
//     instant (capped at 90s, plus jitter) so the next caller waits
//     proactively instead of earning a 429.
//   - 429: advance cooldownUntil (Retry-After, else X-RateLimit-Reset,
//     else a 2s floor; capped at 90s), AIMD-decrease qps
//     (max(0.15, qps*0.7)), and reset consecutive200s.
//   - 200: every 3 consecutive 200s, AIMD-increase qps slowly
//     (min(0.35, qps+0.03) for a default pacer).
//
// Transient rate-limit errors reported inside an HTTP 200 body are
// observed by callers as a synthesized 429.
func (c *Client) observeFreeResponse(modelID string, statusCode int, hdr http.Header) {
	if !c.shouldUseFreePacer(modelID) {
		return
	}
	p := c.freePacerForModel(modelID)
	if p == nil {
		return
	}
	header := func(name string) string {
		if hdr == nil {
			return ""
		}
		return hdr.Get(name)
	}

	p.mu.Lock()
	defer p.mu.Unlock()
	now := time.Now()
	advanceCooldown := func(delay time.Duration) time.Time {
		if delay <= 0 {
			return time.Time{}
		}
		if delay > maxFreeCooldown {
			delay = maxFreeCooldown
		}
		until := now.Add(delay + freePacerJitter())
		if until.After(p.cooldownUntil) {
			p.cooldownUntil = until
		}
		return until
	}

	switch statusCode {
	case http.StatusTooManyRequests:
		delay := parseRetryAfter(header("Retry-After"))
		if delay <= 0 {
			delay = parseRateLimitReset(header("X-RateLimit-Reset"))
		}
		if delay < freeRateLimitFloorDelay {
			delay = freeRateLimitFloorDelay
		}
		until := advanceCooldown(delay)
		// 429s are account-wide: share the cooldown across models.
		// Lock order p.mu -> freePacerMu (see effectiveFreeCooldown).
		c.freePacerMu.Lock()
		if until.After(c.freeAccountCooldownUntil) {
			c.freeAccountCooldownUntil = until
		}
		c.freePacerMu.Unlock()
		if !c.forceFreePacer && c.baseURL != "" {
			writeSharedCooldown(c.baseURL, until)
		}
		p.qps = max(minFreeQPS, p.qps*0.7)
		if p.limiter != nil {
			p.limiter.SetLimit(rate.Limit(p.qps))
		}
		p.consecutive200s = 0
	case http.StatusOK:
		if strings.TrimSpace(header("X-RateLimit-Remaining")) == "0" {
			advanceCooldown(parseRateLimitReset(header("X-RateLimit-Reset")))
		}
		p.consecutive200s++
		if p.consecutive200s%3 == 0 {
			ceiling := p.maxQPS
			if ceiling <= 0 {
				ceiling = maxFreeQPSRecovery
			}
			p.qps = min(ceiling, p.qps+0.03)
			if p.limiter != nil {
				p.limiter.SetLimit(rate.Limit(p.qps))
			}
		}
	}
}

// callWithCircuitBreaker runs fn through the circuit breaker, with one
// isolation rule: a rate-limit failure from a :free model must not trip
// the breaker that paid models share. Free-tier quota exhaustion is an
// expected, per-tier condition -- not a signal that the upstream is
// unhealthy for paid traffic -- so such failures are reported to the
// breaker as a neutral outcome. CircuitBreaker.finishCall already
// treats caller cancellation (context.Canceled) as neutral: it neither
// increments nor resets the failure count. The real error is captured
// and returned to the caller unchanged. Every other outcome (success,
// non-:free models, non-rate-limit :free failures, admission
// rejections) keeps the breaker's normal accounting untouched.
func (c *Client) callWithCircuitBreaker(modelID string, fn func() error) error {
	if c == nil || c.circuitBreaker == nil {
		return fn()
	}
	if !isFreeModelID(modelID) {
		return c.circuitBreaker.Call(fn)
	}
	isRateLimit := func(err error) bool {
		var apiErr *APIError
		return err != nil && errors.As(err, &apiErr) && apiErr != nil && apiErr.IsRateLimitError()
	}
	var innerErr error
	callErr := c.circuitBreaker.Call(func() error {
		innerErr = fn()
		if isRateLimit(innerErr) {
			return context.Canceled
		}
		return innerErr
	})
	if isRateLimit(innerErr) {
		return innerErr
	}
	return callErr
}

func (c *Client) CatalogSourceURL() string {
	if c == nil {
		return ""
	}
	return strings.TrimRight(c.baseURL, "/") + "/models"
}

func (c *Client) canRetryModelRequest(attempt int, err error, mode RequestRetryMode) bool {
	return mode == RequestRetryDefault && c.retryConfig.canRetry(attempt, err)
}

// isIdempotentMethod checks if an HTTP method is idempotent and safe to retry.
func isIdempotentMethod(method string) bool {
	switch strings.ToUpper(method) {
	case http.MethodGet, http.MethodHead, http.MethodOptions, http.MethodPut, http.MethodDelete:
		return true
	case http.MethodPost, http.MethodPatch:
		return false
	default:
		// Conservative default: assume non-idempotent
		return false
	}
}

// calculateBackoff calculates the delay for the next retry attempt using exponential backoff with jitter.
func (c *Client) calculateBackoff(attempt int) time.Duration {
	if attempt <= 0 {
		d := c.retryConfig.InitialInterval
		if d <= 0 {
			return 0
		}
		if c.retryConfig.MaxInterval > 0 && d > c.retryConfig.MaxInterval {
			return c.retryConfig.MaxInterval
		}
		return d
	}

	initial := float64(c.retryConfig.InitialInterval)
	maxDelay := float64(c.retryConfig.MaxInterval)
	multiplier := c.retryConfig.Multiplier
	if math.IsNaN(initial) || math.IsInf(initial, 0) || initial <= 0 {
		return 0
	}
	if math.IsNaN(multiplier) || math.IsInf(multiplier, 0) || multiplier <= 0 {
		multiplier = 1
	}

	// Calculate exponential delay: InitialInterval * Multiplier^attempt, clamping inside loop to avoid float64 overflow.
	delay := initial
	for range attempt {
		if maxDelay > 0 && delay >= maxDelay {
			delay = maxDelay
			break
		}
		next := delay * multiplier
		if math.IsNaN(next) || math.IsInf(next, 0) || (maxDelay > 0 && next >= maxDelay) {
			delay = maxDelay
			break
		}
		delay = next
	}

	if maxDelay > 0 {
		delay = min(delay, maxDelay)
	}
	if math.IsNaN(delay) || math.IsInf(delay, 0) || delay <= 0 {
		return 0
	}

	// Add jitter: random value between 0 and delay/2
	// This helps prevent thundering herd when multiple clients retry simultaneously
	jitter := time.Duration(rand.Float64() * delay * 0.5)
	delay = delay*0.75 + float64(jitter)

	return time.Duration(delay)
}

// DoWithRetry executes an HTTP request with retry logic for idempotent methods.
// For non-idempotent methods (POST, PATCH), it behaves like a regular Do.
func (c *Client) DoWithRetry(req *http.Request) (*http.Response, error) {
	// Non-idempotent methods should not be retried automatically
	if !isIdempotentMethod(req.Method) {
		if c.rateLimiter != nil {
			if err := c.rateLimiter.Wait(req.Context()); err != nil {
				return nil, fmt.Errorf("rate limit wait: %w", err)
			}
		}
		return c.httpClient.Do(req)
	}

	// Idempotent method: apply retry logic
	var lastErr error
	var resp *http.Response

	for attempt := 0; attempt <= c.retryConfig.MaxRetries; attempt++ {
		if attempt > 0 {
			delay := c.calculateBackoff(attempt - 1)
			var apiErr *APIError
			if errors.As(lastErr, &apiErr) && apiErr.RetryAfter > 0 {
				delay = c.retryConfig.retryDelay(attempt, lastErr)
			}
			timer := time.NewTimer(delay)
			select {
			case <-req.Context().Done():
				timer.Stop()
				return nil, req.Context().Err()
			case <-timer.C:
			}
		}

		// Clone the request for retry to ensure body can be re-read
		reqClone := req.Clone(req.Context())
		if req.Body != nil && req.Body != http.NoBody {
			if req.GetBody != nil {
				bodyCopy, err := req.GetBody()
				if err != nil {
					return nil, fmt.Errorf("resetting request body: %w", err)
				}
				reqClone.Body = bodyCopy
			} else {
				bodyBytes, err := io.ReadAll(req.Body)
				if err != nil {
					return nil, fmt.Errorf("reading request body: %w", err)
				}
				req.Body = io.NopCloser(bytes.NewReader(bodyBytes))
				reqClone.Body = io.NopCloser(bytes.NewReader(bodyBytes))
			}
		}

		// Wait for rate limiter
		if c.rateLimiter != nil {
			if err := c.rateLimiter.Wait(req.Context()); err != nil {
				return nil, fmt.Errorf("rate limit wait: %w", err)
			}
		}

		resp, lastErr = c.httpClient.Do(reqClone)
		if lastErr == nil {
			// Check if we got a retryable HTTP status code
			if resp.StatusCode >= 500 || resp.StatusCode == http.StatusTooManyRequests {
				apiErr := c.parseError(resp)
				resp.Body.Close()
				lastErr = apiErr
				if isRetryableError(apiErr) && attempt < c.retryConfig.MaxRetries {
					continue
				}
				return nil, apiErr
			}
			return resp, nil
		}

		// Network error - check if we should retry
		if attempt < c.retryConfig.MaxRetries && isRetryableError(lastErr) {
			continue
		}
	}

	if lastErr != nil {
		return nil, fmt.Errorf("max retries (%d) exceeded: %w", c.retryConfig.MaxRetries, lastErr)
	}
	return nil, fmt.Errorf("max retries (%d) exceeded", c.retryConfig.MaxRetries)
}

// FetchCatalog fetches the model catalog from OpenRouter.
func (c *Client) FetchCatalog() (*ModelCatalog, error) {
	return c.fetchCatalog(false)
}

// FetchCatalogContext fetches the model catalog from OpenRouter, respecting ctx.
func (c *Client) FetchCatalogContext(ctx context.Context) (*ModelCatalog, error) {
	return c.fetchCatalogWithContext(ctx, false)
}

// RefreshCatalog bypasses the in-memory catalog cache.
func (c *Client) RefreshCatalog() (*ModelCatalog, error) {
	return c.fetchCatalog(true)
}

// RefreshCatalogContext bypasses the in-memory catalog cache, respecting ctx.
func (c *Client) RefreshCatalogContext(ctx context.Context) (*ModelCatalog, error) {
	return c.fetchCatalogWithContext(ctx, true)
}

func (c *Client) fetchCatalog(force bool) (*ModelCatalog, error) {
	return c.fetchCatalogWithContext(context.Background(), force)
}

func (c *Client) fetchCatalogWithContext(ctx context.Context, force bool) (*ModelCatalog, error) {
	if ctx == nil {
		ctx = context.Background()
	}

	// Return cached catalog if less than 24h old
	if !force {
		if catalog, age := c.catalogSnapshot(); catalog != nil && time.Since(age) < 24*time.Hour {
			return catalog, nil
		}
	}

	c.catalogFetchMu.Lock()
	defer c.catalogFetchMu.Unlock()
	if !force {
		if catalog, age := c.catalogSnapshot(); catalog != nil && time.Since(age) < 24*time.Hour {
			return catalog, nil
		}
	}

	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("fetching catalog: %w", err)
	}
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, defaultCatalogFetchTimeout)
		defer cancel()
	}

	req, err := http.NewRequestWithContext(ctx, "GET", c.CatalogSourceURL(), nil)
	if err != nil {
		return nil, fmt.Errorf("creating request: %w", err)
	}

	c.setHeaders(req)

	resp, err := c.DoWithRetry(req)
	if err != nil {
		return nil, fmt.Errorf("fetching catalog: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, c.parseError(resp)
	}

	var catalog ModelCatalog
	if err := decodeProviderResponse(resp, &catalog); err != nil {
		return nil, fmt.Errorf("decoding catalog: %w", err)
	}

	c.catalogMu.Lock()
	c.catalog = &catalog
	c.catalogAge = time.Now()
	c.catalogMu.Unlock()

	return &catalog, nil
}

func (c *Client) catalogSnapshot() (*ModelCatalog, time.Time) {
	c.catalogMu.RLock()
	defer c.catalogMu.RUnlock()
	return c.catalog, c.catalogAge
}

// GetModelInfo returns information about a specific model
func (c *Client) GetModelInfo(modelID string) (*ModelInfo, error) {
	catalog, _ := c.catalogSnapshot()
	if catalog == nil {
		var err error
		catalog, err = c.FetchCatalog()
		if err != nil {
			return nil, err
		}
	}

	for _, model := range catalog.Data {
		if model.ID == modelID {
			return &model, nil
		}
	}

	return nil, fmt.Errorf("model not found: %s", modelID)
}

// ChatCompletion performs a non-streaming chat completion with automatic retries
func (c *Client) ChatCompletion(ctx context.Context, req ChatRequest) (*ChatResponse, error) {
	req.Stream = false
	req.Reasoning = NormalizeReasoningConfig(req.Reasoning)
	if req.Usage == nil {
		req.Usage = &UsageRequestOptions{Include: true}
	}
	if err := ValidateOpenRouterFreeLaunchRequest(req); err != nil {
		return nil, err
	}

	var result *ChatResponse

	// Wrap the actual API call with circuit breaker. :free rate-limit
	// failures are isolated from the breaker (see
	// callWithCircuitBreaker) so free-tier exhaustion cannot block
	// subsequent paid-model calls.
	err := c.callWithCircuitBreaker(req.Model, func() error {
		body, err := MarshalChatRequest(req)
		if err != nil {
			return fmt.Errorf("marshaling request: %w", err)
		}
		var lastErr error
		releaseFree := func() {}
		defer func() { releaseFree() }()
		for attempt := 0; ; attempt++ {
			if attempt > 0 {
				// Log retry attempt
				delay := c.retryConfig.retryDelay(attempt, lastErr)
				select {
				case <-ctx.Done():
					return errors.Join(ctx.Err(), lastErr)
				case <-time.After(delay):
				}
			}

			httpReq, err := http.NewRequestWithContext(ctx, "POST", c.baseURL+"/chat/completions", bytes.NewReader(body))
			if err != nil {
				return fmt.Errorf("creating request: %w", err)
			}

			c.setHeaders(httpReq)
			httpReq.Header.Set("Content-Type", "application/json")

			releaseAttempt, acquireErr := c.acquireRequestSlot(ctx, req.Model)
			if acquireErr != nil {
				return acquireErr
			}
			releaseFree = releaseAttempt

			resp, err := c.httpClient.Do(httpReq)
			if err != nil {
				releaseFree()
				lastErr = err
				if c.canRetryModelRequest(attempt, lastErr, req.RetryMode) {
					continue
				}
				return retryExhaustedError(attempt, lastErr)
			}
			c.observeFreeResponse(req.Model, resp.StatusCode, resp.Header)
			if resp.StatusCode != http.StatusOK {
				apiErr := c.parseError(resp)
				resp.Body.Close()
				releaseFree()
				lastErr = apiErr

				if c.canRetryModelRequest(attempt, apiErr, req.RetryMode) {
					continue
				}
				if isRetryableError(apiErr) {
					return retryExhaustedError(attempt, apiErr)
				}
				return apiErr
			}
			var chatResp ChatResponse
			// Read the whole body first: a read error means the connection
			// broke (transient); a decode error means the provider sent bad
			// data (permanent).
			data, readErr := readProviderResponse(resp)
			_ = resp.Body.Close()
			releaseFree()
			decodeErr := readErr
			if decodeErr == nil {
				decodeErr = json.Unmarshal(data, &chatResp)
			}
			if decodeErr != nil {
				wrapped := fmt.Errorf("decoding response: %w", decodeErr)
				if readErr != nil && isTransientBodyReadError(readErr) {
					lastErr = wrapped
					if c.canRetryModelRequest(attempt, lastErr, req.RetryMode) {
						continue
					}
					return retryExhaustedError(attempt, lastErr)
				}
				return wrapped
			}
			if chatResp.Error != nil {
				message := strings.TrimSpace(chatResp.Error.Message)
				if message == "" {
					message = "provider returned an error response"
				}
				apiErr := boundProviderError(&APIError{
					StatusCode: resp.StatusCode,
					Message:    message,
					Type:       chatResp.Error.Type,
					Code:       chatResp.Error.Code,
					Retryable:  false,
				})
				if looksLikeTransientProviderError(chatResp.Error) {
					// The provider committed an HTTP 200 status line and
					// still reported a transient (usually rate-limit)
					// failure in the body (C8). Treat it like a 429: the
					// same exponential backoff and extended retry budget.
					apiErr.StatusCode = http.StatusTooManyRequests
					apiErr.Retryable = true
					c.observeFreeResponse(req.Model, http.StatusTooManyRequests, resp.Header)
				}
				lastErr = apiErr
				if c.canRetryModelRequest(attempt, lastErr, req.RetryMode) {
					continue
				}
				if isRetryableError(lastErr) {
					return retryExhaustedError(attempt, lastErr)
				}
				return apiErr
			}
			if len(chatResp.Choices) == 0 {
				return NoResponseChoicesError(req, &chatResp)
			}
			chatResp.AttemptEvidence = nil
			chatResp.ExecutionIdentity = observedExecutionIdentity(chatResp.ID, chatResp.Model, nil)

			result = &chatResp
			return nil
		}

	})

	if err != nil {
		return nil, err
	}
	return result, nil
}

// ChatCompletionStream performs a streaming chat completion with automatic retries
func (c *Client) ChatCompletionStream(ctx context.Context, req ChatRequest) (<-chan StreamChunk, <-chan error) {
	req.Reasoning = NormalizeReasoningConfig(req.Reasoning)
	chunkChan := make(chan StreamChunk, 10)
	errChan := make(chan error, 1)

	go func() {
		defer close(errChan)
		defer close(chunkChan)
		if err := ValidateOpenRouterFreeLaunchRequest(req); err != nil {
			errChan <- err
			return
		}

		// Check if circuit breaker allows the request (with :free
		// rate-limit isolation; see callWithCircuitBreaker).
		circuitErr := c.callWithCircuitBreaker(req.Model, func() error {
			return c.executeStreamRequest(ctx, req, chunkChan)
		})

		if circuitErr != nil {
			errChan <- circuitErr
		}
	}()

	return chunkChan, errChan
}

// executeStreamRequest performs the actual streaming request
func (c *Client) executeStreamRequest(ctx context.Context, req ChatRequest, chunkChan chan<- StreamChunk) error {
	req.Stream = true
	req.Reasoning = NormalizeReasoningConfig(req.Reasoning)
	if req.Usage == nil {
		req.Usage = &UsageRequestOptions{Include: true}
	}
	if err := ValidateOpenRouterFreeLaunchRequest(req); err != nil {
		return err
	}

	body, err := MarshalChatRequest(req)
	if err != nil {
		return fmt.Errorf("marshaling request: %w", err)
	}

	// Retry loop for establishing connection
	var lastErr error
	releaseFree := func() {}
	defer func() { releaseFree() }()
	for attempt := 0; ; attempt++ {
		if attempt > 0 {
			delay := c.retryConfig.retryDelay(attempt, lastErr)
			select {
			case <-ctx.Done():
				return errors.Join(ctx.Err(), lastErr)
			case <-time.After(delay):
			}
		}

		httpReq, err := http.NewRequestWithContext(ctx, "POST", c.baseURL+"/chat/completions", bytes.NewReader(body))
		if err != nil {
			return fmt.Errorf("creating request: %w", err)
		}

		c.setHeaders(httpReq)
		httpReq.Header.Set("Content-Type", "application/json")
		httpReq.Header.Set("Accept", "text/event-stream")

		releaseAttempt, acquireErr := c.acquireRequestSlot(ctx, req.Model)
		if acquireErr != nil {
			return acquireErr
		}
		releaseFree = releaseAttempt

		resp, err := c.httpClient.Do(httpReq)
		if err != nil {
			releaseFree()
			lastErr = err
			if c.canRetryModelRequest(attempt, lastErr, req.RetryMode) {
				continue
			}
			return retryExhaustedError(attempt, lastErr)
		}

		c.observeFreeResponse(req.Model, resp.StatusCode, resp.Header)
		if resp.StatusCode != http.StatusOK {
			apiErr := c.parseError(resp)
			resp.Body.Close()
			releaseFree()
			lastErr = apiErr

			// Only retry if error is retryable
			if c.canRetryModelRequest(attempt, apiErr, req.RetryMode) {
				continue
			}
			if isRetryableError(apiErr) {
				return retryExhaustedError(attempt, apiErr)
			}
			return apiErr
		}

		// The :free slot covers connection establishment only; free
		// it before consuming the SSE stream.
		releaseFree()

		// Retrying a stream after it has emitted an event can repeat generated
		// text or, worse, a tool call. An interrupted connection before the
		// first event is safe to retry because the caller has observed nothing.
		events, streamErr := c.parseSSEStreamWithEventCount(ctx, resp.Body, chunkChan)
		_ = resp.Body.Close()
		if streamErr != nil {
			var apiErr *APIError
			if errors.As(streamErr, &apiErr) && apiErr != nil && apiErr.IsRateLimitError() {
				c.observeFreeResponse(req.Model, http.StatusTooManyRequests, resp.Header)
			}
			lastErr = fmt.Errorf("parsing SSE stream: %w", streamErr)
			if events == 0 && c.canRetryModelRequest(attempt, lastErr, req.RetryMode) {
				continue
			}
			if events == 0 && isRetryableError(lastErr) {
				return retryExhaustedError(attempt, lastErr)
			}
			return lastErr
		}

		return nil
	}

}

// parseSSEStreamWithEventCount reports how many SSE events reached the
// caller, allowing executeStreamRequest to retry only before any output.
func (c *Client) parseSSEStreamWithEventCount(ctx context.Context, r io.Reader, chunkChan chan<- StreamChunk) (int, error) {
	return ParseSSEStreamWithEventCount(ctx, r, chunkChan)
}

// setHeaders sets common request headers
func (c *Client) setHeaders(req *http.Request) {
	req.Header.Set("Authorization", "Bearer "+c.apiKey)
	req.Header.Set("HTTP-Referer", "https://github.com/odvcencio/buckley")
	req.Header.Set("X-Title", "Buckley")
	// Keep the legacy experimental header for older routers while also asking
	// current OpenRouter deployments to return guardrail/routing metadata in
	// blocked responses. This is diagnostic only; it does not alter routing.
	req.Header.Set("X-OpenRouter-Experimental-Metadata", "enabled")
	req.Header.Set("X-OpenRouter-Metadata", "enabled")
}

// parseError parses an error response and wraps it with additional context
func (c *Client) parseError(resp *http.Response) error {
	return parseProviderError(resp)
}

func firstNonEmptyHeader(header http.Header, names ...string) string {
	for _, name := range names {
		if value := strings.TrimSpace(header.Get(name)); value != "" {
			return value
		}
	}
	return ""
}

func providerErrorMetadata(data json.RawMessage) (string, string) {
	if len(data) == 0 || bytes.Equal(bytes.TrimSpace(data), []byte("null")) {
		return "", ""
	}
	var metadata struct {
		ProviderName string          `json:"provider_name"`
		Raw          json.RawMessage `json:"raw"`
	}
	if err := json.Unmarshal(data, &metadata); err != nil {
		return "", boundedErrorDetail(string(data))
	}
	return strings.TrimSpace(metadata.ProviderName), providerRawErrorDetail(metadata.Raw)
}

func providerRawErrorDetail(raw json.RawMessage) string {
	if len(raw) == 0 || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return ""
	}
	var text string
	if err := json.Unmarshal(raw, &text); err == nil {
		trimmed := strings.TrimSpace(text)
		if json.Valid([]byte(trimmed)) {
			return providerRawErrorDetail(json.RawMessage(trimmed))
		}
		return boundedErrorDetail(trimmed)
	}
	var envelope struct {
		Error   ErrorDetail `json:"error"`
		Message string      `json:"message"`
	}
	if err := json.Unmarshal(raw, &envelope); err == nil {
		if message := strings.TrimSpace(envelope.Error.Message); message != "" {
			return boundedErrorDetail(message)
		}
		if message := strings.TrimSpace(envelope.Message); message != "" {
			return boundedErrorDetail(message)
		}
	}
	var compact bytes.Buffer
	if err := json.Compact(&compact, raw); err == nil {
		return boundedErrorDetail(compact.String())
	}
	return boundedErrorDetail(string(raw))
}

func boundedErrorDetail(detail string) string {
	const maxDetailBytes = 1000
	detail = strings.Join(strings.Fields(detail), " ")
	return boundErrorText(detail, maxDetailBytes)
}

// parseRetryAfter parses the Retry-After header
func parseRetryAfter(header string) time.Duration {
	if header == "" {
		return 0
	}

	// Try parsing as seconds (integer)
	if seconds, err := strconv.Atoi(header); err == nil {
		return time.Duration(seconds) * time.Second
	}

	// Try parsing as HTTP-date (not commonly used for 429)
	if t, err := time.Parse(time.RFC1123, header); err == nil {
		return time.Until(t)
	}

	return 0
}

// ValidateAPIKey validates the API key by making a test request
func (c *Client) ValidateAPIKey() error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	_, err := c.FetchCatalog()
	if err != nil {
		return fmt.Errorf("validating API key: %w", err)
	}

	// Try a minimal completion to verify full access
	req := ChatRequest{
		Model: "openai/gpt-6-luna",
		Messages: []Message{
			{Role: "user", Content: "Hi"},
		},
		MaxTokens: 5,
	}

	_, err = c.ChatCompletion(ctx, req)
	if err != nil {
		return fmt.Errorf("validating API key with test completion: %w", err)
	}

	return nil
}
