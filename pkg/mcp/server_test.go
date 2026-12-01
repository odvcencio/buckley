package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"
)

type stubReviewStore struct {
	reviews       []ReviewSummary
	details       map[string]*ReviewDetail
	findings      []FindingRecord
	lastReviewReq ReviewFilter
	lastFindReq   FindingFilter
	err           error
}

func (s *stubReviewStore) ListReviews(_ context.Context, filter ReviewFilter) ([]ReviewSummary, error) {
	s.lastReviewReq = filter
	if s.err != nil {
		return nil, s.err
	}
	out := make([]ReviewSummary, 0, len(s.reviews))
	for _, r := range s.reviews {
		if filter.Repository != "" && r.Repository != filter.Repository {
			continue
		}
		if filter.PRNumber > 0 && r.PRNumber != filter.PRNumber {
			continue
		}
		if filter.Verdict != "" && !strings.EqualFold(r.Verdict, filter.Verdict) {
			continue
		}
		out = append(out, r)
	}
	return out, nil
}

func (s *stubReviewStore) GetReview(_ context.Context, reviewID string) (*ReviewDetail, error) {
	if s.err != nil {
		return nil, s.err
	}
	detail, ok := s.details[reviewID]
	if !ok {
		return nil, ErrNotFound
	}
	return detail, nil
}

func (s *stubReviewStore) ListFindings(_ context.Context, filter FindingFilter) ([]FindingRecord, error) {
	s.lastFindReq = filter
	if s.err != nil {
		return nil, s.err
	}
	out := make([]FindingRecord, 0, len(s.findings))
	for _, f := range s.findings {
		if filter.Repository != "" && f.Repository != filter.Repository {
			continue
		}
		if filter.PRNumber > 0 && f.PRNumber != filter.PRNumber {
			continue
		}
		if filter.Severity != "" && !strings.EqualFold(f.Severity, filter.Severity) {
			continue
		}
		if filter.Path != "" && !strings.Contains(f.Path, filter.Path) {
			continue
		}
		if filter.Status != "" && !strings.EqualFold(f.Status, filter.Status) {
			continue
		}
		out = append(out, f)
	}
	return out, nil
}

type stubRunLedger struct {
	runs map[string]*RunAuditSummary
	err  error
}

func (s *stubRunLedger) GetRunAudit(_ context.Context, runID string) (*RunAuditSummary, error) {
	if s.err != nil {
		return nil, s.err
	}
	audit, ok := s.runs[runID]
	if !ok {
		return nil, ErrNotFound
	}
	return audit, nil
}

type stubEvidenceReader struct {
	blobs map[string]*EvidenceBlob
	err   error
}

func (s *stubEvidenceReader) ReadEvidence(_ context.Context, digest string) (*EvidenceBlob, error) {
	if s.err != nil {
		return nil, s.err
	}
	blob, ok := s.blobs[digest]
	if !ok {
		return nil, ErrNotFound
	}
	return blob, nil
}

func connectInMemoryClient(t *testing.T, srv *Server) *sdkmcp.ClientSession {
	t.Helper()
	ctx := context.Background()
	serverTransport, clientTransport := sdkmcp.NewInMemoryTransports()

	serverSession, err := srv.Connect(ctx, serverTransport)
	if err != nil {
		t.Fatalf("connect server transport: %v", err)
	}
	t.Cleanup(func() { _ = serverSession.Close() })

	client := sdkmcp.NewClient(&sdkmcp.Implementation{Name: "test-client", Version: "1.0.0"}, nil)
	clientSession, err := client.Connect(ctx, clientTransport, nil)
	if err != nil {
		t.Fatalf("connect client transport: %v", err)
	}
	t.Cleanup(func() { _ = clientSession.Close() })
	return clientSession
}

func decodeToolJSON[T any](t *testing.T, res *sdkmcp.CallToolResult) T {
	t.Helper()
	if res == nil {
		t.Fatalf("nil CallToolResult")
	}
	if res.IsError {
		t.Fatalf("unexpected tool error: %+v", res.Content)
	}
	if len(res.Content) == 0 {
		t.Fatalf("empty CallToolResult content")
	}
	textContent, ok := res.Content[0].(*sdkmcp.TextContent)
	if !ok {
		t.Fatalf("expected TextContent, got %T", res.Content[0])
	}
	var out T
	if err := json.Unmarshal([]byte(textContent.Text), &out); err != nil {
		t.Fatalf("unmarshal tool output %q: %v", textContent.Text, err)
	}
	return out
}

func populatedTestServer(t *testing.T) (*Server, *stubReviewStore) {
	t.Helper()
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	ended := now.Add(45 * time.Second)

	reviews := &stubReviewStore{
		reviews: []ReviewSummary{
			{
				ID:                 "rev-1",
				Repository:         "m31labs/buckley",
				Forge:              "github",
				PRNumber:           42,
				HeadSHA:            "abc1234",
				Verdict:            "CHANGES_REQUESTED",
				Confidence:         0.91,
				Summary:            "Found missing bounds check.",
				VerificationStatus: "passed",
				EvidenceDigest:     "ev_abc",
				OpenFindings:       1,
				TotalFindings:      2,
				TokensUsed:         12500,
				CostUSD:            0.042,
				DurationMS:         8100,
				CreatedAt:          now,
			},
			{
				ID:         "rev-2",
				Repository: "m31labs/other",
				PRNumber:   7,
				Verdict:    "APPROVE",
				CreatedAt:  now.Add(-time.Hour),
			},
		},
		details: map[string]*ReviewDetail{
			"rev-1": {
				ID:                 "rev-1",
				Repository:         "m31labs/buckley",
				Forge:              "github",
				PRNumber:           42,
				BaseSHA:            "base000",
				HeadSHA:            "abc1234",
				Model:              "claude-sonnet-4",
				Verdict:            "CHANGES_REQUESTED",
				Confidence:         0.91,
				Summary:            "Found missing bounds check.",
				VerificationStatus: "passed",
				EvidenceDigests:    []string{"ev_abc", "sha256:deadbeef"},
				TokensUsed:         12500,
				CostUSD:            0.042,
				DurationMS:         8100,
				CreatedAt:          now,
				Findings: []FindingRecord{
					{
						ID:         "f-1",
						ReviewID:   "rev-1",
						Repository: "m31labs/buckley",
						PRNumber:   42,
						Path:       "pkg/mcp/server.go",
						Line:       112,
						Severity:   "high",
						Category:   "security",
						Title:      "Unbounded payload read",
						Body:       "Cap request body before reading.",
						Status:     "open",
					},
				},
			},
		},
		findings: []FindingRecord{
			{
				ID:         "f-1",
				ReviewID:   "rev-1",
				Repository: "m31labs/buckley",
				PRNumber:   42,
				Path:       "pkg/mcp/server.go",
				Line:       112,
				Severity:   "high",
				Category:   "security",
				Title:      "Unbounded payload read",
				Status:     "open",
			},
			{
				ID:            "f-2",
				ReviewID:      "rev-1",
				Repository:    "m31labs/buckley",
				PRNumber:      42,
				Path:          "cmd/buckley/mcp_cmd.go",
				Line:          45,
				Severity:      "low",
				Category:      "style",
				Title:         "Minor flag wording",
				Status:        "resolved",
				ResolvedInSHA: "def5678",
			},
		},
	}

	ledger := &stubRunLedger{
		runs: map[string]*RunAuditSummary{
			"run-99": {
				RunID:      "run-99",
				SessionID:  "sess-1",
				AgentID:    "reviewer",
				ModelID:    "claude-sonnet-4",
				ProviderID: "anthropic",
				Status:     "completed",
				StartedAt:  now,
				EndedAt:    &ended,
				StepCount:  4,
				EventCount: 2,
				RecentEvents: []RunAuditEvent{
					{ID: "ev1", Sequence: 1, Type: "run.started", Timestamp: now},
					{ID: "ev2", Sequence: 2, Type: "review.completed", Timestamp: ended, EvidenceIDs: []string{"ev_abc"}},
				},
				EvidenceRefs: []string{"ev_abc"},
			},
		},
	}

	evidenceReader := &stubEvidenceReader{
		blobs: map[string]*EvidenceBlob{
			"ev_abc": {
				ID:        "ev_abc",
				Digest:    "deadbeef",
				Kind:      "test_output",
				MediaType: "text/plain",
				Data: []byte(
					"PASS ok\n" +
						"Authorization: Bearer super_secret_bearer_token_12345\n" +
						"api_key=sk-secret-value-9999\n" +
						"postgres://alice:topsecretpass@db.internal/buckley\n",
				),
			},
			"ev_huge": {
				ID:        "ev_huge",
				Digest:    "huge0000",
				Kind:      "command_output",
				MediaType: "text/plain",
				Data:      bytes.Repeat([]byte("héllo-world! "), 10000), // > 130 KiB multibyte UTF-8
			},
		},
	}

	decisionsPath := filepath.Join(t.TempDir(), "decisions.jsonl")
	lines := []string{
		`{"at":"2026-12-01T10:00:00Z","gate":"review_depth","score":"trivial","raw_score":0.1,"threshold":0.8,"reasoning_before":"high","reasoning_after":"medium","cost":0.001,"probabilities":{"trivial":0.92}}`,
		`not valid json at all`,
		`{"at":"2026-12-01T10:05:00Z","gate":"reasoning_choice","choice":"low","cost":0.002,"probabilities":{"low":0.85}}`,
		`{"at":"2026-12-01T10:10:00Z","gate":"review_depth","error":"Authorization: Bearer leaked-token-xyz"}`,
	}
	if err := os.WriteFile(decisionsPath, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatalf("write decisions log: %v", err)
	}

	srv := NewServer(
		WithReviewStore(reviews),
		WithRunLedger(ledger),
		WithEvidenceReader(evidenceReader),
		WithDecisionLog(NewFileDecisionLogReader(decisionsPath)),
	)
	return srv, reviews
}

func TestServer_RegistersSixReadOnlyTools(t *testing.T) {
	srv, _ := populatedTestServer(t)
	session := connectInMemoryClient(t, srv)

	res, err := session.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}

	expected := map[string]bool{
		"list_reviews":     false,
		"get_review":       false,
		"list_findings":    false,
		"get_run_audit":    false,
		"read_evidence":    false,
		"get_decision_log": false,
	}
	for _, tool := range res.Tools {
		if _, ok := expected[tool.Name]; !ok {
			t.Errorf("unexpected tool registered: %s", tool.Name)
		}
		expected[tool.Name] = true
		if tool.Annotations == nil {
			t.Errorf("tool %s missing annotations", tool.Name)
			continue
		}
		if !tool.Annotations.ReadOnlyHint {
			t.Errorf("tool %s ReadOnlyHint = false, want true", tool.Name)
		}
		if tool.Annotations.DestructiveHint == nil || *tool.Annotations.DestructiveHint {
			t.Errorf("tool %s DestructiveHint should be false", tool.Name)
		}
		if !tool.Annotations.IdempotentHint {
			t.Errorf("tool %s IdempotentHint = false, want true", tool.Name)
		}
	}
	for name, seen := range expected {
		if !seen {
			t.Errorf("expected tool %s not registered", name)
		}
	}
}

func TestServer_AllToolsInMemory(t *testing.T) {
	srv, reviews := populatedTestServer(t)
	session := connectInMemoryClient(t, srv)
	ctx := context.Background()

	t.Run("list_reviews filters and clamps limit", func(t *testing.T) {
		res, err := session.CallTool(ctx, &sdkmcp.CallToolParams{
			Name: "list_reviews",
			Arguments: map[string]any{
				"repository": "m31labs/buckley",
				"pr_number":  42,
				"verdict":    "CHANGES_REQUESTED",
				"limit":      9999,
			},
		})
		if err != nil {
			t.Fatalf("CallTool list_reviews: %v", err)
		}
		out := decodeToolJSON[listReviewsOutput](t, res)
		if !out.Available || out.Count != 1 || len(out.Reviews) != 1 {
			t.Fatalf("unexpected list_reviews output: %+v", out)
		}
		if out.Reviews[0].ID != "rev-1" {
			t.Fatalf("got review %q, want rev-1", out.Reviews[0].ID)
		}
		if reviews.lastReviewReq.Limit != MaxListLimit {
			t.Fatalf("clamped limit = %d, want %d", reviews.lastReviewReq.Limit, MaxListLimit)
		}
	})

	t.Run("get_review returns full details and handles not found", func(t *testing.T) {
		res, err := session.CallTool(ctx, &sdkmcp.CallToolParams{
			Name:      "get_review",
			Arguments: map[string]any{"review_id": "rev-1"},
		})
		if err != nil {
			t.Fatalf("CallTool get_review: %v", err)
		}
		out := decodeToolJSON[getReviewOutput](t, res)
		if !out.Available || !out.Found || out.Review == nil {
			t.Fatalf("unexpected get_review output: %+v", out)
		}
		if out.Review.TokensUsed != 12500 || out.Review.CostUSD != 0.042 || len(out.Review.Findings) != 1 || len(out.Review.EvidenceDigests) != 2 {
			t.Fatalf("unexpected review detail: %+v", out.Review)
		}

		missingRes, err := session.CallTool(ctx, &sdkmcp.CallToolParams{
			Name:      "get_review",
			Arguments: map[string]any{"review_id": "does-not-exist"},
		})
		if err != nil {
			t.Fatalf("CallTool get_review missing: %v", err)
		}
		missingOut := decodeToolJSON[getReviewOutput](t, missingRes)
		if !missingOut.Available || missingOut.Found {
			t.Fatalf("expected available=true found=false, got %+v", missingOut)
		}
	})

	t.Run("list_findings filters by severity path status", func(t *testing.T) {
		res, err := session.CallTool(ctx, &sdkmcp.CallToolParams{
			Name: "list_findings",
			Arguments: map[string]any{
				"repository": "m31labs/buckley",
				"pr_number":  42,
				"severity":   "high",
				"path":       "pkg/mcp",
				"status":     "open",
			},
		})
		if err != nil {
			t.Fatalf("CallTool list_findings: %v", err)
		}
		out := decodeToolJSON[listFindingsOutput](t, res)
		if !out.Available || out.Count != 1 || out.Findings[0].ID != "f-1" {
			t.Fatalf("unexpected list_findings output: %+v", out)
		}
		if reviews.lastFindReq.Limit != DefaultListLimit {
			t.Fatalf("default limit = %d, want %d", reviews.lastFindReq.Limit, DefaultListLimit)
		}
	})

	t.Run("get_run_audit returns metadata steps events and evidence refs", func(t *testing.T) {
		res, err := session.CallTool(ctx, &sdkmcp.CallToolParams{
			Name:      "get_run_audit",
			Arguments: map[string]any{"run_id": "run-99"},
		})
		if err != nil {
			t.Fatalf("CallTool get_run_audit: %v", err)
		}
		out := decodeToolJSON[getRunAuditOutput](t, res)
		if !out.Available || !out.Found || out.Audit == nil {
			t.Fatalf("unexpected get_run_audit output: %+v", out)
		}
		if out.Audit.StepCount != 4 || len(out.Audit.RecentEvents) != 2 || len(out.Audit.EvidenceRefs) != 1 {
			t.Fatalf("unexpected run audit: %+v", out.Audit)
		}
	})

	t.Run("read_evidence redacts credentials", func(t *testing.T) {
		res, err := session.CallTool(ctx, &sdkmcp.CallToolParams{
			Name:      "read_evidence",
			Arguments: map[string]any{"digest": "ev_abc"},
		})
		if err != nil {
			t.Fatalf("CallTool read_evidence: %v", err)
		}
		out := decodeToolJSON[readEvidenceOutput](t, res)
		if !out.Available || !out.Found || out.Truncated {
			t.Fatalf("unexpected read_evidence output: %+v", out)
		}
		for _, leaked := range []string{"super_secret_bearer_token_12345", "sk-secret-value-9999", "topsecretpass"} {
			if strings.Contains(out.Content, leaked) {
				t.Errorf("read_evidence leaked secret %q in content: %s", leaked, out.Content)
			}
		}
		if !strings.Contains(out.Content, "[REDACTED]") {
			t.Errorf("expected [REDACTED] marker in %q", out.Content)
		}
	})

	t.Run("read_evidence enforces 64 KiB bound and valid UTF-8", func(t *testing.T) {
		res, err := session.CallTool(ctx, &sdkmcp.CallToolParams{
			Name:      "read_evidence",
			Arguments: map[string]any{"digest": "ev_huge", "max_bytes": 1024 * 1024},
		})
		if err != nil {
			t.Fatalf("CallTool read_evidence huge: %v", err)
		}
		out := decodeToolJSON[readEvidenceOutput](t, res)
		if !out.Found || !out.Truncated {
			t.Fatalf("expected found=true truncated=true, got %+v", out)
		}
		if len(out.Content) > MaxEvidenceBytes {
			t.Fatalf("content len %d exceeds MaxEvidenceBytes %d", len(out.Content), MaxEvidenceBytes)
		}
		if !utf8.ValidString(out.Content) {
			t.Fatalf("truncated content is not valid UTF-8")
		}
	})

	t.Run("get_decision_log returns entries stats and redacts errors", func(t *testing.T) {
		res, err := session.CallTool(ctx, &sdkmcp.CallToolParams{
			Name:      "get_decision_log",
			Arguments: map[string]any{"limit": 10},
		})
		if err != nil {
			t.Fatalf("CallTool get_decision_log: %v", err)
		}
		out := decodeToolJSON[getDecisionLogOutput](t, res)
		if !out.Available || len(out.Entries) != 3 {
			t.Fatalf("expected 3 valid entries, got %+v", out)
		}
		if out.Stats.TotalEntries != 3 || out.Stats.DowngradeCount != 1 || out.Stats.ErrorCount != 1 {
			t.Fatalf("unexpected stats: %+v", out.Stats)
		}
		if out.Stats.ByGate["review_depth"] != 2 || out.Stats.ByGate["reasoning_choice"] != 1 {
			t.Fatalf("unexpected by_gate stats: %+v", out.Stats.ByGate)
		}
		if strings.Contains(out.Entries[2].Error, "leaked-token-xyz") {
			t.Fatalf("expected decision error to be redacted, got %q", out.Entries[2].Error)
		}
	})
}

func TestServer_MissingStoresGracefulResponses(t *testing.T) {
	srv := NewServer()
	session := connectInMemoryClient(t, srv)
	ctx := context.Background()

	cases := []struct {
		name string
		args map[string]any
	}{
		{name: "list_reviews", args: map[string]any{}},
		{name: "get_review", args: map[string]any{"review_id": "rev-1"}},
		{name: "list_findings", args: map[string]any{}},
		{name: "get_run_audit", args: map[string]any{"run_id": "run-1"}},
		{name: "read_evidence", args: map[string]any{"digest": "ev_1"}},
		{name: "get_decision_log", args: map[string]any{}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res, err := session.CallTool(ctx, &sdkmcp.CallToolParams{
				Name:      tc.name,
				Arguments: tc.args,
			})
			if err != nil {
				t.Fatalf("CallTool %s failed: %v", tc.name, err)
			}
			var payload struct {
				Available bool   `json:"available"`
				Message   string `json:"message"`
			}
			payload = decodeToolJSON[struct {
				Available bool   `json:"available"`
				Message   string `json:"message"`
			}](t, res)
			if payload.Available {
				t.Fatalf("expected available=false when store is nil")
			}
			if payload.Message == "" {
				t.Fatalf("expected explanatory message when store is nil")
			}
		})
	}
}

func TestServer_RequiredArgsAndStoreErrors(t *testing.T) {
	errBoom := errors.New("db unavailable")
	srv := NewServer(
		WithReviewStore(&stubReviewStore{err: errBoom}),
		WithRunLedger(&stubRunLedger{err: errBoom}),
		WithEvidenceReader(&stubEvidenceReader{err: errBoom}),
	)
	session := connectInMemoryClient(t, srv)
	ctx := context.Background()

	errorCalls := []struct {
		name string
		args map[string]any
	}{
		{name: "get_review", args: map[string]any{"review_id": "   "}},
		{name: "get_run_audit", args: map[string]any{"run_id": ""}},
		{name: "read_evidence", args: map[string]any{"digest": ""}},
		{name: "list_reviews", args: map[string]any{}},
		{name: "get_review", args: map[string]any{"review_id": "rev-1"}},
		{name: "get_run_audit", args: map[string]any{"run_id": "run-1"}},
		{name: "read_evidence", args: map[string]any{"digest": "ev_1"}},
	}

	for _, tc := range errorCalls {
		res, err := session.CallTool(ctx, &sdkmcp.CallToolParams{
			Name:      tc.name,
			Arguments: tc.args,
		})
		if err != nil {
			t.Fatalf("CallTool %s returned protocol error: %v", tc.name, err)
		}
		if !res.IsError {
			t.Errorf("expected IsError=true for %s(%v)", tc.name, tc.args)
		}
	}
}

func TestFileDecisionLogReader_MissingFileAndTailLimit(t *testing.T) {
	missingPath := filepath.Join(t.TempDir(), "does-not-exist.jsonl")
	reader := NewFileDecisionLogReader(missingPath)
	entries, err := reader.ReadDecisions(context.Background(), 10)
	if err != nil {
		t.Fatalf("ReadDecisions missing file: %v", err)
	}
	if len(entries) != 0 {
		t.Fatalf("expected empty slice, got %d", len(entries))
	}

	logPath := filepath.Join(t.TempDir(), "decisions.jsonl")
	var buf strings.Builder
	for i := 0; i < 5; i++ {
		buf.WriteString(`{"gate":"review_depth","score":"light","changed_files":` + string(rune('1'+i)) + "}\n")
	}
	if err := os.WriteFile(logPath, []byte(buf.String()), 0o600); err != nil {
		t.Fatalf("write log: %v", err)
	}

	tail, err := NewFileDecisionLogReader(logPath).ReadDecisions(context.Background(), 2)
	if err != nil {
		t.Fatalf("ReadDecisions tail: %v", err)
	}
	if len(tail) != 2 || tail[0].ChangedFiles != 4 || tail[1].ChangedFiles != 5 {
		t.Fatalf("expected last 2 entries (4,5), got %+v", tail)
	}
}

func TestServer_HTTPHandlerStreamableAndGuards(t *testing.T) {
	srv, _ := populatedTestServer(t)
	srvWithSmallBody := NewServer(
		WithReviewStore(srv.reviews),
		WithRunLedger(srv.runLedger),
		WithEvidenceReader(srv.evidence),
		WithDecisionLog(srv.decisions),
		WithMaxHTTPBodyBytes(2048),
	)

	ts := httptest.NewServer(srvWithSmallBody.HTTPHandler())
	defer ts.Close()

	t.Run("streamable HTTP client round-trip", func(t *testing.T) {
		ctx := context.Background()
		client := sdkmcp.NewClient(&sdkmcp.Implementation{Name: "http-test-client", Version: "1.0.0"}, nil)
		transport := &sdkmcp.StreamableClientTransport{
			Endpoint:             ts.URL,
			HTTPClient:           ts.Client(),
			DisableStandaloneSSE: true,
		}
		session, err := client.Connect(ctx, transport, nil)
		if err != nil {
			t.Fatalf("connect streamable HTTP client: %v", err)
		}
		defer func() { _ = session.Close() }()

		tools, err := session.ListTools(ctx, nil)
		if err != nil {
			t.Fatalf("ListTools over HTTP: %v", err)
		}
		if len(tools.Tools) != 6 {
			t.Fatalf("got %d tools over HTTP, want 6", len(tools.Tools))
		}

		res, err := session.CallTool(ctx, &sdkmcp.CallToolParams{
			Name:      "get_review",
			Arguments: map[string]any{"review_id": "rev-1"},
		})
		if err != nil {
			t.Fatalf("CallTool get_review over HTTP: %v", err)
		}
		out := decodeToolJSON[getReviewOutput](t, res)
		if !out.Found || out.Review == nil || out.Review.ID != "rev-1" {
			t.Fatalf("unexpected HTTP get_review response: %+v", out)
		}

		evRes, err := session.CallTool(ctx, &sdkmcp.CallToolParams{
			Name:      "read_evidence",
			Arguments: map[string]any{"digest": "ev_abc"},
		})
		if err != nil {
			t.Fatalf("CallTool read_evidence over HTTP: %v", err)
		}
		evOut := decodeToolJSON[readEvidenceOutput](t, evRes)
		if !evOut.Found || strings.Contains(evOut.Content, "sk-secret-value-9999") {
			t.Fatalf("unexpected HTTP read_evidence response: %+v", evOut)
		}
	})

	t.Run("rejects non-POST/GET methods", func(t *testing.T) {
		for _, method := range []string{http.MethodPut, http.MethodDelete, http.MethodPatch} {
			req, err := http.NewRequest(method, ts.URL, nil)
			if err != nil {
				t.Fatalf("new %s request: %v", method, err)
			}
			resp, err := ts.Client().Do(req)
			if err != nil {
				t.Fatalf("do %s request: %v", method, err)
			}
			_ = resp.Body.Close()
			if resp.StatusCode != http.StatusMethodNotAllowed {
				t.Errorf("%s status = %d, want 405", method, resp.StatusCode)
			}
			if gotAllow := resp.Header.Get("Allow"); gotAllow != "GET, POST" {
				t.Errorf("%s Allow = %q, want %q", method, gotAllow, "GET, POST")
			}
		}
	})

	t.Run("rejects oversize body with Content-Length", func(t *testing.T) {
		big := bytes.Repeat([]byte("a"), 4096)
		req, err := http.NewRequest(http.MethodPost, ts.URL, bytes.NewReader(big))
		if err != nil {
			t.Fatalf("new oversize request: %v", err)
		}
		req.Header.Set("Content-Type", "application/json")
		resp, err := ts.Client().Do(req)
		if err != nil {
			t.Fatalf("do oversize request: %v", err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusRequestEntityTooLarge {
			t.Fatalf("oversize Content-Length status = %d, want 413", resp.StatusCode)
		}
	})

	t.Run("rejects oversize chunked body", func(t *testing.T) {
		big := bytes.Repeat([]byte("a"), 4096)
		pr, pw := io.Pipe()
		go func() {
			_, _ = pw.Write(big)
			_ = pw.Close()
		}()
		req, err := http.NewRequest(http.MethodPost, ts.URL, pr)
		if err != nil {
			t.Fatalf("new chunked request: %v", err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		req.ContentLength = -1
		resp, err := ts.Client().Do(req)
		if err != nil {
			t.Fatalf("do chunked oversize request: %v", err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusRequestEntityTooLarge {
			t.Fatalf("oversize chunked status = %d, want 413", resp.StatusCode)
		}
	})
}
