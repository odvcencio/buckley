package model

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"math/rand/v2"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/time/rate"
)

// Internal wire safety cap only; this is not a task/tool-call governance budget.
const maxStreamingToolCallIndex = 1024

// Direct provider defaults allow high-concurrency swarm bursts without
// serializing workers locally before upstream rate limits apply.
const (
	defaultDirectProviderRateLimit = rate.Limit(50)
	defaultDirectProviderBurstSize = 80
)

// HeaderFunc sets provider-specific headers (auth scheme, API version, and
// so on) on an outgoing request. It runs after Content-Type is already set
// to application/json.
type HeaderFunc func(*http.Request)

// ProviderTransport centralizes the resilience Client already has for the
// OpenRouter path -- retry-before-body on 429/5xx, a rate limiter, a circuit
// breaker, structured *APIError, and Client's SSE parse semantics (error on
// a malformed chunk, in-band error detection) -- so the direct-HTTP
// providers (OpenAI, Anthropic, Google, OpenAI-compatible) do not each hand-roll their
// own. It takes the *http.Client per call instead of owning one, so a
// provider's own httpClient field (swappable in tests) stays the single
// source of truth for the client actually used.
type ProviderTransport struct {
	rateLimiter    *rate.Limiter
	circuitBreaker *CircuitBreaker
	retryConfig    RetryConfig

	cooldownMu     sync.Mutex
	cooldownUntil  time.Time
	cooldownStreak int
}

var retryAfterHintRE = regexp.MustCompile(`(?i)please try again in\s+(\d+(?:\.\d+)?)\s*(ms|s|m)\b`)

func parseRetryAfterHint(text string) time.Duration {
	m := retryAfterHintRE.FindStringSubmatch(text)
	if len(m) != 3 {
		return 0
	}
	v, err := strconv.ParseFloat(m[1], 64)
	if err != nil || v <= 0 || math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	var unit time.Duration
	switch strings.ToLower(m[2]) {
	case "ms":
		unit = time.Millisecond
	case "s":
		unit = time.Second
	case "m":
		unit = time.Minute
	default:
		return 0
	}
	d := time.Duration(v * float64(unit))
	if d <= 0 {
		return 0
	}
	const maxHint = maxRateLimitCooldown
	if d > maxHint {
		return maxHint
	}
	return d
}

const maxRateLimitCooldown = 60 * time.Second

func (t *ProviderTransport) recordRateLimitCooldown(retryAfter time.Duration) {
	if t == nil {
		return
	}
	maxBackoff := t.retryConfigOrDefault().MaxInterval
	t.cooldownMu.Lock()
	defer t.cooldownMu.Unlock()
	t.cooldownStreak++
	streak := t.cooldownStreak
	if streak > 6 {
		streak = 6
	}
	var delay time.Duration
	if retryAfter > 0 {
		delay = retryAfter
		if delay > maxRateLimitCooldown {
			delay = maxRateLimitCooldown
		}
	} else {
		floor := 500 * time.Millisecond
		if maxBackoff > 0 && maxBackoff < floor {
			floor = maxBackoff
		}
		capDelay := 15 * time.Second
		if maxBackoff > 0 && maxBackoff < capDelay {
			capDelay = maxBackoff
		}
		delay = floor
		for i := 1; i < streak; i++ {
			if delay >= capDelay/2 {
				delay = capDelay
				break
			}
			delay *= 2
		}
		if delay > capDelay {
			delay = capDelay
		}
	}
	until := time.Now().Add(delay)
	if until.After(t.cooldownUntil) {
		t.cooldownUntil = until
	}
}

func (t *ProviderTransport) resetRateLimitCooldown() {
	if t == nil {
		return
	}
	t.cooldownMu.Lock()
	t.cooldownStreak = 0
	t.cooldownMu.Unlock()
}

type requestRetryModeContextKey struct{}

func withRequestRetryMode(ctx context.Context, mode RequestRetryMode) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, requestRetryModeContextKey{}, mode)
}

func requestRetryMode(ctx context.Context) RequestRetryMode {
	if ctx == nil {
		return RequestRetryDefault
	}
	if mode, ok := ctx.Value(requestRetryModeContextKey{}).(RequestRetryMode); ok {
		return mode
	}
	return RequestRetryDefault
}

func canRetryProviderRequest(ctx context.Context, cfg RetryConfig, attempt int, err error) bool {
	return requestRetryMode(ctx) == RequestRetryDefault && cfg.canRetry(attempt, err)
}

// ProviderTransportOptions configures a new ProviderTransport. Zero values
// fall back to the same defaults Client uses.
type ProviderTransportOptions struct {
	RateLimit            rate.Limit
	BurstSize            int
	CircuitBreakerConfig *CircuitBreakerConfig
	RetryConfig          *RetryConfig
}

// NewProviderTransport builds a transport with its own rate limiter and
// circuit breaker, isolated from every other provider's transport.
func NewProviderTransport(opts ProviderTransportOptions) *ProviderTransport {
	rateLimit := opts.RateLimit
	if rateLimit <= 0 {
		rateLimit = defaultDirectProviderRateLimit
	}
	burst := opts.BurstSize
	if burst <= 0 {
		burst = defaultDirectProviderBurstSize
	}
	cbConfig := DefaultCircuitBreakerConfig()
	if opts.CircuitBreakerConfig != nil {
		cbConfig = *opts.CircuitBreakerConfig
	}
	retryConfig := DefaultRetryConfig()
	if opts.RetryConfig != nil {
		retryConfig = *opts.RetryConfig
	}
	return &ProviderTransport{
		rateLimiter:    rate.NewLimiter(rateLimit, burst),
		circuitBreaker: NewCircuitBreaker(cbConfig),
		retryConfig:    retryConfig,
	}
}

// SetRetryConfig updates the retry configuration used for subsequent calls.
// Tests use this to shorten backoff delays for scenarios that intentionally
// exhaust retries; production callers rarely need it.
func (t *ProviderTransport) SetRetryConfig(cfg RetryConfig) {
	if t == nil {
		return
	}
	t.retryConfig = cfg
}

// SetRateLimit updates the transport's request rate limit (QPS) and burst size.
func (t *ProviderTransport) SetRateLimit(qps float64, burst int) {
	if t == nil || t.rateLimiter == nil || qps <= 0 || math.IsNaN(qps) || math.IsInf(qps, 0) {
		return
	}
	if burst <= 0 {
		burst = defaultBurstForQPS(qps)
	}
	t.rateLimiter.SetLimit(rate.Limit(qps))
	t.rateLimiter.SetBurst(burst)
}

func (t *ProviderTransport) retryConfigOrDefault() RetryConfig {
	if t == nil {
		return DefaultRetryConfig()
	}
	return t.retryConfig
}

func (t *ProviderTransport) waitForRateLimit(ctx context.Context) error {
	if t == nil {
		return nil
	}
	t.cooldownMu.Lock()
	until := t.cooldownUntil
	t.cooldownMu.Unlock()
	if wait := time.Until(until); wait > 0 {
		maxBackoff := t.retryConfigOrDefault().MaxInterval
		jitter := 50*time.Millisecond + time.Duration(rand.Int64N(int64(200*time.Millisecond)))
		if maxBackoff > 0 && maxBackoff < 250*time.Millisecond {
			capJitter := maxBackoff / 4
			if capJitter <= 0 {
				jitter = 0
			} else if jitter > capJitter {
				jitter = capJitter
			}
		}
		timer := time.NewTimer(wait + jitter)
		select {
		case <-ctx.Done():
			timer.Stop()
			return wrapPreDispatchAdmission(fmt.Errorf("rate limit cooldown wait: %w", ctx.Err()))
		case <-timer.C:
		}
	}
	if t.rateLimiter == nil {
		return nil
	}
	if err := t.rateLimiter.Wait(ctx); err != nil {
		return wrapPreDispatchAdmission(fmt.Errorf("rate limit wait: %w", err))
	}
	return nil
}

// waitBeforeProviderRetry sleeps for the computed retry backoff before a
// subsequent attempt. Attempt 0 performs no wait. On cancellation it returns
// the context error joined with the last failure so both causes stay visible.
func (t *ProviderTransport) waitBeforeProviderRetry(ctx context.Context, attempt int, lastErr error) error {
	if attempt <= 0 {
		return nil
	}
	delay := t.retryConfigOrDefault().retryDelay(attempt, lastErr)
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return errors.Join(ctx.Err(), lastErr)
	case <-timer.C:
	}
	return nil
}

// newProviderRequest builds the JSON request shared by Do, DoStream, and
// Stream: Content-Type is set to application/json when body is non-empty,
// Accept is set to text/event-stream only for streaming requests, and
// setHeaders (when non-nil) runs last so providers can override or extend them.
func newProviderRequest(ctx context.Context, method, url string, body []byte, stream bool, setHeaders HeaderFunc) (*http.Request, error) {
	var bodyReader io.Reader
	if len(body) > 0 {
		bodyReader = bytes.NewReader(body)
	}
	httpReq, err := http.NewRequestWithContext(ctx, method, url, bodyReader)
	if err != nil {
		return nil, fmt.Errorf("creating request: %w", err)
	}
	if len(body) > 0 {
		httpReq.Header.Set("Content-Type", "application/json")
	}
	if stream {
		httpReq.Header.Set("Accept", "text/event-stream")
	}
	if setHeaders != nil {
		setHeaders(httpReq)
	}
	return httpReq, nil
}

func (t *ProviderTransport) runWithBreaker(call func() error) error {
	if t == nil || t.circuitBreaker == nil {
		return call()
	}
	return t.circuitBreaker.Call(call)
}

// Do marshals payload as the request body, retries 429/5xx responses and
// network errors before any caller sees a body -- matching
// Client.ChatCompletion's retry loop exactly -- and returns the successful
// response body already read and closed. Failures are always a *APIError
// (from parseProviderError) or a wrapped context/network error.
func (t *ProviderTransport) Do(ctx context.Context, httpClient *http.Client, method, url string, payload any, setHeaders HeaderFunc) ([]byte, error) {
	var body []byte
	if payload != nil {
		var err error
		body, err = json.Marshal(payload)
		if err != nil {
			return nil, fmt.Errorf("marshaling request: %w", err)
		}
	}

	var result []byte
	call := func() error {
		var lastErr error
		for attempt := 0; ; attempt++ {
			if err := t.waitBeforeProviderRetry(ctx, attempt, lastErr); err != nil {
				return err
			}

			httpReq, err := newProviderRequest(ctx, method, url, body, false, setHeaders)
			if err != nil {
				return err
			}

			if err := t.waitForRateLimit(ctx); err != nil {
				return err
			}

			resp, err := httpClient.Do(httpReq)
			if err != nil {
				lastErr = err
				if canRetryProviderRequest(ctx, t.retryConfigOrDefault(), attempt, lastErr) {
					continue
				}
				return retryExhaustedError(attempt, lastErr)
			}

			if resp.StatusCode != http.StatusOK {
				apiErr := parseProviderError(resp)
				resp.Body.Close()
				if resp.StatusCode == http.StatusTooManyRequests {
					t.recordRateLimitCooldown(apiErr.RetryAfter)
				}
				lastErr = apiErr
				if canRetryProviderRequest(ctx, t.retryConfigOrDefault(), attempt, apiErr) {
					continue
				}
				if isRetryableError(apiErr) {
					return retryExhaustedError(attempt, apiErr)
				}
				return apiErr
			}
			t.resetRateLimitCooldown()

			data, err := readProviderResponse(resp)
			resp.Body.Close()
			if err != nil {
				if isTransientBodyReadError(err) {
					lastErr = fmt.Errorf("reading response body: %w", err)
					if canRetryProviderRequest(ctx, t.retryConfigOrDefault(), attempt, lastErr) {
						continue
					}
					return retryExhaustedError(attempt, lastErr)
				}
				return fmt.Errorf("reading response body: %w", err)
			}
			result = data
			return nil
		}
	}

	if err := t.runWithBreaker(call); err != nil {
		return nil, err
	}
	return result, nil
}

func (t *ProviderTransport) doProviderStreamRequest(ctx context.Context, httpClient *http.Client, method, url string, body []byte, setHeaders HeaderFunc, attempt int, lastErr error) (*http.Response, error, bool) {
	if err := t.waitBeforeProviderRetry(ctx, attempt, lastErr); err != nil {
		return nil, err, false
	}
	httpReq, err := newProviderRequest(ctx, method, url, body, true, setHeaders)
	if err != nil {
		return nil, err, false
	}
	if err := t.waitForRateLimit(ctx); err != nil {
		return nil, err, false
	}
	reqCtx, cancelReq := context.WithCancel(ctx)
	httpReq = httpReq.WithContext(reqCtx)
	headerTimeout := streamResponseHeaderTimeout
	var headerTimedOut atomic.Bool
	var timer *time.Timer
	if headerTimeout > 0 {
		timer = time.AfterFunc(headerTimeout, func() {
			headerTimedOut.Store(true)
			cancelReq()
		})
	}
	resp, err := httpClient.Do(httpReq)
	if timer != nil {
		timer.Stop()
	}
	if err == nil {
		if resp != nil && resp.Body != nil {
			resp.Body = &cancelOnCloseReadCloser{ReadCloser: resp.Body, cancel: cancelReq}
		} else {
			cancelReq()
		}
		return resp, nil, false
	}
	cancelReq()
	if headerTimedOut.Load() && ctx.Err() == nil {
		err = fmt.Errorf("%w after %s", errStreamHeaderTimeout, headerTimeout)
	}
	if ctx.Err() != nil {
		return nil, err, false
	}
	if canRetryProviderRequest(ctx, t.retryConfigOrDefault(), attempt, err) {
		return nil, err, true
	}
	return nil, retryExhaustedError(attempt, err), false
}

// DoStream marshals payload, retries the initial connection with the same
// 429/5xx semantics as Do, and returns the open response body once connected
// with a 200 status. Callers that consume OpenAI-compatible SSE should prefer
// Stream so an interruption before the first event can be retried safely.
func (t *ProviderTransport) DoStream(ctx context.Context, httpClient *http.Client, method, url string, payload any, setHeaders HeaderFunc) (io.ReadCloser, error) {
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("marshaling request: %w", err)
	}

	var result io.ReadCloser
	httpClient = streamingClient(httpClient)
	call := func() error {
		var lastErr error
		for attempt := 0; ; attempt++ {
			resp, err, retry := t.doProviderStreamRequest(ctx, httpClient, method, url, body, setHeaders, attempt, lastErr)
			if retry {
				lastErr = err
				continue
			}
			if err != nil {
				return err
			}

			if resp.StatusCode != http.StatusOK {
				apiErr := parseProviderError(resp)
				resp.Body.Close()
				if resp.StatusCode == http.StatusTooManyRequests {
					t.recordRateLimitCooldown(apiErr.RetryAfter)
				}
				lastErr = apiErr
				if canRetryProviderRequest(ctx, t.retryConfigOrDefault(), attempt, apiErr) {
					continue
				}
				if isRetryableError(apiErr) {
					return retryExhaustedError(attempt, apiErr)
				}
				return apiErr
			}
			t.resetRateLimitCooldown()

			if resp.ContentLength > MaxProviderStreamBytes {
				_ = resp.Body.Close()
				return ErrProviderStreamTooLarge
			}
			idle := newIdleTimeoutBody(resp.Body, streamIdleTimeout)
			result = struct {
				io.Reader
				io.Closer
			}{newProviderStreamReader(idle), idle}
			return nil
		}
	}

	if err := t.runWithBreaker(call); err != nil {
		return nil, err
	}
	return result, nil
}

// Stream executes an OpenAI-compatible SSE request. It retries an interrupted
// response only if no event reached chunkChan, avoiding duplicate text or a
// replayed tool call after the provider has started its response.
func (t *ProviderTransport) Stream(ctx context.Context, httpClient *http.Client, method, url string, payload any, setHeaders HeaderFunc, chunkChan chan<- StreamChunk) error {
	body, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("marshaling request: %w", err)
	}

	httpClient = streamingClient(httpClient)
	call := func() error {
		var lastErr error
		for attempt := 0; ; attempt++ {
			resp, err, retry := t.doProviderStreamRequest(ctx, httpClient, method, url, body, setHeaders, attempt, lastErr)
			if retry {
				lastErr = err
				continue
			}
			if err != nil {
				return err
			}
			if resp.StatusCode != http.StatusOK {
				apiErr := parseProviderError(resp)
				resp.Body.Close()
				if resp.StatusCode == http.StatusTooManyRequests {
					t.recordRateLimitCooldown(apiErr.RetryAfter)
				}
				lastErr = apiErr
				if canRetryProviderRequest(ctx, t.retryConfigOrDefault(), attempt, apiErr) {
					continue
				}
				if isRetryableError(apiErr) {
					return retryExhaustedError(attempt, apiErr)
				}
				return apiErr
			}
			t.resetRateLimitCooldown()

			idle := newIdleTimeoutBody(resp.Body, streamIdleTimeout)
			events, streamErr := ParseSSEStreamWithEventCount(ctx, idle, chunkChan)
			_ = idle.Close()
			if streamErr == nil {
				return nil
			}
			lastErr = fmt.Errorf("parsing SSE stream: %w", streamErr)
			if events == 0 && canRetryProviderRequest(ctx, t.retryConfigOrDefault(), attempt, lastErr) {
				continue
			}
			if events == 0 && isRetryableError(lastErr) {
				return retryExhaustedError(attempt, lastErr)
			}
			return lastErr
		}
	}

	return t.runWithBreaker(call)
}

// parseRateLimitReset parses OpenRouter's X-RateLimit-Reset header,
// which carries an absolute epoch timestamp rather than a relative
// delay like Retry-After. Values above 1e12 are epoch milliseconds,
// values above 1e9 are epoch seconds; anything else (empty, garbage,
// non-positive, or too small to be a plausible current epoch) yields
// 0, as does a timestamp already in the past.
func parseRateLimitReset(header string) time.Duration {
	header = strings.TrimSpace(header)
	if header == "" {
		return 0
	}
	var epoch float64
	if v, err := strconv.ParseInt(header, 10, 64); err == nil {
		if v <= 0 {
			return 0
		}
		epoch = float64(v)
	} else if f, ferr := strconv.ParseFloat(header, 64); ferr == nil {
		if f <= 0 || math.IsNaN(f) || math.IsInf(f, 0) {
			return 0
		}
		epoch = f
	} else {
		return 0
	}
	var reset time.Time
	if epoch > 1e16 {
		return maxRateLimitCooldown
	}
	switch {
	case epoch > 1e12:
		reset = time.UnixMilli(int64(epoch))
	case epoch > 1e9:
		reset = time.Unix(int64(epoch), 0)
	default:
		return 0
	}
	delay := time.Until(reset)
	if delay <= 0 {
		return 0
	}
	if delay > maxRateLimitCooldown {
		return maxRateLimitCooldown
	}
	return delay
}

// parseProviderError shares bounded HTTP failure diagnostics across providers.
func parseProviderError(resp *http.Response) *APIError {
	provider := strings.TrimSpace(resp.Header.Get("X-Provider-Name"))
	requestID := firstNonEmptyHeader(resp.Header, "X-Request-ID", "X-Generation-ID", "Request-Id")
	retryAfter := parseRetryAfter(resp.Header.Get("Retry-After"))
	if retryAfter <= 0 {
		// OpenRouter may communicate the same bound via
		// X-RateLimit-Reset (an absolute epoch, ms or s) with no
		// Retry-After header; honor it as a fallback delay.
		retryAfter = parseRateLimitReset(resp.Header.Get("X-RateLimit-Reset"))
	}
	retryable := resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500

	body, readErr := io.ReadAll(io.LimitReader(resp.Body, maxProviderErrorBodyBytes+1))
	truncated := len(body) > maxProviderErrorBodyBytes
	if truncated {
		body = body[:maxProviderErrorBodyBytes]
	}
	if readErr != nil {
		return boundProviderError(&APIError{
			StatusCode: resp.StatusCode,
			Message:    resp.Status,
			Provider:   provider,
			RequestID:  requestID,
			Retryable:  retryable,
			RetryAfter: retryAfter,
		})
	}

	var errResp ErrorResponse
	if err := json.Unmarshal(body, &errResp); err != nil || truncated {
		rawBody := boundErrorText(string(body), 500)
		message := boundErrorText(resp.Status, maxProviderErrorLabelBytes)
		if rawBody != "" {
			message = fmt.Sprintf("%s (raw: %s)", message, rawBody)
		}
		if truncated {
			message += fmt.Sprintf(" [error body truncated at %d bytes]", maxProviderErrorBodyBytes)
		}
		return boundProviderError(&APIError{
			StatusCode: resp.StatusCode,
			Message:    message,
			Provider:   provider,
			RequestID:  requestID,
			Retryable:  retryable,
			RetryAfter: retryAfter,
		})
	}

	message := errResp.Error.Message
	if message == "" && errResp.LimitSource != "" {
		message = fmt.Sprintf("upstream provider rate limit (limit_source: %s)", errResp.LimitSource)
	} else if message == "" {
		message = resp.Status
	}
	if retryAfter <= 0 && resp.StatusCode == http.StatusTooManyRequests {
		retryAfter = parseRetryAfterHint(message)
	}
	metadataProvider, details := providerErrorMetadata(errResp.Error.Metadata)
	if len(errResp.OpenRouterMetadata) > 0 && !bytes.Equal(bytes.TrimSpace(errResp.OpenRouterMetadata), []byte("null")) {
		metadata := boundedErrorDetail(string(errResp.OpenRouterMetadata))
		if metadata != "" {
			if details != "" {
				details += "; "
			}
			details += "openrouter_metadata: " + metadata
		}
	}
	if provider == "" {
		provider = metadataProvider
	}

	return boundProviderError(&APIError{
		StatusCode:  resp.StatusCode,
		Message:     message,
		Type:        errResp.Error.Type,
		Code:        errResp.Error.Code,
		Provider:    provider,
		Details:     details,
		RequestID:   requestID,
		Retryable:   retryable,
		RetryAfter:  retryAfter,
		LimitSource: errResp.LimitSource,
	})
}

// ParseSSEStream parses a Server-Sent Events stream into StreamChunk values
// with the same semantics as Client's SSE parser: a malformed JSON chunk is
// a hard error (never silently skipped, unlike the hand-rolled parsers this
// replaces), and a chunk carrying an in-band Error field is translated into
// a structured *APIError instead of being forwarded as if it were a normal
// delta.
func ParseSSEStream(ctx context.Context, r io.Reader, chunkChan chan<- StreamChunk) error {
	_, err := ParseSSEStreamWithEventCount(ctx, r, chunkChan)
	return err
}

// ParseSSEStreamWithEventCount parses an OpenAI-compatible SSE response and
// reports how many events were delivered. A stream without [DONE] ended
// incompletely even when its connection reached EOF without a scanner error.
func ParseSSEStreamWithEventCount(ctx context.Context, r io.Reader, chunkChan chan<- StreamChunk) (int, error) {
	scanner := newProviderStreamScanner(r)
	events := 0

	for scanner.Scan() {
		select {
		case <-ctx.Done():
			return events, ctx.Err()
		default:
		}

		line := scanner.Bytes()
		if len(line) == 0 || line[0] == ':' {
			continue
		}
		if !bytes.HasPrefix(line, []byte("data: ")) {
			continue
		}

		data := line[len("data: "):]
		if bytes.Equal(data, []byte("[DONE]")) {
			return events, nil
		}

		var chunk StreamChunk
		if err := json.Unmarshal(data, &chunk); err != nil {
			return events, fmt.Errorf("decoding chunk: %w", err)
		}
		if chunk.Error != nil {
			statusCode, _ := strconv.Atoi(strings.TrimSpace(chunk.Error.Code))
			if statusCode == 0 {
				statusCode = http.StatusOK
			}
			message := strings.TrimSpace(chunk.Error.Message)
			if message == "" {
				message = "provider returned a streaming error"
			}
			provider, details := providerErrorMetadata(chunk.Error.Metadata)
			retryable := statusCode == http.StatusTooManyRequests || statusCode >= 500
			if !retryable && looksLikeTransientProviderError(chunk.Error) {
				// The SSE data: chunk carries an in-band transient
				// (usually rate-limit) error before any content, with no
				// numeric status in its "code" field (C8). Treat it like a
				// 429: retryable, with the same backoff.
				statusCode = http.StatusTooManyRequests
				retryable = true
			}
			return events, boundProviderError(&APIError{
				StatusCode: statusCode,
				Message:    message,
				Type:       chunk.Error.Type,
				Code:       chunk.Error.Code,
				Provider:   provider,
				Details:    details,
				Retryable:  retryable,
			})
		}
		if err := validateStreamingToolCallIndices(chunk); err != nil {
			return events, err
		}
		chunk.ExecutionIdentity = observedExecutionIdentity(chunk.ID, chunk.Model, nil)

		select {
		case chunkChan <- chunk:
			events++
		case <-ctx.Done():
			return events, ctx.Err()
		}
	}

	if err := scanner.Err(); err != nil {
		return events, fmt.Errorf("reading stream: %w", err)
	}
	return events, io.ErrUnexpectedEOF
}

func validateStreamingToolCallIndices(chunk StreamChunk) error {
	for _, choice := range chunk.Choices {
		for _, toolCall := range choice.Delta.ToolCalls {
			if toolCall.Index < 0 {
				return fmt.Errorf("streaming protocol violation: tool call index %d is negative", toolCall.Index)
			}
			// The accumulator stores tool calls by dense slice index. A sparse
			// untrusted index can otherwise force excessive allocation.
			if toolCall.Index > maxStreamingToolCallIndex {
				return fmt.Errorf("streaming protocol violation: tool call index %d exceeds maximum supported index %d", toolCall.Index, maxStreamingToolCallIndex)
			}
		}
	}
	return nil
}
