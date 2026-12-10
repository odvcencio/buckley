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
	"net/http"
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
	defaultTimeout = 5 * time.Minute

	// Default per-provider rate limiting: 10 requests/second with a burst of 20
	// so parallel shards and subagents are not serialized at 1 req/s while still
	// bounding runaway request loops. Upstream 429s remain governed by retries.
	defaultRateLimit = rate.Limit(10)
	defaultBurstSize = 20
)

// DefaultTransport returns an optimized http.Transport with tuned connection pool settings.
func DefaultTransport() *http.Transport {
	return &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		MaxIdleConns:          100,
		MaxIdleConnsPerHost:   20,
		MaxConnsPerHost:       50,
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
		return c.retryConfig.InitialInterval
	}

	// Calculate exponential delay: InitialInterval * Multiplier^attempt
	delay := float64(c.retryConfig.InitialInterval)
	for range attempt {
		delay *= c.retryConfig.Multiplier
	}

	// Cap at MaxInterval
	delay = min(delay, float64(c.retryConfig.MaxInterval))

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
			select {
			case <-req.Context().Done():
				return nil, req.Context().Err()
			case <-time.After(delay):
			}
		}

		// Clone the request for retry to ensure body can be re-read
		reqClone := req.Clone(req.Context())
		if req.Body != nil && req.Body != http.NoBody {
			bodyBytes, err := io.ReadAll(req.Body)
			if err != nil {
				return nil, fmt.Errorf("reading request body: %w", err)
			}
			req.Body = io.NopCloser(bytes.NewReader(bodyBytes))
			reqClone.Body = io.NopCloser(bytes.NewReader(bodyBytes))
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

// FetchCatalog fetches the model catalog from OpenRouter
func (c *Client) FetchCatalog() (*ModelCatalog, error) {
	return c.fetchCatalog(false)
}

// RefreshCatalog bypasses the in-memory catalog cache.
func (c *Client) RefreshCatalog() (*ModelCatalog, error) {
	return c.fetchCatalog(true)
}

func (c *Client) fetchCatalog(force bool) (*ModelCatalog, error) {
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

	ctx := context.Background()
	req, err := http.NewRequestWithContext(ctx, "GET", c.baseURL+"/models", nil)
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

	// Wrap the actual API call with circuit breaker
	err := c.circuitBreaker.Call(func() error {
		body, err := MarshalChatRequest(req)
		if err != nil {
			return fmt.Errorf("marshaling request: %w", err)
		}
		var lastErr error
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

			// Wait for rate limiter
			if c.rateLimiter != nil {
				if err := c.rateLimiter.Wait(ctx); err != nil {
					return fmt.Errorf("rate limit wait: %w", err)
				}
			}

			resp, err := c.httpClient.Do(httpReq)
			if err != nil {
				lastErr = err
				if c.canRetryModelRequest(attempt, lastErr, req.RetryMode) {
					continue
				}
				return retryExhaustedError(attempt, lastErr)
			}
			if resp.StatusCode != http.StatusOK {
				apiErr := c.parseError(resp)
				resp.Body.Close()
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

		// Check if circuit breaker allows the request
		circuitErr := c.circuitBreaker.Call(func() error {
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

		// Wait for rate limiter
		if c.rateLimiter != nil {
			if err := c.rateLimiter.Wait(ctx); err != nil {
				return fmt.Errorf("rate limit wait: %w", err)
			}
		}

		resp, err := c.httpClient.Do(httpReq)
		if err != nil {
			lastErr = err
			if c.canRetryModelRequest(attempt, lastErr, req.RetryMode) {
				continue
			}
			return retryExhaustedError(attempt, lastErr)
		}

		if resp.StatusCode != http.StatusOK {
			apiErr := c.parseError(resp)
			resp.Body.Close()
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

		// Retrying a stream after it has emitted an event can repeat generated
		// text or, worse, a tool call. An interrupted connection before the
		// first event is safe to retry because the caller has observed nothing.
		events, streamErr := c.parseSSEStreamWithEventCount(ctx, resp.Body, chunkChan)
		_ = resp.Body.Close()
		if streamErr != nil {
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

// parseSSEStream parses Server-Sent Events stream.
func (c *Client) parseSSEStream(ctx context.Context, r io.Reader, chunkChan chan<- StreamChunk) error {
	return ParseSSEStream(ctx, r, chunkChan)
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
