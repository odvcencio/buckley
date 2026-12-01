package main

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type stubPRReviewTrigger struct {
	mu   sync.Mutex
	reqs []PRReviewRequest
	fn   func(context.Context, PRReviewRequest) error
}

func (s *stubPRReviewTrigger) TriggerReview(ctx context.Context, req PRReviewRequest) error {
	s.mu.Lock()
	s.reqs = append(s.reqs, req)
	fn := s.fn
	s.mu.Unlock()
	if fn != nil {
		return fn(ctx, req)
	}
	return nil
}

func (s *stubPRReviewTrigger) snapshot() []PRReviewRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]PRReviewRequest, len(s.reqs))
	copy(out, s.reqs)
	return out
}

type stubPRCommentResponder struct {
	mu   sync.Mutex
	reqs []PRCommentRequest
	fn   func(context.Context, PRCommentRequest) error
}

func (s *stubPRCommentResponder) RespondToComment(ctx context.Context, req PRCommentRequest) error {
	s.mu.Lock()
	s.reqs = append(s.reqs, req)
	fn := s.fn
	s.mu.Unlock()
	if fn != nil {
		return fn(ctx, req)
	}
	return nil
}

func (s *stubPRCommentResponder) snapshot() []PRCommentRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]PRCommentRequest, len(s.reqs))
	copy(out, s.reqs)
	return out
}

func signWebhookHMAC(secret string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	return hex.EncodeToString(mac.Sum(nil))
}

func discardLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func githubPRPayload(action string, number int, headSHA string, draft bool) []byte {
	payload := map[string]any{
		"action": action,
		"number": number,
		"repository": map[string]any{
			"full_name": "m31labs/buckley",
		},
		"pull_request": map[string]any{
			"number": number,
			"draft":  draft,
			"head":   map[string]any{"sha": headSHA},
			"base":   map[string]any{"sha": "base0001"},
		},
	}
	raw, _ := json.Marshal(payload)
	return raw
}

func githubPRCommentPayload(prNumber int, commentID int, author, body string, isPR bool) []byte {
	issue := map[string]any{
		"number": prNumber,
	}
	if isPR {
		issue["pull_request"] = map[string]any{"url": "https://api.github.com/repos/m31labs/buckley/pulls/42"}
	}
	payload := map[string]any{
		"action": "created",
		"repository": map[string]any{
			"full_name": "m31labs/buckley",
		},
		"issue": issue,
		"comment": map[string]any{
			"id":   commentID,
			"body": body,
			"user": map[string]any{"login": author},
		},
	}
	raw, _ := json.Marshal(payload)
	return raw
}

func TestPRWebhook_ConstructorFailsClosed(t *testing.T) {
	if _, err := NewPRWebhookHandler(nil, nil, nil); err == nil {
		t.Fatal("expected error when verifier is nil")
	}
	if _, err := NewHMACWebhookVerifier("   "); err == nil {
		t.Fatal("expected error when shared secret is blank")
	}
}

func TestPRWebhook_SignatureRejectionAndMethods(t *testing.T) {
	const secret = "super-secret-token"
	verifier, err := NewHMACWebhookVerifier(secret)
	if err != nil {
		t.Fatalf("NewHMACWebhookVerifier: %v", err)
	}
	reviewer := &stubPRReviewTrigger{}
	handler, err := NewPRWebhookHandler(verifier, reviewer, nil, WithWebhookLogger(discardLogger()))
	if err != nil {
		t.Fatalf("NewPRWebhookHandler: %v", err)
	}
	t.Cleanup(handler.Close)

	validBody := githubPRPayload("opened", 12, "head1234", false)

	tests := []struct {
		name       string
		method     string
		headers    map[string]string
		body       []byte
		wantStatus int
	}{
		{
			name:       "method not allowed",
			method:     http.MethodGet,
			body:       validBody,
			wantStatus: http.StatusMethodNotAllowed,
		},
		{
			name:       "missing signature header",
			method:     http.MethodPost,
			headers:    map[string]string{"X-GitHub-Event": "pull_request"},
			body:       validBody,
			wantStatus: http.StatusUnauthorized,
		},
		{
			name:   "github wrong secret",
			method: http.MethodPost,
			headers: map[string]string{
				"X-GitHub-Event":      "pull_request",
				"X-Hub-Signature-256": "sha256=" + signWebhookHMAC("wrong-secret", validBody),
			},
			body:       validBody,
			wantStatus: http.StatusUnauthorized,
		},
		{
			name:   "github missing sha256 prefix",
			method: http.MethodPost,
			headers: map[string]string{
				"X-GitHub-Event":      "pull_request",
				"X-Hub-Signature-256": signWebhookHMAC(secret, validBody),
			},
			body:       validBody,
			wantStatus: http.StatusUnauthorized,
		},
		{
			name:   "forgejo invalid signature",
			method: http.MethodPost,
			headers: map[string]string{
				"X-Forgejo-Event":     "pull_request",
				"X-Forgejo-Signature": "deadbeef",
			},
			body:       validBody,
			wantStatus: http.StatusUnauthorized,
		},
		{
			name:   "gitlab wrong token",
			method: http.MethodPost,
			headers: map[string]string{
				"X-Gitlab-Event": "Merge Request Hook",
				"X-Gitlab-Token": "wrong-token",
			},
			body:       validBody,
			wantStatus: http.StatusUnauthorized,
		},
		{
			name:   "valid signature invalid json",
			method: http.MethodPost,
			headers: map[string]string{
				"X-GitHub-Event":      "pull_request",
				"X-Hub-Signature-256": "sha256=" + signWebhookHMAC(secret, []byte("{bad-json")),
			},
			body:       []byte("{bad-json"),
			wantStatus: http.StatusUnprocessableEntity,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(tc.method, "/webhooks/pr", bytes.NewReader(tc.body))
			for k, v := range tc.headers {
				req.Header.Set(k, v)
			}
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			if rec.Code != tc.wantStatus {
				t.Fatalf("status=%d, want %d; body=%s", rec.Code, tc.wantStatus, rec.Body.String())
			}
		})
	}
	handler.Wait()
	if got := len(reviewer.snapshot()); got != 0 {
		t.Fatalf("rejected webhooks triggered %d reviews, want 0", got)
	}
}

func TestPRWebhook_RejectsOversizedBody(t *testing.T) {
	verifier, err := NewHMACWebhookVerifier("secret")
	if err != nil {
		t.Fatalf("NewHMACWebhookVerifier: %v", err)
	}
	handler, err := NewPRWebhookHandler(verifier, &stubPRReviewTrigger{}, nil, WithWebhookLogger(discardLogger()))
	if err != nil {
		t.Fatalf("NewPRWebhookHandler: %v", err)
	}
	t.Cleanup(handler.Close)

	oversized := bytes.Repeat([]byte("a"), int(MaxPRWebhookBodyBytes)+128)
	req := httptest.NewRequest(http.MethodPost, "/webhooks/pr", bytes.NewReader(oversized))
	req.Header.Set("X-GitHub-Event", "pull_request")
	req.Header.Set("X-Hub-Signature-256", "sha256="+signWebhookHMAC("secret", oversized))

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized status=%d, want %d", rec.Code, http.StatusRequestEntityTooLarge)
	}
}

func TestPRWebhook_DeliveryDeduplication(t *testing.T) {
	const secret = "dedup-secret"
	verifier, err := NewHMACWebhookVerifier(secret)
	if err != nil {
		t.Fatalf("NewHMACWebhookVerifier: %v", err)
	}

	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	var clockMu sync.Mutex
	clock := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	}

	reviewer := &stubPRReviewTrigger{}
	handler, err := NewPRWebhookHandler(
		verifier,
		reviewer,
		nil,
		WithWebhookDedupTTL(5*time.Minute),
		WithWebhookDedupMaxEntries(2),
		WithWebhookClock(clock),
		WithWebhookLogger(discardLogger()),
	)
	if err != nil {
		t.Fatalf("NewPRWebhookHandler: %v", err)
	}
	t.Cleanup(handler.Close)

	post := func(headers map[string]string, body []byte) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/webhooks/pr", bytes.NewReader(body))
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}

	// 1. Same X-GitHub-Delivery only dispatches once.
	body1 := githubPRPayload("synchronize", 55, "sha-aaa", false)
	ghHeaders := map[string]string{
		"X-GitHub-Event":      "pull_request",
		"X-GitHub-Delivery":   "gh-delivery-1",
		"X-Hub-Signature-256": "sha256=" + signWebhookHMAC(secret, body1),
	}
	if rec := post(ghHeaders, body1); rec.Code != http.StatusAccepted {
		t.Fatalf("first delivery status=%d, want 202", rec.Code)
	}
	if rec := post(ghHeaders, body1); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"duplicate"`) {
		t.Fatalf("duplicate delivery status=%d body=%s", rec.Code, rec.Body.String())
	}

	// 2. Missing delivery header deduplicates by event digest.
	body2 := githubPRPayload("synchronize", 56, "sha-bbb", false)
	noIDHeaders := map[string]string{
		"X-Forgejo-Event":     "pull_request",
		"X-Forgejo-Signature": signWebhookHMAC(secret, body2),
	}
	if rec := post(noIDHeaders, body2); rec.Code != http.StatusAccepted {
		t.Fatalf("digest first delivery status=%d, want 202", rec.Code)
	}
	if rec := post(noIDHeaders, body2); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"duplicate"`) {
		t.Fatalf("digest duplicate status=%d body=%s", rec.Code, rec.Body.String())
	}

	// 3. After TTL expires, the same delivery ID is accepted again.
	clockMu.Lock()
	now = now.Add(6 * time.Minute)
	clockMu.Unlock()

	if rec := post(ghHeaders, body1); rec.Code != http.StatusAccepted {
		t.Fatalf("post-TTL redelivery status=%d, want 202", rec.Code)
	}

	handler.Wait()
	if got := len(reviewer.snapshot()); got != 3 {
		t.Fatalf("dispatched reviews = %d, want 3", got)
	}
}

func TestPRWebhook_DispatchesPROpenSyncReopenAcrossForges(t *testing.T) {
	const secret = "forge-secret"
	verifier, err := NewHMACWebhookVerifier(secret)
	if err != nil {
		t.Fatalf("NewHMACWebhookVerifier: %v", err)
	}
	reviewer := &stubPRReviewTrigger{}
	handler, err := NewPRWebhookHandler(verifier, reviewer, nil, WithWebhookLogger(discardLogger()))
	if err != nil {
		t.Fatalf("NewPRWebhookHandler: %v", err)
	}
	t.Cleanup(handler.Close)

	gitlabMRBody, _ := json.Marshal(map[string]any{
		"project": map[string]any{"path_with_namespace": "group/project"},
		"object_attributes": map[string]any{
			"action":        "update",
			"iid":           19,
			"oldrev":        "oldsha",
			"target_branch": "main",
			"draft":         false,
			"last_commit":   map[string]any{"id": "gl-head-999"},
		},
	})

	tests := []struct {
		name          string
		headers       func([]byte) map[string]string
		body          []byte
		wantStatus    int
		wantDispatch  bool
		wantForge     string
		wantEventType WebhookEventType
		wantPR        int
		wantSHA       string
	}{
		{
			name: "github pr opened",
			body: githubPRPayload("opened", 10, "sha-open", false),
			headers: func(b []byte) map[string]string {
				return map[string]string{
					"X-GitHub-Event":      "pull_request",
					"X-GitHub-Delivery":   "d-open",
					"X-Hub-Signature-256": "sha256=" + signWebhookHMAC(secret, b),
				}
			},
			wantStatus:    http.StatusAccepted,
			wantDispatch:  true,
			wantForge:     "github",
			wantEventType: WebhookEventPROpened,
			wantPR:        10,
			wantSHA:       "sha-open",
		},
		{
			name: "forgejo pr synchronized",
			body: githubPRPayload("synchronized", 11, "sha-sync", false),
			headers: func(b []byte) map[string]string {
				return map[string]string{
					"X-Forgejo-Event":     "pull_request",
					"X-Forgejo-Delivery":  "d-sync",
					"X-Forgejo-Signature": signWebhookHMAC(secret, b),
				}
			},
			wantStatus:    http.StatusAccepted,
			wantDispatch:  true,
			wantForge:     "forgejo",
			wantEventType: WebhookEventPRSync,
			wantPR:        11,
			wantSHA:       "sha-sync",
		},
		{
			name: "github pr reopened",
			body: githubPRPayload("reopened", 12, "sha-reopen", false),
			headers: func(b []byte) map[string]string {
				return map[string]string{
					"X-GitHub-Event":      "pull_request",
					"X-GitHub-Delivery":   "d-reopen",
					"X-Hub-Signature-256": "sha256=" + signWebhookHMAC(secret, b),
				}
			},
			wantStatus:    http.StatusAccepted,
			wantDispatch:  true,
			wantForge:     "github",
			wantEventType: WebhookEventPRReopened,
			wantPR:        12,
			wantSHA:       "sha-reopen",
		},
		{
			name: "gitlab mr update sync",
			body: gitlabMRBody,
			headers: func(_ []byte) map[string]string {
				return map[string]string{
					"X-Gitlab-Event":      "Merge Request Hook",
					"X-Gitlab-Event-UUID": "d-gl-sync",
					"X-Gitlab-Token":      secret,
				}
			},
			wantStatus:    http.StatusAccepted,
			wantDispatch:  true,
			wantForge:     "gitlab",
			wantEventType: WebhookEventPRSync,
			wantPR:        19,
			wantSHA:       "gl-head-999",
		},
		{
			name: "draft pr ignored",
			body: githubPRPayload("opened", 13, "sha-draft", true),
			headers: func(b []byte) map[string]string {
				return map[string]string{
					"X-GitHub-Event":      "pull_request",
					"X-GitHub-Delivery":   "d-draft",
					"X-Hub-Signature-256": "sha256=" + signWebhookHMAC(secret, b),
				}
			},
			wantStatus:   http.StatusOK,
			wantDispatch: false,
		},
	}

	wantCount := 0
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/webhooks/pr", bytes.NewReader(tc.body))
			for k, v := range tc.headers(tc.body) {
				req.Header.Set(k, v)
			}
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			if rec.Code != tc.wantStatus {
				t.Fatalf("status=%d, want %d; body=%s", rec.Code, tc.wantStatus, rec.Body.String())
			}
			handler.Wait()
			if tc.wantDispatch {
				wantCount++
			}
			got := reviewer.snapshot()
			if len(got) != wantCount {
				t.Fatalf("review count=%d, want %d", len(got), wantCount)
			}
			if tc.wantDispatch {
				last := got[len(got)-1]
				if last.Forge != tc.wantForge || last.EventType != tc.wantEventType || last.PRNumber != tc.wantPR || last.HeadSHA != tc.wantSHA {
					t.Fatalf("dispatched req = %+v, want forge=%s type=%s pr=%d sha=%s", last, tc.wantForge, tc.wantEventType, tc.wantPR, tc.wantSHA)
				}
			}
		})
	}
}

func TestPRWebhook_CommentMentionsAndSelfLoopPrevention(t *testing.T) {
	const secret = "comment-secret"
	verifier, err := NewHMACWebhookVerifier(secret)
	if err != nil {
		t.Fatalf("NewHMACWebhookVerifier: %v", err)
	}
	responder := &stubPRCommentResponder{}
	handler, err := NewPRWebhookHandler(
		verifier,
		nil,
		responder,
		WithWebhookBotHandles("buckbot", "custom-reviewer"),
		WithWebhookLogger(discardLogger()),
	)
	if err != nil {
		t.Fatalf("NewPRWebhookHandler: %v", err)
	}
	t.Cleanup(handler.Close)

	gitlabNoteBody, _ := json.Marshal(map[string]any{
		"project":       map[string]any{"path_with_namespace": "group/project"},
		"user":          map[string]any{"username": "alice"},
		"merge_request": map[string]any{"iid": 77},
		"object_attributes": map[string]any{
			"id":            9001,
			"noteable_type": "MergeRequest",
			"note":          "@buckbot why was this flagged?",
		},
	})

	tests := []struct {
		name         string
		headers      func([]byte) map[string]string
		body         []byte
		wantStatus   int
		wantDispatch bool
		wantReason   string
	}{
		{
			name: "valid buckbot mention on github PR",
			body: githubPRCommentPayload(42, 101, "alice", "Hey @BuckBot can you explain finding #1?", true),
			headers: func(b []byte) map[string]string {
				return map[string]string{
					"X-GitHub-Event":      "issue_comment",
					"X-GitHub-Delivery":   "c-1",
					"X-Hub-Signature-256": "sha256=" + signWebhookHMAC(secret, b),
				}
			},
			wantStatus:   http.StatusAccepted,
			wantDispatch: true,
		},
		{
			name: "valid buckbot mention on gitlab MR",
			body: gitlabNoteBody,
			headers: func(_ []byte) map[string]string {
				return map[string]string{
					"X-Gitlab-Event":      "Note Hook",
					"X-Gitlab-Event-UUID": "c-2",
					"X-Gitlab-Token":      secret,
				}
			},
			wantStatus:   http.StatusAccepted,
			wantDispatch: true,
		},
		{
			name: "self comment from buckbot ignored",
			body: githubPRCommentPayload(42, 102, "buckbot", "@buckbot echoing myself", true),
			headers: func(b []byte) map[string]string {
				return map[string]string{
					"X-GitHub-Event":      "issue_comment",
					"X-GitHub-Delivery":   "c-3",
					"X-Hub-Signature-256": "sha256=" + signWebhookHMAC(secret, b),
				}
			},
			wantStatus: http.StatusOK,
			wantReason: "self_comment",
		},
		{
			name: "self comment from buckbot[bot] ignored",
			body: githubPRCommentPayload(42, 103, "BuckBot[bot]", "Thanks for asking @buckbot", true),
			headers: func(b []byte) map[string]string {
				return map[string]string{
					"X-GitHub-Event":      "issue_comment",
					"X-GitHub-Delivery":   "c-4",
					"X-Hub-Signature-256": "sha256=" + signWebhookHMAC(secret, b),
				}
			},
			wantStatus: http.StatusOK,
			wantReason: "self_comment",
		},
		{
			name: "self comment with buckbot marker ignored",
			body: githubPRCommentPayload(42, 104, "ci-automation", "<!-- buckbot-reply:1 --> @buckbot status", true),
			headers: func(b []byte) map[string]string {
				return map[string]string{
					"X-GitHub-Event":      "issue_comment",
					"X-GitHub-Delivery":   "c-5",
					"X-Hub-Signature-256": "sha256=" + signWebhookHMAC(secret, b),
				}
			},
			wantStatus: http.StatusOK,
			wantReason: "self_comment",
		},
		{
			name: "mention only inside code block ignored",
			body: githubPRCommentPayload(42, 105, "bob", "Example:\n```\n@buckbot test\n```\nAlso `@buckbot` inline.", true),
			headers: func(b []byte) map[string]string {
				return map[string]string{
					"X-GitHub-Event":      "issue_comment",
					"X-GitHub-Delivery":   "c-6",
					"X-Hub-Signature-256": "sha256=" + signWebhookHMAC(secret, b),
				}
			},
			wantStatus: http.StatusOK,
			wantReason: "no_mention",
		},
		{
			name: "email or partial handle ignored",
			body: githubPRCommentPayload(42, 106, "bob", "Email foo@buckbot.dev or ping @buckbot2", true),
			headers: func(b []byte) map[string]string {
				return map[string]string{
					"X-GitHub-Event":      "issue_comment",
					"X-GitHub-Delivery":   "c-7",
					"X-Hub-Signature-256": "sha256=" + signWebhookHMAC(secret, b),
				}
			},
			wantStatus: http.StatusOK,
			wantReason: "no_mention",
		},
		{
			name: "non-PR issue comment ignored",
			body: githubPRCommentPayload(42, 107, "alice", "@buckbot please review", false),
			headers: func(b []byte) map[string]string {
				return map[string]string{
					"X-GitHub-Event":      "issue_comment",
					"X-GitHub-Delivery":   "c-8",
					"X-Hub-Signature-256": "sha256=" + signWebhookHMAC(secret, b),
				}
			},
			wantStatus: http.StatusOK,
		},
	}

	wantCount := 0
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/webhooks/pr", bytes.NewReader(tc.body))
			for k, v := range tc.headers(tc.body) {
				req.Header.Set(k, v)
			}
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			if rec.Code != tc.wantStatus {
				t.Fatalf("status=%d, want %d; body=%s", rec.Code, tc.wantStatus, rec.Body.String())
			}
			if tc.wantReason != "" && !strings.Contains(rec.Body.String(), tc.wantReason) {
				t.Fatalf("expected reason %q in body %s", tc.wantReason, rec.Body.String())
			}
			handler.Wait()
			if tc.wantDispatch {
				wantCount++
			}
			if got := len(responder.snapshot()); got != wantCount {
				t.Fatalf("responder calls=%d, want %d", got, wantCount)
			}
		})
	}
}

func TestPRWebhook_ConcurrencyBoundsBackpressureAndPanicRecovery(t *testing.T) {
	const secret = "conc-secret"
	verifier, err := NewHMACWebhookVerifier(secret)
	if err != nil {
		t.Fatalf("NewHMACWebhookVerifier: %v", err)
	}

	var active atomic.Int32
	var maxActive atomic.Int32
	started := make(chan struct{}, 8)
	release := make(chan struct{})

	reviewer := &stubPRReviewTrigger{
		fn: func(_ context.Context, req PRReviewRequest) error {
			cur := active.Add(1)
			for {
				prev := maxActive.Load()
				if cur <= prev || maxActive.CompareAndSwap(prev, cur) {
					break
				}
			}
			started <- struct{}{}
			if req.PRNumber == 999 {
				active.Add(-1)
				panic("simulated worker panic")
			}
			<-release
			active.Add(-1)
			return nil
		},
	}

	handler, err := NewPRWebhookHandler(
		verifier,
		reviewer,
		nil,
		WithWebhookConcurrency(2),
		WithWebhookQueueSize(2),
		WithWebhookLogger(discardLogger()),
	)
	if err != nil {
		t.Fatalf("NewPRWebhookHandler: %v", err)
	}
	t.Cleanup(handler.Close)

	send := func(id string, pr int) *httptest.ResponseRecorder {
		body := githubPRPayload("synchronize", pr, fmt.Sprintf("sha-%d", pr), false)
		req := httptest.NewRequest(http.MethodPost, "/webhooks/pr", bytes.NewReader(body))
		req.Header.Set("X-GitHub-Event", "pull_request")
		req.Header.Set("X-GitHub-Delivery", id)
		req.Header.Set("X-Hub-Signature-256", "sha256="+signWebhookHMAC(secret, body))
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}

	// Fill 2 active worker slots first and wait for both to start executing.
	for i := 1; i <= 2; i++ {
		if rec := send(fmt.Sprintf("slot-%d", i), i); rec.Code != http.StatusAccepted {
			t.Fatalf("slot %d status=%d, want 202", i, rec.Code)
		}
		<-started
	}

	// Fill 2 queued slots.
	for i := 3; i <= 4; i++ {
		if rec := send(fmt.Sprintf("queue-%d", i), i); rec.Code != http.StatusAccepted {
			t.Fatalf("queue %d status=%d, want 202", i, rec.Code)
		}
	}

	// 5th request overflows bounded queue -> 503 Service Unavailable (and delivery ID released).
	overflow := send("overflow-5", 5)
	if overflow.Code != http.StatusServiceUnavailable {
		t.Fatalf("overflow status=%d, want 503; body=%s", overflow.Code, overflow.Body.String())
	}
	if overflow.Header().Get("Retry-After") == "" {
		t.Fatal("expected Retry-After header on 503 overload")
	}

	// Release blocked workers and wait for all 4 accepted jobs to drain.
	close(release)
	handler.Wait()

	if got := maxActive.Load(); got > 2 {
		t.Fatalf("max concurrent workers = %d, exceeded bound 2", got)
	}
	if got := len(reviewer.snapshot()); got != 4 {
		t.Fatalf("completed reviews = %d, want 4", got)
	}

	// Retrying the previously rejected delivery ID must succeed because it was unmarked on 503.
	if rec := send("overflow-5", 5); rec.Code != http.StatusAccepted {
		t.Fatalf("retry of overflow-5 status=%d, want 202; body=%s", rec.Code, rec.Body.String())
	}
	// Trigger a panicking job followed by a normal job to prove panic recovery preserves workers.
	if rec := send("panic-job", 999); rec.Code != http.StatusAccepted {
		t.Fatalf("panic job status=%d, want 202", rec.Code)
	}
	if rec := send("after-panic", 6); rec.Code != http.StatusAccepted {
		t.Fatalf("after-panic job status=%d, want 202", rec.Code)
	}
	handler.Wait()

	if got := len(reviewer.snapshot()); got != 7 {
		t.Fatalf("total triggered reviews = %d, want 7", got)
	}
}
