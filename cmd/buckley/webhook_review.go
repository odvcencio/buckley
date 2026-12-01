package main

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
)

const (
	// MaxPRWebhookBodyBytes bounds incoming webhook payloads to 1 MiB.
	MaxPRWebhookBodyBytes = int64(1 << 20)

	defaultWebhookConcurrency = 4
	defaultWebhookQueueSize   = 32
	defaultWebhookDedupTTL    = 15 * time.Minute
	defaultWebhookDedupMax    = 4096
	defaultWebhookBotHandle   = "buckbot"
	defaultWebhookJobTimeout  = 10 * time.Minute
)

var (
	// ErrWebhookSignatureInvalid indicates a missing, malformed, or mismatched
	// webhook signature.
	ErrWebhookSignatureInvalid = errors.New("webhook signature invalid")
	// ErrWebhookPayloadInvalid indicates an unparseable webhook payload.
	ErrWebhookPayloadInvalid = errors.New("webhook payload invalid")
)

// WebhookEventType identifies normalized forge-agnostic PR webhook events.
type WebhookEventType string

const (
	WebhookEventPROpened       WebhookEventType = "pr_opened"
	WebhookEventPRSync         WebhookEventType = "pr_sync"
	WebhookEventPRReopened     WebhookEventType = "pr_reopened"
	WebhookEventCommentCreated WebhookEventType = "comment_created"
)

// NormalizedWebhookEvent is the forge-agnostic event produced after verifying
// a webhook signature and parsing its payload.
type NormalizedWebhookEvent struct {
	Forge         string
	EventType     WebhookEventType
	DeliveryID    string
	Repository    string
	PRNumber      int
	HeadSHA       string
	BaseSHA       string
	Draft         bool
	CommentID     string
	CommentAuthor string
	CommentBody   string
	Mentions      []string
}

// WebhookVerifier verifies request signatures and normalizes forge payloads.
// Returning (nil, nil) signals an authenticated event that is intentionally
// ignored (such as an unrelated event type or draft PR).
type WebhookVerifier interface {
	VerifyAndParse(headers http.Header, body []byte) (*NormalizedWebhookEvent, error)
}

// PRReviewRequest describes an automated PR review dispatched from a webhook.
type PRReviewRequest struct {
	Forge      string
	Repository string
	PRNumber   int
	HeadSHA    string
	BaseSHA    string
	EventType  WebhookEventType
	DeliveryID string
}

// PRReviewTrigger launches an incremental or full PR review for a revision.
type PRReviewTrigger interface {
	TriggerReview(ctx context.Context, req PRReviewRequest) error
}

// PRCommentRequest describes a PR comment mentioning the bot handle.
type PRCommentRequest struct {
	Forge         string
	Repository    string
	PRNumber      int
	CommentID     string
	CommentAuthor string
	CommentBody   string
	Question      string
	DeliveryID    string
}

// PRCommentResponder answers a @buckbot question on a PR thread.
type PRCommentResponder interface {
	RespondToComment(ctx context.Context, req PRCommentRequest) error
}

// PRWebhookOption customizes a PRWebhookHandler.
type PRWebhookOption func(*PRWebhookHandler)

// WithWebhookConcurrency sets the maximum number of concurrent review/Q&A
// worker goroutines.
func WithWebhookConcurrency(n int) PRWebhookOption {
	return func(h *PRWebhookHandler) {
		if n > 0 {
			h.maxConcurrency = n
		}
	}
}

// WithWebhookQueueSize sets the maximum number of queued pending webhook jobs
// before returning 503 Service Unavailable.
func WithWebhookQueueSize(n int) PRWebhookOption {
	return func(h *PRWebhookHandler) {
		if n >= 0 {
			h.maxQueue = n
		}
	}
}

// WithWebhookDedupTTL sets how long delivery IDs remain in the deduplication
// cache.
func WithWebhookDedupTTL(ttl time.Duration) PRWebhookOption {
	return func(h *PRWebhookHandler) {
		if ttl > 0 {
			h.dedupTTL = ttl
		}
	}
}

// WithWebhookDedupMaxEntries caps the number of tracked delivery IDs in memory.
func WithWebhookDedupMaxEntries(maxEntries int) PRWebhookOption {
	return func(h *PRWebhookHandler) {
		if maxEntries > 0 {
			h.dedupMax = maxEntries
		}
	}
}

// WithWebhookBotHandles configures the bot handles recognized for @mentions
// and self-comment loop prevention (default: "buckbot").
func WithWebhookBotHandles(handles ...string) PRWebhookOption {
	return func(h *PRWebhookHandler) {
		cleaned := make([]string, 0, len(handles))
		for _, handle := range handles {
			norm := normalizeBotHandle(handle)
			if norm != "" {
				cleaned = append(cleaned, norm)
			}
		}
		if len(cleaned) > 0 {
			h.botHandles = cleaned
		}
	}
}

// WithWebhookJobTimeout sets the per-job execution timeout for async workers.
func WithWebhookJobTimeout(timeout time.Duration) PRWebhookOption {
	return func(h *PRWebhookHandler) {
		if timeout > 0 {
			h.jobTimeout = timeout
		}
	}
}

// WithWebhookLogger sets a structured logger for async job diagnostics.
func WithWebhookLogger(logger *slog.Logger) PRWebhookOption {
	return func(h *PRWebhookHandler) {
		if logger != nil {
			h.logger = logger
		}
	}
}

// WithWebhookClock overrides time.Now for deterministic tests.
func WithWebhookClock(now func() time.Time) PRWebhookOption {
	return func(h *PRWebhookHandler) {
		if now != nil {
			h.now = now
		}
	}
}

// WithWebhookBaseContext sets the parent context for dispatched worker jobs.
func WithWebhookBaseContext(ctx context.Context) PRWebhookOption {
	return func(h *PRWebhookHandler) {
		if ctx != nil {
			h.baseCtx = ctx
		}
	}
}

type webhookJob func(ctx context.Context)

// PRWebhookHandler ingests verified PR and comment webhooks across forges,
// deduplicates deliveries, prevents self-reply loops, and dispatches reviews
// and @buckbot Q&A asynchronously with strictly bounded concurrency.
type PRWebhookHandler struct {
	verifier       WebhookVerifier
	reviewer       PRReviewTrigger
	responder      PRCommentResponder
	maxConcurrency int
	maxQueue       int
	dedupTTL       time.Duration
	dedupMax       int
	botHandles     []string
	jobTimeout     time.Duration
	logger         *slog.Logger
	now            func() time.Time
	baseCtx        context.Context

	dedupMu sync.Mutex
	seen    map[string]time.Time

	workMu        sync.Mutex
	queue         []webhookJob
	activeWorkers int
	closed        bool
	wg            sync.WaitGroup
}

// NewPRWebhookHandler constructs a PRWebhookHandler. It fails closed when
// verifier is nil so unverified webhook listeners cannot be constructed.
func NewPRWebhookHandler(
	verifier WebhookVerifier,
	reviewer PRReviewTrigger,
	responder PRCommentResponder,
	opts ...PRWebhookOption,
) (*PRWebhookHandler, error) {
	if verifier == nil {
		return nil, fmt.Errorf("pr webhook handler: verifier is required")
	}
	h := &PRWebhookHandler{
		verifier:       verifier,
		reviewer:       reviewer,
		responder:      responder,
		maxConcurrency: defaultWebhookConcurrency,
		maxQueue:       defaultWebhookQueueSize,
		dedupTTL:       defaultWebhookDedupTTL,
		dedupMax:       defaultWebhookDedupMax,
		botHandles:     []string{defaultWebhookBotHandle},
		jobTimeout:     defaultWebhookJobTimeout,
		logger:         slog.Default(),
		now:            time.Now,
		baseCtx:        context.Background(),
		seen:           make(map[string]time.Time),
	}
	for _, opt := range opts {
		if opt != nil {
			opt(h)
		}
	}
	return h, nil
}

// ServeHTTP verifies, deduplicates, and dispatches incoming webhook POSTs.
func (h *PRWebhookHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeWebhookJSON(w, http.StatusMethodNotAllowed, map[string]string{"status": "method_not_allowed"})
		return
	}

	limited := http.MaxBytesReader(w, r.Body, MaxPRWebhookBodyBytes)
	body, err := io.ReadAll(limited)
	if err != nil {
		var maxBytesErr *http.MaxBytesError
		if errors.As(err, &maxBytesErr) {
			writeWebhookJSON(w, http.StatusRequestEntityTooLarge, map[string]string{"status": "payload_too_large"})
			return
		}
		writeWebhookJSON(w, http.StatusBadRequest, map[string]string{"status": "bad_request"})
		return
	}

	event, err := h.verifier.VerifyAndParse(r.Header, body)
	if err != nil {
		switch {
		case errors.Is(err, ErrWebhookPayloadInvalid):
			writeWebhookJSON(w, http.StatusUnprocessableEntity, map[string]string{"status": "invalid_payload"})
		default:
			writeWebhookJSON(w, http.StatusUnauthorized, map[string]string{"status": "unauthorized"})
		}
		return
	}
	if event == nil {
		writeWebhookJSON(w, http.StatusOK, map[string]string{"status": "ignored"})
		return
	}

	deliveryKey := resolveDeliveryKey(r.Header, event, body)
	if !h.markDelivery(deliveryKey) {
		writeWebhookJSON(w, http.StatusOK, map[string]string{"status": "duplicate", "delivery_id": deliveryKey})
		return
	}

	switch event.EventType {
	case WebhookEventPROpened, WebhookEventPRSync, WebhookEventPRReopened:
		if event.Draft || strings.TrimSpace(event.Repository) == "" || event.PRNumber <= 0 || strings.TrimSpace(event.HeadSHA) == "" {
			writeWebhookJSON(w, http.StatusOK, map[string]string{"status": "ignored", "reason": "non_reviewable_pr"})
			return
		}
		if h.reviewer == nil {
			writeWebhookJSON(w, http.StatusOK, map[string]string{"status": "ignored", "reason": "reviewer_unconfigured"})
			return
		}
		req := PRReviewRequest{
			Forge:      strings.TrimSpace(event.Forge),
			Repository: strings.TrimSpace(event.Repository),
			PRNumber:   event.PRNumber,
			HeadSHA:    strings.TrimSpace(event.HeadSHA),
			BaseSHA:    strings.TrimSpace(event.BaseSHA),
			EventType:  event.EventType,
			DeliveryID: deliveryKey,
		}
		if !h.enqueue(func(ctx context.Context) {
			if err := h.reviewer.TriggerReview(ctx, req); err != nil && h.logger != nil {
				h.logger.Warn("pr webhook review failed",
					"repository", req.Repository,
					"pr_number", req.PRNumber,
					"head_sha", req.HeadSHA,
					"delivery_id", req.DeliveryID,
					"error", err,
				)
			}
		}) {
			h.unmarkDelivery(deliveryKey)
			w.Header().Set("Retry-After", "5")
			writeWebhookJSON(w, http.StatusServiceUnavailable, map[string]string{"status": "overloaded"})
			return
		}
		writeWebhookJSON(w, http.StatusAccepted, map[string]string{
			"status":      "accepted",
			"dispatch":    "review",
			"delivery_id": deliveryKey,
		})

	case WebhookEventCommentCreated:
		if strings.TrimSpace(event.Repository) == "" || event.PRNumber <= 0 {
			writeWebhookJSON(w, http.StatusOK, map[string]string{"status": "ignored", "reason": "incomplete_comment"})
			return
		}
		if h.isSelfComment(event.CommentAuthor, event.CommentBody) {
			writeWebhookJSON(w, http.StatusOK, map[string]string{"status": "ignored", "reason": "self_comment"})
			return
		}
		question, mentioned := h.extractBotMentionQuestion(event.Mentions, event.CommentBody)
		if !mentioned {
			writeWebhookJSON(w, http.StatusOK, map[string]string{"status": "ignored", "reason": "no_mention"})
			return
		}
		if h.responder == nil {
			writeWebhookJSON(w, http.StatusOK, map[string]string{"status": "ignored", "reason": "responder_unconfigured"})
			return
		}
		req := PRCommentRequest{
			Forge:         strings.TrimSpace(event.Forge),
			Repository:    strings.TrimSpace(event.Repository),
			PRNumber:      event.PRNumber,
			CommentID:     strings.TrimSpace(event.CommentID),
			CommentAuthor: strings.TrimSpace(event.CommentAuthor),
			CommentBody:   event.CommentBody,
			Question:      question,
			DeliveryID:    deliveryKey,
		}
		if !h.enqueue(func(ctx context.Context) {
			if err := h.responder.RespondToComment(ctx, req); err != nil && h.logger != nil {
				h.logger.Warn("pr webhook comment response failed",
					"repository", req.Repository,
					"pr_number", req.PRNumber,
					"comment_id", req.CommentID,
					"delivery_id", req.DeliveryID,
					"error", err,
				)
			}
		}) {
			h.unmarkDelivery(deliveryKey)
			w.Header().Set("Retry-After", "5")
			writeWebhookJSON(w, http.StatusServiceUnavailable, map[string]string{"status": "overloaded"})
			return
		}
		writeWebhookJSON(w, http.StatusAccepted, map[string]string{
			"status":      "accepted",
			"dispatch":    "comment_qa",
			"delivery_id": deliveryKey,
		})

	default:
		writeWebhookJSON(w, http.StatusOK, map[string]string{"status": "ignored", "reason": "unsupported_event"})
	}
}

// Wait blocks until all currently queued and in-flight async jobs finish.
func (h *PRWebhookHandler) Wait() {
	h.wg.Wait()
}

// Close rejects new jobs and waits for in-flight jobs to drain.
func (h *PRWebhookHandler) Close() {
	h.workMu.Lock()
	h.closed = true
	h.workMu.Unlock()
	h.wg.Wait()
}

func (h *PRWebhookHandler) enqueue(job webhookJob) bool {
	h.workMu.Lock()
	defer h.workMu.Unlock()
	if h.closed {
		return false
	}
	if h.activeWorkers < h.maxConcurrency {
		h.activeWorkers++
		h.wg.Add(1)
		go h.runWorker(job)
		return true
	}
	if len(h.queue) >= h.maxQueue {
		return false
	}
	h.queue = append(h.queue, job)
	return true
}

func (h *PRWebhookHandler) runWorker(initial webhookJob) {
	defer h.wg.Done()
	job := initial
	for {
		h.executeJob(job)

		h.workMu.Lock()
		if len(h.queue) == 0 {
			h.activeWorkers--
			h.workMu.Unlock()
			return
		}
		job = h.queue[0]
		h.queue[0] = nil
		h.queue = h.queue[1:]
		h.workMu.Unlock()
	}
}

func (h *PRWebhookHandler) executeJob(job webhookJob) {
	ctx, cancel := context.WithTimeout(h.baseCtx, h.jobTimeout)
	defer cancel()
	defer func() {
		if r := recover(); r != nil && h.logger != nil {
			h.logger.Error("pr webhook worker panic recovered", "panic", r)
		}
	}()
	job(ctx)
}

func (h *PRWebhookHandler) markDelivery(key string) bool {
	now := h.now()
	h.dedupMu.Lock()
	defer h.dedupMu.Unlock()

	for k, seenAt := range h.seen {
		if now.Sub(seenAt) >= h.dedupTTL {
			delete(h.seen, k)
		}
	}
	if _, exists := h.seen[key]; exists {
		return false
	}
	if len(h.seen) >= h.dedupMax {
		// Evict oldest entry so memory stays strictly bounded.
		var oldestKey string
		var oldestTime time.Time
		first := true
		for k, seenAt := range h.seen {
			if first || seenAt.Before(oldestTime) {
				oldestKey = k
				oldestTime = seenAt
				first = false
			}
		}
		if !first {
			delete(h.seen, oldestKey)
		}
	}
	h.seen[key] = now
	return true
}

func (h *PRWebhookHandler) unmarkDelivery(key string) {
	h.dedupMu.Lock()
	delete(h.seen, key)
	h.dedupMu.Unlock()
}

func (h *PRWebhookHandler) isSelfComment(author, body string) bool {
	normAuthor := normalizeBotHandle(author)
	if normAuthor != "" {
		for _, handle := range h.botHandles {
			if normAuthor == handle {
				return true
			}
		}
	}
	lowerBody := strings.ToLower(body)
	return strings.Contains(lowerBody, "<!-- buckbot") || strings.Contains(lowerBody, "<!-- buckley-review")
}

func (h *PRWebhookHandler) extractBotMentionQuestion(parsedMentions []string, body string) (string, bool) {
	matched := false
	for _, m := range parsedMentions {
		norm := normalizeBotHandle(m)
		if norm == "" {
			continue
		}
		for _, handle := range h.botHandles {
			if norm == handle {
				matched = true
				break
			}
		}
		if matched {
			break
		}
	}
	if !matched {
		for _, m := range extractWebhookMentions(body) {
			for _, handle := range h.botHandles {
				if m == handle {
					matched = true
					break
				}
			}
			if matched {
				break
			}
		}
	}
	if !matched {
		return "", false
	}
	return strings.TrimSpace(body), true
}

func normalizeBotHandle(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	s = strings.TrimPrefix(s, "@")
	s = strings.TrimSuffix(s, "[bot]")
	return strings.TrimSpace(s)
}

func resolveDeliveryKey(headers http.Header, event *NormalizedWebhookEvent, body []byte) string {
	if event != nil && strings.TrimSpace(event.DeliveryID) != "" {
		return strings.TrimSpace(event.DeliveryID)
	}
	for _, header := range []string{
		"X-GitHub-Delivery",
		"X-Forgejo-Delivery",
		"X-Gitea-Delivery",
		"X-Gitlab-Event-UUID",
	} {
		if val := strings.TrimSpace(headers.Get(header)); val != "" {
			return val
		}
	}
	sum := sha256.New()
	if event != nil {
		_, _ = sum.Write([]byte(event.Forge))
		_, _ = sum.Write([]byte{0})
		_, _ = sum.Write([]byte(event.EventType))
		_, _ = sum.Write([]byte{0})
		_, _ = sum.Write([]byte(event.Repository))
		_, _ = sum.Write([]byte{0})
		_, _ = sum.Write([]byte(strconv.Itoa(event.PRNumber)))
		_, _ = sum.Write([]byte{0})
		_, _ = sum.Write([]byte(event.HeadSHA))
		_, _ = sum.Write([]byte{0})
		_, _ = sum.Write([]byte(event.CommentID))
		_, _ = sum.Write([]byte{0})
	}
	bodySum := sha256.Sum256(body)
	_, _ = sum.Write(bodySum[:])
	return "digest:" + hex.EncodeToString(sum.Sum(nil)[:16])
}

func writeWebhookJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

// HMACWebhookVerifier is a built-in forge-agnostic WebhookVerifier supporting
// GitHub (X-Hub-Signature-256), Forgejo/Gitea (X-Forgejo-Signature /
// X-Gitea-Signature), and GitLab (X-Gitlab-Token) with constant-time checks.
type HMACWebhookVerifier struct {
	secret string
}

// NewHMACWebhookVerifier returns a constant-time webhook verifier bound to a
// non-empty shared secret.
func NewHMACWebhookVerifier(secret string) (*HMACWebhookVerifier, error) {
	secret = strings.TrimSpace(secret)
	if secret == "" {
		return nil, fmt.Errorf("webhook verifier: shared secret is required")
	}
	return &HMACWebhookVerifier{secret: secret}, nil
}

// VerifyAndParse authenticates the webhook request in constant time and parses
// GitHub, Forgejo/Gitea, or GitLab PR and comment payloads.
func (v *HMACWebhookVerifier) VerifyAndParse(headers http.Header, body []byte) (*NormalizedWebhookEvent, error) {
	if v == nil || v.secret == "" {
		return nil, fmt.Errorf("%w: verifier secret unconfigured", ErrWebhookSignatureInvalid)
	}
	forgeKind, err := v.verifyHeaders(headers, body)
	if err != nil {
		return nil, err
	}

	var payload map[string]any
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrWebhookPayloadInvalid, err)
	}

	switch forgeKind {
	case "gitlab":
		return parseGitLabWebhookEvent(headers, payload), nil
	default:
		return parseGitHubStyleWebhookEvent(forgeKind, headers, payload), nil
	}
}

func (v *HMACWebhookVerifier) verifyHeaders(headers http.Header, body []byte) (string, error) {
	if token := headers.Get("X-Gitlab-Token"); token != "" {
		if subtle.ConstantTimeCompare([]byte(token), []byte(v.secret)) != 1 {
			return "", fmt.Errorf("%w: gitlab token mismatch", ErrWebhookSignatureInvalid)
		}
		return "gitlab", nil
	}
	if sig := headers.Get("X-Forgejo-Signature"); sig != "" {
		if !verifyHMACSHA256Hex(sig, body, v.secret) {
			return "", fmt.Errorf("%w: forgejo signature mismatch", ErrWebhookSignatureInvalid)
		}
		return "forgejo", nil
	}
	if sig := headers.Get("X-Gitea-Signature"); sig != "" {
		if !verifyHMACSHA256Hex(sig, body, v.secret) {
			return "", fmt.Errorf("%w: gitea signature mismatch", ErrWebhookSignatureInvalid)
		}
		return "gitea", nil
	}
	if sig := headers.Get("X-Hub-Signature-256"); sig != "" {
		const prefix = "sha256="
		if !strings.HasPrefix(sig, prefix) || !verifyHMACSHA256Hex(sig[len(prefix):], body, v.secret) {
			return "", fmt.Errorf("%w: hub signature mismatch", ErrWebhookSignatureInvalid)
		}
		if headers.Get("X-Forgejo-Event") != "" {
			return "forgejo", nil
		}
		if headers.Get("X-Gitea-Event") != "" {
			return "gitea", nil
		}
		return "github", nil
	}
	return "", fmt.Errorf("%w: missing signature header", ErrWebhookSignatureInvalid)
}

func verifyHMACSHA256Hex(hexSig string, payload []byte, secret string) bool {
	hexSig = strings.TrimPrefix(strings.TrimSpace(hexSig), "sha256=")
	got, err := hex.DecodeString(hexSig)
	if err != nil || len(got) == 0 {
		return false
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(payload)
	expected := mac.Sum(nil)
	return hmac.Equal(got, expected)
}

func parseGitHubStyleWebhookEvent(forgeKind string, headers http.Header, payload map[string]any) *NormalizedWebhookEvent {
	eventName := firstNonEmptyHeader(headers, "X-GitHub-Event", "X-Forgejo-Event", "X-Gitea-Event")
	deliveryID := firstNonEmptyHeader(headers, "X-GitHub-Delivery", "X-Forgejo-Delivery", "X-Gitea-Delivery")
	action := strings.ToLower(webhookString(payload, "action"))
	repo := webhookNestedString(payload, "repository", "full_name")

	switch eventName {
	case "pull_request", "pull_request_sync":
		var eventType WebhookEventType
		switch action {
		case "opened":
			eventType = WebhookEventPROpened
		case "synchronize", "synchronized":
			eventType = WebhookEventPRSync
		case "reopened", "ready_for_review":
			eventType = WebhookEventPRReopened
		default:
			return nil
		}
		number := webhookInt(payload, "number")
		if number <= 0 {
			number = webhookNestedInt(payload, "pull_request", "number")
		}
		return &NormalizedWebhookEvent{
			Forge:      forgeKind,
			EventType:  eventType,
			DeliveryID: deliveryID,
			Repository: repo,
			PRNumber:   number,
			HeadSHA:    webhookNestedString(payload, "pull_request", "head", "sha"),
			BaseSHA:    webhookNestedString(payload, "pull_request", "base", "sha"),
			Draft:      webhookNestedBool(payload, "pull_request", "draft"),
		}

	case "issue_comment", "pull_request_comment":
		if action != "created" {
			return nil
		}
		// Plain issue comments (not attached to a PR) have no issue.pull_request object.
		if eventName == "issue_comment" && !webhookHasKey(payload, "issue", "pull_request") && !webhookNestedBool(payload, "is_pull") {
			return nil
		}
		body := webhookNestedString(payload, "comment", "body")
		return &NormalizedWebhookEvent{
			Forge:         forgeKind,
			EventType:     WebhookEventCommentCreated,
			DeliveryID:    deliveryID,
			Repository:    repo,
			PRNumber:      webhookNestedInt(payload, "issue", "number"),
			CommentID:     webhookNestedID(payload, "comment", "id"),
			CommentAuthor: webhookNestedString(payload, "comment", "user", "login"),
			CommentBody:   body,
			Mentions:      extractWebhookMentions(body),
		}

	case "pull_request_review_comment":
		if action != "created" {
			return nil
		}
		body := webhookNestedString(payload, "comment", "body")
		return &NormalizedWebhookEvent{
			Forge:         forgeKind,
			EventType:     WebhookEventCommentCreated,
			DeliveryID:    deliveryID,
			Repository:    repo,
			PRNumber:      webhookNestedInt(payload, "pull_request", "number"),
			CommentID:     webhookNestedID(payload, "comment", "id"),
			CommentAuthor: webhookNestedString(payload, "comment", "user", "login"),
			CommentBody:   body,
			Mentions:      extractWebhookMentions(body),
		}
	default:
		return nil
	}
}

func parseGitLabWebhookEvent(headers http.Header, payload map[string]any) *NormalizedWebhookEvent {
	eventName := strings.TrimSpace(headers.Get("X-Gitlab-Event"))
	deliveryID := strings.TrimSpace(headers.Get("X-Gitlab-Event-UUID"))
	repo := webhookNestedString(payload, "project", "path_with_namespace")

	switch eventName {
	case "Merge Request Hook":
		action := strings.ToLower(webhookNestedString(payload, "object_attributes", "action"))
		var eventType WebhookEventType
		switch action {
		case "open":
			eventType = WebhookEventPROpened
		case "update":
			if webhookNestedString(payload, "object_attributes", "oldrev") == "" {
				return nil
			}
			eventType = WebhookEventPRSync
		case "reopen":
			eventType = WebhookEventPRReopened
		default:
			return nil
		}
		return &NormalizedWebhookEvent{
			Forge:      "gitlab",
			EventType:  eventType,
			DeliveryID: deliveryID,
			Repository: repo,
			PRNumber:   webhookNestedInt(payload, "object_attributes", "iid"),
			HeadSHA:    webhookNestedString(payload, "object_attributes", "last_commit", "id"),
			BaseSHA:    webhookNestedString(payload, "object_attributes", "target_branch"),
			Draft:      webhookNestedBool(payload, "object_attributes", "draft") || webhookNestedBool(payload, "object_attributes", "work_in_progress"),
		}

	case "Note Hook":
		if !strings.EqualFold(webhookNestedString(payload, "object_attributes", "noteable_type"), "MergeRequest") {
			return nil
		}
		body := webhookNestedString(payload, "object_attributes", "note")
		return &NormalizedWebhookEvent{
			Forge:         "gitlab",
			EventType:     WebhookEventCommentCreated,
			DeliveryID:    deliveryID,
			Repository:    repo,
			PRNumber:      webhookNestedInt(payload, "merge_request", "iid"),
			CommentID:     webhookNestedID(payload, "object_attributes", "id"),
			CommentAuthor: webhookNestedString(payload, "user", "username"),
			CommentBody:   body,
			Mentions:      extractWebhookMentions(body),
		}
	default:
		return nil
	}
}

// extractWebhookMentions returns lowercased unique @handles outside fenced and
// inline code blocks.
func extractWebhookMentions(body string) []string {
	if !strings.Contains(body, "@") {
		return nil
	}
	stripped := stripCodeBlocksForMentions(body)
	seen := make(map[string]struct{})
	var mentions []string
	runes := []rune(stripped)
	for i := 0; i < len(runes); i++ {
		if runes[i] != '@' {
			continue
		}
		if i > 0 && isMentionWordRune(runes[i-1]) {
			continue // e.g. user@example.com
		}
		j := i + 1
		for j < len(runes) && isMentionHandleRune(runes[j]) {
			j++
		}
		if j == i+1 {
			continue
		}
		handle := normalizeBotHandle(string(runes[i+1 : j]))
		if handle == "" {
			continue
		}
		if _, dup := seen[handle]; !dup {
			seen[handle] = struct{}{}
			mentions = append(mentions, handle)
		}
		i = j - 1
	}
	return mentions
}

func stripCodeBlocksForMentions(body string) string {
	var out strings.Builder
	lines := strings.Split(body, "\n")
	inFence := false
	for idx, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~") {
			inFence = !inFence
			continue
		}
		if inFence {
			continue
		}
		if idx > 0 {
			out.WriteByte('\n')
		}
		// Remove inline backtick spans on the line.
		inCode := false
		for _, r := range line {
			if r == '`' {
				inCode = !inCode
				continue
			}
			if !inCode {
				out.WriteRune(r)
			}
		}
	}
	return out.String()
}

func isMentionWordRune(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' || r == '-' || r == '.'
}

func isMentionHandleRune(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' || r == '-' || r == '[' || r == ']'
}

func firstNonEmptyHeader(headers http.Header, names ...string) string {
	for _, name := range names {
		if val := strings.TrimSpace(headers.Get(name)); val != "" {
			return val
		}
	}
	return ""
}

func webhookString(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	if v, ok := m[key].(string); ok {
		return strings.TrimSpace(v)
	}
	return ""
}

func webhookInt(m map[string]any, key string) int {
	if m == nil {
		return 0
	}
	switch v := m[key].(type) {
	case float64:
		return int(v)
	case int:
		return v
	case json.Number:
		if n, err := v.Int64(); err == nil {
			return int(n)
		}
	}
	return 0
}

func webhookNestedValue(m map[string]any, path ...string) (any, bool) {
	var cur any = m
	for _, key := range path {
		obj, ok := cur.(map[string]any)
		if !ok || obj == nil {
			return nil, false
		}
		next, exists := obj[key]
		if !exists {
			return nil, false
		}
		cur = next
	}
	return cur, true
}

func webhookHasKey(m map[string]any, path ...string) bool {
	val, ok := webhookNestedValue(m, path...)
	return ok && val != nil
}

func webhookNestedString(m map[string]any, path ...string) string {
	val, ok := webhookNestedValue(m, path...)
	if !ok {
		return ""
	}
	if s, ok := val.(string); ok {
		return strings.TrimSpace(s)
	}
	return ""
}

func webhookNestedInt(m map[string]any, path ...string) int {
	val, ok := webhookNestedValue(m, path...)
	if !ok {
		return 0
	}
	if f, ok := val.(float64); ok {
		return int(f)
	}
	return 0
}

func webhookNestedID(m map[string]any, path ...string) string {
	val, ok := webhookNestedValue(m, path...)
	if !ok || val == nil {
		return ""
	}
	switch v := val.(type) {
	case string:
		return strings.TrimSpace(v)
	case float64:
		return strconv.FormatInt(int64(v), 10)
	default:
		return fmt.Sprint(v)
	}
}

func webhookNestedBool(m map[string]any, path ...string) bool {
	val, ok := webhookNestedValue(m, path...)
	if !ok {
		return false
	}
	b, _ := val.(bool)
	return b
}
