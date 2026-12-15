package model

import (
	"errors"
	"fmt"
	"io"
	"math/rand"
	"net"
	"net/http"
	"strings"
	"syscall"
	"time"
)

// maxHonoredRetryAfter bounds how long a provider-supplied Retry-After
// (or X-RateLimit-Reset fallback) can make a caller sleep between
// retries. Longer provider hints are honored only up to this cap; the
// caller's context may still cut the sleep short sooner.
const maxHonoredRetryAfter = 2 * time.Minute

// RetryConfig configures the retry budgets and backoff for provider HTTP requests.
type RetryConfig struct {
	MaxRetries          int
	MaxRateLimitRetries int
	InitialInterval     time.Duration
	MaxInterval         time.Duration
	Multiplier          float64
	// ServiceUnavailableInitialInterval optionally overrides the initial delay for HTTP 503.
	ServiceUnavailableInitialInterval time.Duration
}

// DefaultRetryConfig returns the default retry configuration.
func DefaultRetryConfig() RetryConfig {
	return RetryConfig{
		MaxRetries:          3,
		MaxRateLimitRetries: 12,
		InitialInterval:     1 * time.Second,
		MaxInterval:         30 * time.Second,
		Multiplier:          2.0,
	}
}

// isRetryableError checks if an error is retryable based on status code.
func isRetryableError(err error) bool {
	if err == nil || errors.Is(err, ErrProviderResponseTooLarge) || errors.Is(err, ErrProviderStreamTooLarge) || errors.Is(err, ErrProviderStreamFrameTooLarge) {
		return false
	}
	var apiErr *APIError
	if errors.As(err, &apiErr) {
		return apiErr.Retryable
	}
	// Network errors are generally retryable
	return true
}

func (c RetryConfig) retryLimit(err error) int {
	limit := max(c.MaxRetries, 0)
	var apiErr *APIError
	if errors.As(err, &apiErr) && apiErr.IsRateLimitError() && c.MaxRateLimitRetries > limit {
		limit = c.MaxRateLimitRetries
	}
	return limit
}

func (c RetryConfig) canRetry(attempt int, err error) bool {
	return isRetryableError(err) && attempt < c.retryLimit(err)
}

func retryExhaustedError(attempt int, err error) error {
	return fmt.Errorf("model request retries exhausted after %d attempts: %w", attempt+1, err)
}

// transientProviderErrorMarkers are substrings (matched case-insensitively
// against an error's type, code, and message) that name a transient
// upstream condition -- most commonly a rate limit -- rather than a
// permanent request failure.
var transientProviderErrorMarkers = []string{
	"rate limit",
	"rate-limited",
	"rate_limit",
	"ratelimit",
	"retry shortly",
	"please try again",
	"try again later",
	"try again in",
	"temporarily unavailable",
	"temporarily rate",
	"overloaded",
	"too many requests",
}

// looksLikeTransientProviderError reports whether an error payload
// delivered alongside an HTTP 200 status -- a non-streaming response body's
// top-level "error" object, or an SSE chunk's in-band "error" field arriving
// before any content -- names a transient upstream condition safe to retry
// with the same backoff Buckley already applies to a genuine 429 (C8).
// OpenRouter (and compatible gateways) can commit the 200 status line
// before learning the upstream call failed, so the status code alone
// cannot be trusted here; the message/type text is the only signal
// available. A non-matching error (e.g. an invalid-request or
// authentication failure delivered the same way) stays non-retryable so a
// permanent failure is not needlessly retried.
func looksLikeTransientProviderError(detail *ErrorDetail) bool {
	if detail == nil {
		return false
	}
	haystack := strings.ToLower(detail.Type + " " + detail.Code + " " + detail.Message)
	for _, marker := range transientProviderErrorMarkers {
		if strings.Contains(haystack, marker) {
			return true
		}
	}
	return false
}

// jitterRetryDelay applies bounded positive jitter (0-20% above base)
// so concurrent retrying callers spread across the window without ever
// retrying before the computed delay. When base already reaches the
// ceiling, jitter instead spreads the delay over the top 20% below the
// ceiling ([ceiling*0.8, ceiling]) so capped backoffs still vary
// between callers while never exceeding the cap. A non-positive
// ceiling means uncapped positive jitter.
func jitterRetryDelay(base, ceiling time.Duration) time.Duration {
	if base <= 0 {
		return 0
	}
	if ceiling > 0 && base >= ceiling {
		return ceiling - time.Duration(rand.Float64()*float64(ceiling)*0.2)
	}
	delay := base + time.Duration(rand.Float64()*float64(base)*0.2)
	if ceiling > 0 && delay > ceiling {
		return ceiling
	}
	return delay
}

func (c RetryConfig) retryDelay(attempt int, lastErr error) time.Duration {
	// Check if error has Retry-After header
	var apiErr *APIError
	hasAPIError := errors.As(lastErr, &apiErr)
	if hasAPIError && apiErr.RetryAfter > 0 {
		// Retry-After is the provider's earliest acceptable retry time, not a
		// backoff suggestion. The caller's context remains the upper bound,
		// and the honored delay is capped so a huge/absurd provider hint
		// cannot park a request indefinitely. Sub-cap hints get bounded
		// positive jitter (never before the provider's earliest time); a
		// hint at or beyond the cap returns exactly maxHonoredRetryAfter.
		if apiErr.RetryAfter >= maxHonoredRetryAfter {
			return maxHonoredRetryAfter
		}
		return jitterRetryDelay(apiErr.RetryAfter, maxHonoredRetryAfter)
	}

	initial := c.InitialInterval
	if hasAPIError && apiErr.StatusCode == http.StatusServiceUnavailable && c.ServiceUnavailableInitialInterval > 0 {
		initial = c.ServiceUnavailableInitialInterval
	}

	// Exponential backoff. Attempt <= 0 uses the initial interval as the
	// base; jitter applies at every bound (initial, exponential, and the
	// MaxInterval clamp) via jitterRetryDelay.
	multiplier := c.Multiplier
	if multiplier <= 0 {
		multiplier = 1
	}
	delay := float64(initial)
	for i := 0; i < attempt-1; i++ {
		if c.MaxInterval > 0 && delay >= float64(c.MaxInterval) {
			break
		}
		delay *= multiplier
	}
	if c.MaxInterval > 0 && delay >= float64(c.MaxInterval) {
		return jitterRetryDelay(c.MaxInterval, c.MaxInterval)
	}
	return jitterRetryDelay(time.Duration(delay), c.MaxInterval)
}

// isTransientBodyReadError reports whether decoding a response body failed
// because the connection broke (reset, closed early, timed out) rather than
// because the provider sent bad or oversized data.
func isTransientBodyReadError(err error) bool {
	if err == nil || errors.Is(err, ErrProviderResponseTooLarge) {
		return false
	}
	if errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.EPIPE) {
		return true
	}
	var netErr net.Error
	if errors.As(err, &netErr) {
		return true
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "connection reset") || strings.Contains(msg, "unexpected eof") || strings.Contains(msg, "broken pipe")
}
