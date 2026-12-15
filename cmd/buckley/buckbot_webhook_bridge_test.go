package main

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"m31labs.dev/buckley/pkg/embeddings"
	"m31labs.dev/buckley/pkg/forge"
	"m31labs.dev/buckley/pkg/reviewstate"
)

// buckbotWebhookFakeClient records forge calls for bridge assertions.
type buckbotWebhookFakeClient struct {
	mu        sync.Mutex
	kind      forge.Kind
	comments  []forge.Comment
	listErr   error
	postErr   error
	statusErr error

	listRefs    []forge.PRRef
	posted      []buckbotWebhookPostedComment
	statuses    []buckbotWebhookRecordedStatus
	reviewPosts int
}

type buckbotWebhookPostedComment struct {
	ref  forge.PRRef
	body string
}

type buckbotWebhookRecordedStatus struct {
	ref    forge.PRRef
	sha    string
	status forge.CommitStatus
}

var _ forge.Client = (*buckbotWebhookFakeClient)(nil)

func (c *buckbotWebhookFakeClient) Kind() forge.Kind {
	if c.kind != "" {
		return c.kind
	}
	return forge.KindGitHub
}

func (c *buckbotWebhookFakeClient) GetPR(_ context.Context, ref forge.PRRef) (*forge.PullRequest, error) {
	return &forge.PullRequest{Ref: ref}, nil
}

func (c *buckbotWebhookFakeClient) ListComments(_ context.Context, ref forge.PRRef) ([]forge.Comment, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.listRefs = append(c.listRefs, ref)
	out := make([]forge.Comment, len(c.comments))
	copy(out, c.comments)
	return out, c.listErr
}

func (c *buckbotWebhookFakeClient) PostReview(_ context.Context, _ forge.PRRef, _ forge.ReviewSubmission) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.reviewPosts++
	return "review-bridge-1", nil
}

func (c *buckbotWebhookFakeClient) PostComment(_ context.Context, ref forge.PRRef, body string) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.postErr != nil {
		return "", c.postErr
	}
	c.posted = append(c.posted, buckbotWebhookPostedComment{ref: ref, body: body})
	return "comment-bridge-1", nil
}

func (c *buckbotWebhookFakeClient) UpdateComment(_ context.Context, _ forge.PRRef, _, _ string) error {
	return nil
}

func (c *buckbotWebhookFakeClient) SetCommitStatus(_ context.Context, ref forge.PRRef, sha string, status forge.CommitStatus) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.statuses = append(c.statuses, buckbotWebhookRecordedStatus{ref: ref, sha: sha, status: status})
	return c.statusErr
}

func (c *buckbotWebhookFakeClient) postedBodies() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]string, 0, len(c.posted))
	for _, p := range c.posted {
		out = append(out, p.body)
	}
	return out
}

func (c *buckbotWebhookFakeClient) recordedStatuses() []buckbotWebhookRecordedStatus {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]buckbotWebhookRecordedStatus, len(c.statuses))
	copy(out, c.statuses)
	return out
}

// newBuckbotWebhookTestStore isolates the review DB path via env and opens a
// store there, registering cleanup.
func newBuckbotWebhookTestStore(t *testing.T) *reviewstate.Store {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "reviews.db")
	t.Setenv("BUCKLEY_REVIEW_DB_PATH", dbPath)
	store, err := reviewstate.Open(dbPath)
	if err != nil {
		t.Fatalf("reviewstate.Open(%q): %v", dbPath, err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store
}

const buckbotWebhookTestRepo = "acme/buckley"
const buckbotWebhookTestHeadSHA = "abc123def4567890"

func seedBuckbotWebhookReview(t *testing.T, store *reviewstate.Store) {
	t.Helper()
	seedTime := time.Date(2024, 5, 6, 12, 0, 0, 0, time.UTC)
	err := store.SaveReview(context.Background(), reviewstate.ReviewRecord{
		ID:                 "rev-webhook-1",
		Repository:         buckbotWebhookTestRepo,
		Forge:              "github",
		PRNumber:           42,
		BaseSHA:            "base000111",
		HeadSHA:            buckbotWebhookTestHeadSHA,
		Depth:              "balanced",
		Model:              "codex/auto",
		Verdict:            "CHANGES_REQUESTED",
		ConfidenceScore:    0.87,
		Summary:            "Auth bypass and cache race found.",
		VerificationStatus: "PASS",
		CreatedAt:          seedTime,
	}, []reviewstate.Finding{
		{ID: "finding-1", ReviewID: "rev-webhook-1", Repository: buckbotWebhookTestRepo, PRNumber: 42, Path: "pkg/auth/token.go", Line: 10, Severity: "critical", Category: "security", Title: "Auth token check always passes", Body: "Token comparison is hard-coded true.", Status: reviewstate.FindingStatusOpen, CreatedAt: seedTime, UpdatedAt: seedTime},
		{ID: "finding-2", ReviewID: "rev-webhook-1", Repository: buckbotWebhookTestRepo, PRNumber: 42, Path: "pkg/cache/store.go", Line: 22, Severity: "major", Category: "concurrency", Title: "Unsynchronized cache map access", Body: "Map is mutated without a lock.", Status: reviewstate.FindingStatusOpen, CreatedAt: seedTime, UpdatedAt: seedTime},
	})
	if err != nil {
		t.Fatalf("seed SaveReview: %v", err)
	}
}

func TestBuckbotWebhookBridge_TriggerReviewDryRunSkipsRunnerAndStatuses(t *testing.T) {
	t.Setenv("BUCKLEY_REVIEW_DB_PATH", filepath.Join(t.TempDir(), "reviews.db"))
	client := &buckbotWebhookFakeClient{}
	var runCalls atomic.Int32
	bridge := buckbotPRWebhookBridge{
		DryRun:      true,
		Post:        true,
		Forge:       forge.KindGitHub,
		ForgeClient: client,
		RunReviewPR: func(_ context.Context, _ []string) error {
			runCalls.Add(1)
			return nil
		},
	}
	err := bridge.TriggerReview(context.Background(), PRReviewRequest{
		Forge: "github", Repository: buckbotWebhookTestRepo, PRNumber: 42, HeadSHA: buckbotWebhookTestHeadSHA, DeliveryID: "d-1",
	})
	if err != nil {
		t.Fatalf("TriggerReview dry run: %v", err)
	}
	if runCalls.Load() != 0 {
		t.Fatalf("dry run invoked runner %d times, want 0", runCalls.Load())
	}
	if got := client.recordedStatuses(); len(got) != 0 {
		t.Fatalf("dry run posted statuses %+v, want none", got)
	}
	if got := client.postedBodies(); len(got) != 0 {
		t.Fatalf("dry run posted comments %v, want none", got)
	}
}

func TestBuckbotWebhookBridge_TriggerReviewSuccessPostsPendingAndSuccessWithArgs(t *testing.T) {
	t.Setenv("BUCKLEY_REVIEW_DB_PATH", filepath.Join(t.TempDir(), "reviews.db"))
	client := &buckbotWebhookFakeClient{}
	var captured []string
	bridge := buckbotPRWebhookBridge{
		Forge:       forge.KindGitHub,
		Post:        true,
		Model:       "codex/auto",
		Depth:       "balanced",
		ForgeClient: client,
		RunReviewPR: func(_ context.Context, args []string) error {
			captured = append([]string(nil), args...)
			return nil
		},
	}
	err := bridge.TriggerReview(context.Background(), PRReviewRequest{
		Forge: "github", Repository: buckbotWebhookTestRepo, PRNumber: 42, HeadSHA: buckbotWebhookTestHeadSHA,
	})
	if err != nil {
		t.Fatalf("TriggerReview: %v", err)
	}
	wantArgs := []string{"acme/buckley#42", "--forge", "github", "--post", "--model", "codex/auto", "--depth", "balanced"}
	if strings.Join(captured, "|") != strings.Join(wantArgs, "|") {
		t.Fatalf("runner args = %q, want %q", captured, wantArgs)
	}
	statuses := client.recordedStatuses()
	if len(statuses) != 2 {
		t.Fatalf("statuses = %+v, want pending+success", statuses)
	}
	wantRef := forge.PRRef{Owner: "acme", Repo: "buckley", Number: 42}
	for i, wantState := range []string{forge.CommitStatePending, forge.CommitStateSuccess} {
		if statuses[i].ref != wantRef || statuses[i].sha != buckbotWebhookTestHeadSHA {
			t.Fatalf("statuses[%d] ref/sha = %+v/%q, want %+v/%q", i, statuses[i].ref, statuses[i].sha, wantRef, buckbotWebhookTestHeadSHA)
		}
		if statuses[i].status.State != wantState || statuses[i].status.Context != "buckbot/review" {
			t.Fatalf("statuses[%d].status = %+v, want state %q context buckbot/review", i, statuses[i].status, wantState)
		}
	}
}

func TestBuckbotWebhookBridge_TriggerReviewFailurePostsPendingAndFailure(t *testing.T) {
	t.Setenv("BUCKLEY_REVIEW_DB_PATH", filepath.Join(t.TempDir(), "reviews.db"))
	sentinel := errors.New("runner exploded")
	client := &buckbotWebhookFakeClient{}
	bridge := buckbotPRWebhookBridge{
		ForgeClient: client,
		RunReviewPR: func(_ context.Context, _ []string) error { return sentinel },
	}
	err := bridge.TriggerReview(context.Background(), PRReviewRequest{
		Repository: buckbotWebhookTestRepo, PRNumber: 42, HeadSHA: buckbotWebhookTestHeadSHA,
	})
	if !errors.Is(err, sentinel) {
		t.Fatalf("TriggerReview error = %v, want sentinel", err)
	}
	statuses := client.recordedStatuses()
	if len(statuses) != 2 {
		t.Fatalf("statuses = %+v, want pending+failure", statuses)
	}
	if statuses[0].status.State != forge.CommitStatePending || statuses[1].status.State != forge.CommitStateFailure {
		t.Fatalf("status states = %q, %q, want pending, failure", statuses[0].status.State, statuses[1].status.State)
	}
	if !strings.Contains(statuses[1].status.Description, "runner exploded") {
		t.Fatalf("failure description = %q, want runner error text", statuses[1].status.Description)
	}
}

func TestBuckbotWebhookBridge_TriggerReviewNilRunnerReturnsClearError(t *testing.T) {
	t.Setenv("BUCKLEY_REVIEW_DB_PATH", filepath.Join(t.TempDir(), "reviews.db"))
	client := &buckbotWebhookFakeClient{}
	bridge := buckbotPRWebhookBridge{ForgeClient: client}
	err := bridge.TriggerReview(context.Background(), PRReviewRequest{
		Repository: buckbotWebhookTestRepo, PRNumber: 42, HeadSHA: buckbotWebhookTestHeadSHA,
	})
	if err == nil || !strings.Contains(err.Error(), "RunReviewPR is not configured") {
		t.Fatalf("TriggerReview nil runner error = %v, want clear not-configured error", err)
	}
	statuses := client.recordedStatuses()
	if len(statuses) != 2 || statuses[1].status.State != forge.CommitStateFailure {
		t.Fatalf("statuses = %+v, want pending+failure around clear error", statuses)
	}
}

func TestBuckbotWebhookBridge_TriggerReviewOmitsOptionalFlagsAndUsesRequestForge(t *testing.T) {
	t.Setenv("BUCKLEY_REVIEW_DB_PATH", filepath.Join(t.TempDir(), "reviews.db"))
	client := &buckbotWebhookFakeClient{}
	var calls [][]string
	bridge := buckbotPRWebhookBridge{
		ForgeClient: client,
		RunReviewPR: func(_ context.Context, args []string) error {
			calls = append(calls, append([]string(nil), args...))
			return nil
		},
	}
	// No forge anywhere, no head SHA: only the target, no statuses.
	if err := bridge.TriggerReview(context.Background(), PRReviewRequest{Repository: buckbotWebhookTestRepo, PRNumber: 7}); err != nil {
		t.Fatalf("TriggerReview minimal: %v", err)
	}
	// Bridge Forge empty falls back to the request forge.
	if err := bridge.TriggerReview(context.Background(), PRReviewRequest{Forge: "gitlab", Repository: buckbotWebhookTestRepo, PRNumber: 8}); err != nil {
		t.Fatalf("TriggerReview request forge: %v", err)
	}
	if len(calls) != 2 {
		t.Fatalf("runner calls = %d, want 2 (%v)", len(calls), calls)
	}
	if len(calls[0]) != 1 || calls[0][0] != "acme/buckley#7" {
		t.Fatalf("minimal args = %v, want only target", calls[0])
	}
	if strings.Join(calls[1], "|") != "acme/buckley#8|--forge|gitlab" {
		t.Fatalf("request-forge args = %v, want target plus --forge gitlab", calls[1])
	}
	if got := client.recordedStatuses(); len(got) != 0 {
		t.Fatalf("statuses without head SHA = %+v, want none", got)
	}
}

func TestBuckbotWebhookBridge_TriggerReviewValidation(t *testing.T) {
	t.Setenv("BUCKLEY_REVIEW_DB_PATH", filepath.Join(t.TempDir(), "reviews.db"))
	var runCalls atomic.Int32
	bridge := buckbotPRWebhookBridge{
		RunReviewPR: func(_ context.Context, _ []string) error { runCalls.Add(1); return nil },
	}
	for _, req := range []PRReviewRequest{
		{Repository: "", PRNumber: 42},
		{Repository: buckbotWebhookTestRepo, PRNumber: 0},
		{Repository: "  ", PRNumber: -3},
	} {
		if err := bridge.TriggerReview(context.Background(), req); err == nil {
			t.Fatalf("TriggerReview(%+v) error = nil, want validation error", req)
		}
	}
	if runCalls.Load() != 0 {
		t.Fatalf("invalid requests invoked runner %d times, want 0", runCalls.Load())
	}
}

func TestBuckbotWebhookBridge_TriggerReviewConcurrentUse(t *testing.T) {
	t.Setenv("BUCKLEY_REVIEW_DB_PATH", filepath.Join(t.TempDir(), "reviews.db"))
	client := &buckbotWebhookFakeClient{}
	var runCalls atomic.Int32
	bridge := buckbotPRWebhookBridge{
		Forge:       forge.KindGitHub,
		ForgeClient: client,
		RunReviewPR: func(_ context.Context, _ []string) error { runCalls.Add(1); return nil },
	}
	const workers = 8
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs <- bridge.TriggerReview(context.Background(), PRReviewRequest{
				Repository: buckbotWebhookTestRepo, PRNumber: 42, HeadSHA: buckbotWebhookTestHeadSHA,
			})
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent TriggerReview: %v", err)
		}
	}
	if runCalls.Load() != workers {
		t.Fatalf("runner calls = %d, want %d", runCalls.Load(), workers)
	}
	if got := len(client.recordedStatuses()); got != 2*workers {
		t.Fatalf("statuses = %d, want %d (pending+success per call)", got, 2*workers)
	}
}

func TestBuckbotWebhookBridge_RespondToCommentQuestionPostsGroundedReply(t *testing.T) {
	store := newBuckbotWebhookTestStore(t)
	seedBuckbotWebhookReview(t, store)
	client := &buckbotWebhookFakeClient{}
	var gotPrompt string
	bridge := buckbotPRWebhookBridge{
		Post:        true,
		Store:       store,
		ForgeClient: client,
		AnswerQA: func(_ context.Context, prompt string) (string, error) {
			gotPrompt = prompt
			return "cache.go is flagged because the map is mutated without a lock (finding-2).", nil
		},
	}
	err := bridge.RespondToComment(context.Background(), PRCommentRequest{
		Forge: "github", Repository: buckbotWebhookTestRepo, PRNumber: 42,
		CommentID: "comment-99", CommentBody: "@buckbot why is cache.go flagged?",
	})
	if err != nil {
		t.Fatalf("RespondToComment question: %v", err)
	}
	if !strings.Contains(gotPrompt, "Auth token check always passes") || !strings.Contains(gotPrompt, buckbotWebhookTestHeadSHA) {
		t.Fatalf("AnswerQA prompt missing grounded review context:\n%s", gotPrompt)
	}
	posted := client.postedBodies()
	if len(posted) != 1 {
		t.Fatalf("posted comments = %v, want exactly 1", posted)
	}
	if !reviewstate.HasReplyMarker(posted, "comment-99") {
		t.Fatalf("posted reply missing idempotency marker for comment-99: %q", posted[0])
	}
	if !strings.Contains(posted[0], "finding-2") {
		t.Fatalf("posted reply missing answer: %q", posted[0])
	}
	if len(client.listRefs) != 1 || client.listRefs[0] != (forge.PRRef{Owner: "acme", Repo: "buckley", Number: 42}) {
		t.Fatalf("ListComments refs = %+v, want acme/buckley#42", client.listRefs)
	}
}

func TestBuckbotWebhookBridge_RespondToCommentExplainUsesAnswerQA(t *testing.T) {
	store := newBuckbotWebhookTestStore(t)
	seedBuckbotWebhookReview(t, store)
	client := &buckbotWebhookFakeClient{}
	var gotPrompt string
	bridge := buckbotPRWebhookBridge{
		Post: true, Store: store, ForgeClient: client,
		AnswerQA: func(_ context.Context, prompt string) (string, error) {
			gotPrompt = prompt
			return "finding-1 covers the auth token check.", nil
		},
	}
	err := bridge.RespondToComment(context.Background(), PRCommentRequest{
		Repository: buckbotWebhookTestRepo, PRNumber: 42, CommentID: "c-explain",
		CommentBody: "/buckbot explain finding-1",
	})
	if err != nil {
		t.Fatalf("RespondToComment explain: %v", err)
	}
	if !strings.Contains(gotPrompt, "Command: `explain`") {
		t.Fatalf("explain prompt missing command:\n%s", gotPrompt)
	}
	posted := client.postedBodies()
	if len(posted) != 1 || !reviewstate.HasReplyMarker(posted, "c-explain") || !strings.Contains(posted[0], "finding-1 covers") {
		t.Fatalf("posted = %v, want one marked explain reply", posted)
	}
}

func TestBuckbotWebhookBridge_RespondToCommentSkipsWhenMarkerAlreadyPosted(t *testing.T) {
	store := newBuckbotWebhookTestStore(t)
	seedBuckbotWebhookReview(t, store)
	client := &buckbotWebhookFakeClient{
		comments: []forge.Comment{{ID: "x", Body: reviewstate.FormatThreadReply("comment-99", "already answered")}},
	}
	var qaCalls atomic.Int32
	bridge := buckbotPRWebhookBridge{
		Post: true, Store: store, ForgeClient: client,
		AnswerQA: func(_ context.Context, _ string) (string, error) { qaCalls.Add(1); return "duplicate", nil },
	}
	err := bridge.RespondToComment(context.Background(), PRCommentRequest{
		Repository: buckbotWebhookTestRepo, PRNumber: 42, CommentID: "comment-99",
		CommentBody: "@buckbot why is cache.go flagged?",
	})
	if err != nil {
		t.Fatalf("RespondToComment idempotent skip: %v", err)
	}
	if qaCalls.Load() != 0 {
		t.Fatalf("AnswerQA calls = %d, want 0 on idempotent skip", qaCalls.Load())
	}
	if got := client.postedBodies(); len(got) != 0 {
		t.Fatalf("posted = %v, want none on idempotent skip", got)
	}
}

func TestBuckbotWebhookBridge_RespondToCommentNoMentionIsIgnored(t *testing.T) {
	store := newBuckbotWebhookTestStore(t)
	seedBuckbotWebhookReview(t, store)
	client := &buckbotWebhookFakeClient{}
	var qaCalls atomic.Int32
	bridge := buckbotPRWebhookBridge{
		Post: true, Store: store, ForgeClient: client,
		AnswerQA: func(_ context.Context, _ string) (string, error) { qaCalls.Add(1); return "x", nil },
	}
	err := bridge.RespondToComment(context.Background(), PRCommentRequest{
		Repository: buckbotWebhookTestRepo, PRNumber: 42, CommentID: "c-plain",
		CommentBody: "just a regular comment without talking to the bot",
	})
	if err != nil {
		t.Fatalf("RespondToComment no mention: %v", err)
	}
	if qaCalls.Load() != 0 || len(client.postedBodies()) != 0 {
		t.Fatalf("no-mention comment triggered Q&A/post: calls=%d posted=%v", qaCalls.Load(), client.postedBodies())
	}
}

func TestBuckbotWebhookBridge_RespondToCommentQuestionFallbackWithoutAnswerQA(t *testing.T) {
	store := newBuckbotWebhookTestStore(t)
	seedBuckbotWebhookReview(t, store)
	client := &buckbotWebhookFakeClient{}
	bridge := buckbotPRWebhookBridge{Post: true, Store: store, ForgeClient: client}
	err := bridge.RespondToComment(context.Background(), PRCommentRequest{
		Repository: buckbotWebhookTestRepo, PRNumber: 42, CommentID: "c-fallback",
		CommentBody: "@buckbot what happens next?",
	})
	if err != nil {
		t.Fatalf("RespondToComment fallback: %v", err)
	}
	posted := client.postedBodies()
	if len(posted) != 1 {
		t.Fatalf("posted = %v, want fallback reply", posted)
	}
	lower := strings.ToLower(posted[0])
	if !reviewstate.HasReplyMarker(posted, "c-fallback") || !strings.Contains(lower, "no q&a model is configured") {
		t.Fatalf("fallback reply = %q, want marker + not-configured text", posted[0])
	}
	if !strings.Contains(posted[0], "what happens next?") {
		t.Fatalf("fallback reply missing question: %q", posted[0])
	}
}

func TestBuckbotWebhookBridge_RespondToCommentStatusIsDeterministic(t *testing.T) {
	store := newBuckbotWebhookTestStore(t)
	seedBuckbotWebhookReview(t, store)
	client := &buckbotWebhookFakeClient{}
	var qaCalls atomic.Int32
	bridge := buckbotPRWebhookBridge{
		Post: true, Store: store, ForgeClient: client,
		AnswerQA: func(_ context.Context, _ string) (string, error) { qaCalls.Add(1); return "should not happen", nil },
	}
	err := bridge.RespondToComment(context.Background(), PRCommentRequest{
		Repository: buckbotWebhookTestRepo, PRNumber: 42, CommentID: "c-status",
		CommentBody: "/buckbot status",
	})
	if err != nil {
		t.Fatalf("RespondToComment status: %v", err)
	}
	if qaCalls.Load() != 0 {
		t.Fatalf("status command called AnswerQA %d times, want 0 (0-LLM-token path)", qaCalls.Load())
	}
	posted := client.postedBodies()
	if len(posted) != 1 {
		t.Fatalf("posted = %v, want status reply", posted)
	}
	for _, want := range []string{"CHANGES_REQUESTED", buckbotWebhookTestHeadSHA, "Verification: PASS", "Open findings: 2", "rev-webhook-1"} {
		if !strings.Contains(posted[0], want) {
			t.Fatalf("status reply missing %q:\n%s", want, posted[0])
		}
	}
	if !reviewstate.HasReplyMarker(posted, "c-status") {
		t.Fatalf("status reply missing marker: %q", posted[0])
	}
}

func TestBuckbotWebhookBridge_RespondToCommentStatusWithoutPriorReview(t *testing.T) {
	store := newBuckbotWebhookTestStore(t)
	client := &buckbotWebhookFakeClient{}
	bridge := buckbotPRWebhookBridge{Post: true, Store: store, ForgeClient: client}
	err := bridge.RespondToComment(context.Background(), PRCommentRequest{
		Repository: buckbotWebhookTestRepo, PRNumber: 42, CommentID: "c-nostatus",
		CommentBody: "/buckbot status",
	})
	if err != nil {
		t.Fatalf("RespondToComment status without review: %v", err)
	}
	posted := client.postedBodies()
	if len(posted) != 1 || !strings.Contains(posted[0], "No stored review") {
		t.Fatalf("posted = %v, want no-stored-review status", posted)
	}
}

func TestBuckbotWebhookBridge_RespondToCommentDismissTriagesFinding(t *testing.T) {
	store := newBuckbotWebhookTestStore(t)
	seedBuckbotWebhookReview(t, store)
	mem, err := openBuckbotReviewMemory(store)
	if err != nil {
		t.Fatalf("openBuckbotReviewMemory: %v", err)
	}
	client := &buckbotWebhookFakeClient{}
	bridge := buckbotPRWebhookBridge{Post: true, Store: store, Memory: mem, ForgeClient: client}
	err = bridge.RespondToComment(context.Background(), PRCommentRequest{
		Repository: buckbotWebhookTestRepo, PRNumber: 42, CommentID: "c-dismiss",
		CommentBody: "@buckbot dismiss finding-1 token is a test fixture",
	})
	if err != nil {
		t.Fatalf("RespondToComment dismiss: %v", err)
	}
	stored, err := store.GetFinding(context.Background(), "finding-1")
	if err != nil {
		t.Fatalf("GetFinding after dismiss: %v", err)
	}
	if stored.Status != reviewstate.FindingStatusDismissed {
		t.Fatalf("finding-1 status = %q, want dismissed", stored.Status)
	}
	posted := client.postedBodies()
	if len(posted) != 1 || !reviewstate.HasReplyMarker(posted, "c-dismiss") {
		t.Fatalf("posted = %v, want marked dismiss confirmation", posted)
	}
	if !strings.Contains(strings.ToLower(posted[0]), "dismissed finding `finding-1`") {
		t.Fatalf("dismiss reply = %q, want confirmation naming finding-1", posted[0])
	}
	matches, err := mem.RecallSimilar(context.Background(), buckbotWebhookTestRepo, "auth token check always passes", 5)
	if err != nil {
		t.Fatalf("RecallSimilar after dismiss: %v", err)
	}
	found := false
	for _, m := range matches {
		if m.Entry.ID == "finding-1" && m.IsFalsePositive {
			found = true
		}
	}
	if !found {
		t.Fatalf("dismissed finding not recorded as false positive in memory: %+v", matches)
	}
}

func TestBuckbotWebhookBridge_RespondToCommentConfirmTriagesFinding(t *testing.T) {
	store := newBuckbotWebhookTestStore(t)
	seedBuckbotWebhookReview(t, store)
	mem, err := openBuckbotReviewMemory(store)
	if err != nil {
		t.Fatalf("openBuckbotReviewMemory: %v", err)
	}
	client := &buckbotWebhookFakeClient{}
	bridge := buckbotPRWebhookBridge{Post: true, Store: store, Memory: mem, ForgeClient: client}
	err = bridge.RespondToComment(context.Background(), PRCommentRequest{
		Repository: buckbotWebhookTestRepo, PRNumber: 42, CommentID: "c-confirm",
		CommentBody: "@buckbot confirm finding-2 verified race in production",
	})
	if err != nil {
		t.Fatalf("RespondToComment confirm: %v", err)
	}
	stored, err := store.GetFinding(context.Background(), "finding-2")
	if err != nil {
		t.Fatalf("GetFinding after confirm: %v", err)
	}
	if stored.Status != reviewstate.FindingStatusOpen {
		t.Fatalf("finding-2 status = %q, want still open after confirm", stored.Status)
	}
	posted := client.postedBodies()
	if len(posted) != 1 || !strings.Contains(strings.ToLower(posted[0]), "confirmed finding `finding-2`") {
		t.Fatalf("posted = %v, want confirmation of finding-2", posted)
	}
	matches, err := mem.RecallSimilar(context.Background(), buckbotWebhookTestRepo, "unsynchronized cache map access", 5)
	if err != nil {
		t.Fatalf("RecallSimilar after confirm: %v", err)
	}
	found := false
	for _, m := range matches {
		if m.Entry.ID == "finding-2" && m.Entry.Outcome == embeddings.ReviewOutcomeConfirmed {
			found = true
		}
	}
	if !found {
		t.Fatalf("confirmed finding not recorded in memory: %+v", matches)
	}
}

func TestBuckbotWebhookBridge_RespondToCommentTriageUnknownFinding(t *testing.T) {
	store := newBuckbotWebhookTestStore(t)
	seedBuckbotWebhookReview(t, store)
	client := &buckbotWebhookFakeClient{}
	bridge := buckbotPRWebhookBridge{Post: true, Store: store, ForgeClient: client}
	err := bridge.RespondToComment(context.Background(), PRCommentRequest{
		Repository: buckbotWebhookTestRepo, PRNumber: 42, CommentID: "c-unknown-dismiss",
		CommentBody: "@buckbot dismiss no-such-finding noise",
	})
	if !errors.Is(err, reviewstate.ErrNotFound) {
		t.Fatalf("RespondToComment unknown dismiss error = %v, want ErrNotFound", err)
	}
	posted := client.postedBodies()
	if len(posted) != 1 || !strings.Contains(posted[0], "no-such-finding") || !strings.Contains(strings.ToLower(posted[0]), "could not dismiss") {
		t.Fatalf("posted = %v, want failure reply naming the finding", posted)
	}
}

func TestBuckbotWebhookBridge_RespondToCommentReviewCommandsTriggerReview(t *testing.T) {
	for _, body := range []string{"/buckbot review", "/buckbot re-review"} {
		t.Run(body, func(t *testing.T) {
			store := newBuckbotWebhookTestStore(t)
			seedBuckbotWebhookReview(t, store)
			client := &buckbotWebhookFakeClient{}
			var captured []string
			bridge := buckbotPRWebhookBridge{
				Post: true, Store: store, ForgeClient: client, Model: "codex/auto",
				RunReviewPR: func(_ context.Context, args []string) error {
					captured = append([]string(nil), args...)
					return nil
				},
			}
			err := bridge.RespondToComment(context.Background(), PRCommentRequest{
				Repository: buckbotWebhookTestRepo, PRNumber: 42, CommentID: "c-review",
				CommentBody: body,
			})
			if err != nil {
				t.Fatalf("RespondToComment(%q): %v", body, err)
			}
			if len(captured) == 0 || captured[0] != "acme/buckley#42" {
				t.Fatalf("runner args = %v, want target first", captured)
			}
			if !strings.Contains(strings.Join(captured, " "), "--model codex/auto") {
				t.Fatalf("runner args = %v, want --model passed through", captured)
			}
			posted := client.postedBodies()
			if len(posted) != 1 || !reviewstate.HasReplyMarker(posted, "c-review") || !strings.Contains(posted[0], "Review triggered for acme/buckley#42") {
				t.Fatalf("posted = %v, want marked review-triggered reply", posted)
			}
		})
	}
}

func TestBuckbotWebhookBridge_RespondToCommentReviewDryRunDoesNotInvokeRunner(t *testing.T) {
	store := newBuckbotWebhookTestStore(t)
	seedBuckbotWebhookReview(t, store)
	client := &buckbotWebhookFakeClient{}
	var runCalls atomic.Int32
	bridge := buckbotPRWebhookBridge{
		Post: true, DryRun: true, Store: store, ForgeClient: client,
		RunReviewPR: func(_ context.Context, _ []string) error { runCalls.Add(1); return nil },
	}
	err := bridge.RespondToComment(context.Background(), PRCommentRequest{
		Repository: buckbotWebhookTestRepo, PRNumber: 42, CommentID: "c-dryreview",
		CommentBody: "/buckbot review",
	})
	if err != nil {
		t.Fatalf("RespondToComment dry-run review: %v", err)
	}
	if runCalls.Load() != 0 {
		t.Fatalf("dry-run review invoked runner %d times, want 0", runCalls.Load())
	}
	posted := client.postedBodies()
	if len(posted) != 1 || !strings.Contains(strings.ToLower(posted[0]), "dry run") {
		t.Fatalf("posted = %v, want dry-run review reply", posted)
	}
}

func TestBuckbotWebhookBridge_RespondToCommentAnswerQAErrorPostsFailure(t *testing.T) {
	store := newBuckbotWebhookTestStore(t)
	seedBuckbotWebhookReview(t, store)
	client := &buckbotWebhookFakeClient{}
	sentinel := errors.New("model unavailable")
	bridge := buckbotPRWebhookBridge{
		Post: true, Store: store, ForgeClient: client,
		AnswerQA: func(_ context.Context, _ string) (string, error) { return "", sentinel },
	}
	err := bridge.RespondToComment(context.Background(), PRCommentRequest{
		Repository: buckbotWebhookTestRepo, PRNumber: 42, CommentID: "c-qerr",
		CommentBody: "@buckbot why is this flagged?",
	})
	if !errors.Is(err, sentinel) {
		t.Fatalf("RespondToComment error = %v, want sentinel", err)
	}
	posted := client.postedBodies()
	if len(posted) != 1 || !strings.Contains(strings.ToLower(posted[0]), "failed to answer") {
		t.Fatalf("posted = %v, want failure reply", posted)
	}
}

func TestBuckbotWebhookBridge_RespondToCommentDoesNotPostWhenPostFalse(t *testing.T) {
	store := newBuckbotWebhookTestStore(t)
	seedBuckbotWebhookReview(t, store)
	client := &buckbotWebhookFakeClient{}
	var qaCalls atomic.Int32
	bridge := buckbotPRWebhookBridge{
		Post: false, Store: store, ForgeClient: client,
		AnswerQA: func(_ context.Context, _ string) (string, error) {
			qaCalls.Add(1)
			return "computed but not posted", nil
		},
	}
	err := bridge.RespondToComment(context.Background(), PRCommentRequest{
		Repository: buckbotWebhookTestRepo, PRNumber: 42, CommentID: "c-nopost",
		CommentBody: "@buckbot why is this flagged?",
	})
	if err != nil {
		t.Fatalf("RespondToComment Post=false: %v", err)
	}
	if qaCalls.Load() != 1 {
		t.Fatalf("AnswerQA calls = %d, want 1", qaCalls.Load())
	}
	if got := client.postedBodies(); len(got) != 0 {
		t.Fatalf("posted = %v, want none when Post=false", got)
	}
}

func TestBuckbotWebhookBridge_RespondToCommentPostErrorPropagates(t *testing.T) {
	store := newBuckbotWebhookTestStore(t)
	seedBuckbotWebhookReview(t, store)
	sentinel := errors.New("post boom")
	client := &buckbotWebhookFakeClient{postErr: sentinel}
	bridge := buckbotPRWebhookBridge{
		Post: true, Store: store, ForgeClient: client,
		AnswerQA: func(_ context.Context, _ string) (string, error) { return "answer", nil },
	}
	err := bridge.RespondToComment(context.Background(), PRCommentRequest{
		Repository: buckbotWebhookTestRepo, PRNumber: 42, CommentID: "c-posterr",
		CommentBody: "@buckbot why is this flagged?",
	})
	if !errors.Is(err, sentinel) {
		t.Fatalf("RespondToComment post error = %v, want sentinel", err)
	}
}

func TestBuckbotWebhookBridge_RespondToCommentListCommentsErrorPropagates(t *testing.T) {
	store := newBuckbotWebhookTestStore(t)
	seedBuckbotWebhookReview(t, store)
	sentinel := errors.New("list boom")
	client := &buckbotWebhookFakeClient{listErr: sentinel}
	var qaCalls atomic.Int32
	bridge := buckbotPRWebhookBridge{
		Post: true, Store: store, ForgeClient: client,
		AnswerQA: func(_ context.Context, _ string) (string, error) { qaCalls.Add(1); return "x", nil },
	}
	err := bridge.RespondToComment(context.Background(), PRCommentRequest{
		Repository: buckbotWebhookTestRepo, PRNumber: 42, CommentID: "c-listerr",
		CommentBody: "@buckbot why is this flagged?",
	})
	if !errors.Is(err, sentinel) {
		t.Fatalf("RespondToComment list error = %v, want sentinel", err)
	}
	if qaCalls.Load() != 0 || len(client.postedBodies()) != 0 {
		t.Fatalf("list error still ran Q&A/posts: calls=%d posted=%v", qaCalls.Load(), client.postedBodies())
	}
}

func TestBuckbotWebhookBridge_RespondToCommentInvalidRefReturnsError(t *testing.T) {
	t.Setenv("BUCKLEY_REVIEW_DB_PATH", filepath.Join(t.TempDir(), "reviews.db"))
	var qaCalls atomic.Int32
	bridge := buckbotPRWebhookBridge{
		AnswerQA: func(_ context.Context, _ string) (string, error) { qaCalls.Add(1); return "x", nil },
	}
	err := bridge.RespondToComment(context.Background(), PRCommentRequest{
		Repository: "", PRNumber: 0, CommentID: "c-bad", CommentBody: "@buckbot hi?",
	})
	if err == nil {
		t.Fatal("RespondToComment invalid ref error = nil, want error")
	}
	if qaCalls.Load() != 0 {
		t.Fatalf("AnswerQA calls = %d, want 0 for invalid ref", qaCalls.Load())
	}
}

func TestBuckbotWebhookBridge_RespondToCommentCustomBotHandle(t *testing.T) {
	store := newBuckbotWebhookTestStore(t)
	seedBuckbotWebhookReview(t, store)
	client := &buckbotWebhookFakeClient{}
	bridge := buckbotPRWebhookBridge{
		Post: true, Store: store, ForgeClient: client, BotHandle: "reviewbot",
		AnswerQA: func(_ context.Context, _ string) (string, error) { return "custom handle answer", nil },
	}
	err := bridge.RespondToComment(context.Background(), PRCommentRequest{
		Repository: buckbotWebhookTestRepo, PRNumber: 42, CommentID: "c-custom",
		CommentBody: "@reviewbot why is this flagged?",
	})
	if err != nil {
		t.Fatalf("RespondToComment custom handle: %v", err)
	}
	posted := client.postedBodies()
	if len(posted) != 1 || !strings.Contains(posted[0], "custom handle answer") {
		t.Fatalf("posted = %v, want custom-handle reply", posted)
	}
}

func TestBuckbotWebhookBridge_TriggerReviewPassesForgeAPIURL(t *testing.T) {
	var captured []string
	bridge := buckbotPRWebhookBridge{
		Forge:       forge.KindForgejo,
		ForgeAPIURL: "  https://forgejo.example.com  ",
		Post:        true,
		RunReviewPR: func(_ context.Context, args []string) error {
			captured = append([]string(nil), args...)
			return nil
		},
	}
	if err := bridge.TriggerReview(context.Background(), PRReviewRequest{
		Forge: "forgejo", Repository: buckbotWebhookTestRepo, PRNumber: 42, HeadSHA: buckbotWebhookTestHeadSHA,
	}); err != nil {
		t.Fatalf("TriggerReview with ForgeAPIURL: %v", err)
	}
	wantArgs := []string{"acme/buckley#42", "--forge", "forgejo", "--forge-api-url", "https://forgejo.example.com", "--post"}
	if strings.Join(captured, "|") != strings.Join(wantArgs, "|") {
		t.Fatalf("runner args = %q, want %q", captured, wantArgs)
	}

	// A blank ForgeAPIURL (after trimming) is omitted entirely.
	captured = nil
	bridge.ForgeAPIURL = "   "
	if err := bridge.TriggerReview(context.Background(), PRReviewRequest{
		Repository: buckbotWebhookTestRepo, PRNumber: 43,
	}); err != nil {
		t.Fatalf("TriggerReview with blank ForgeAPIURL: %v", err)
	}
	for i, arg := range captured {
		if arg == "--forge-api-url" {
			t.Fatalf("blank ForgeAPIURL passed --forge-api-url at %d: %q", i, captured)
		}
	}
	wantBlank := []string{"acme/buckley#43", "--forge", "forgejo", "--post"}
	if strings.Join(captured, "|") != strings.Join(wantBlank, "|") {
		t.Fatalf("blank ForgeAPIURL runner args = %q, want %q", captured, wantBlank)
	}
}
