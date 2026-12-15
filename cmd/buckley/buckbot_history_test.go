package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"m31labs.dev/buckley/pkg/config"
	"m31labs.dev/buckley/pkg/embeddings"
	"m31labs.dev/buckley/pkg/reviewstate"
)

// setBuckbotHistoryTestDB isolates the review DB path via env and stubs the
// config loader used when cfg is nil so tests never depend on the developer
// machine's ~/.buckley/config.yaml. It returns the DB path.
func setBuckbotHistoryTestDB(t *testing.T) string {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "reviews.db")
	t.Setenv("BUCKLEY_REVIEW_DB_PATH", dbPath)
	orig := buckbotHistoryLoadConfigFn
	buckbotHistoryLoadConfigFn = func() (*config.Config, error) {
		return &config.Config{}, nil
	}
	t.Cleanup(func() { buckbotHistoryLoadConfigFn = orig })
	return dbPath
}

// seedBuckbotHistoryDB writes fixture reviews/findings at dbPath and closes
// the seeding store so handlers open a fresh one, exactly like the CLI.
func seedBuckbotHistoryDB(t *testing.T, dbPath string) {
	t.Helper()
	store, err := reviewstate.Open(dbPath)
	if err != nil {
		t.Fatalf("seed reviewstate.Open(%q): %v", dbPath, err)
	}
	defer func() { _ = store.Close() }()

	ctx := context.Background()
	t1 := time.Date(2024, 1, 2, 10, 0, 0, 0, time.UTC)
	t2 := time.Date(2024, 1, 3, 10, 0, 0, 0, time.UTC)
	t3 := time.Date(2024, 1, 4, 10, 0, 0, 0, time.UTC)

	if err := store.SaveReview(ctx, reviewstate.ReviewRecord{
		ID: "rev-hist-1", Repository: "acme/buckley", Forge: "github", PRNumber: 42,
		BaseSHA: "base111", HeadSHA: "head111aaaa", Depth: "balanced", Model: "codex/auto",
		Verdict: "CHANGES_REQUESTED", ConfidenceScore: 0.9, Summary: "Auth bypass found.",
		VerificationStatus: "PASS", TokensUsed: 1200, CostUSD: 0.04, DurationMS: 2500, CreatedAt: t1,
	}, []reviewstate.Finding{
		{ID: "finding-open-1", ReviewID: "rev-hist-1", Repository: "acme/buckley", PRNumber: 42, Path: "pkg/auth.go", Line: 10, Severity: "critical", Category: "security", Title: "Auth check always passes", Body: "Hard-coded true.", Status: reviewstate.FindingStatusOpen, CreatedAt: t1, UpdatedAt: t1},
		{ID: "finding-open-2", ReviewID: "rev-hist-1", Repository: "acme/buckley", PRNumber: 42, Path: "pkg/cache.go", Line: 22, Severity: "major", Category: "concurrency", Title: "Unsynchronized cache map", Body: "No lock.", Status: reviewstate.FindingStatusOpen, CreatedAt: t1, UpdatedAt: t1},
	}); err != nil {
		t.Fatalf("seed rev-hist-1: %v", err)
	}

	if err := store.SaveReview(ctx, reviewstate.ReviewRecord{
		ID: "rev-hist-2", Repository: "acme/buckley", Forge: "github", PRNumber: 43,
		BaseSHA: "base222", HeadSHA: "head222bbbb", Depth: "spot", Model: "codex/auto",
		Verdict: "APPROVE", ConfidenceScore: 0.8, Summary: "Namespace fix looks good.",
		VerificationStatus: "PASS", TokensUsed: 800, CostUSD: 0.02, DurationMS: 1000, CreatedAt: t2,
	}, []reviewstate.Finding{
		{ID: "finding-resolved-1", ReviewID: "rev-hist-2", Repository: "acme/buckley", PRNumber: 43, Path: "pkg/namespace.go", Line: 5, Severity: "minor", Category: "style", Title: "Missing doc comment", Body: "Add comment.", Status: reviewstate.FindingStatusResolved, CreatedAt: t2, UpdatedAt: t2},
		{ID: "finding-dismissed-1", ReviewID: "rev-hist-2", Repository: "acme/buckley", PRNumber: 43, Path: "pkg/log.go", Line: 7, Severity: "minor", Category: "style", Title: "Log line too long", Body: "Cosmetic only.", Status: reviewstate.FindingStatusDismissed, CreatedAt: t2, UpdatedAt: t2},
	}); err != nil {
		t.Fatalf("seed rev-hist-2: %v", err)
	}

	if err := store.SaveReview(ctx, reviewstate.ReviewRecord{
		ID: "rev-hist-3", Repository: "octo/widget", Forge: "gitlab", PRNumber: 9,
		BaseSHA: "base333", HeadSHA: "head333cccc", Depth: "balanced", Model: "codex/auto",
		Verdict: "COMMENT", ConfidenceScore: 0.5, Summary: "Widget notes.",
		VerificationStatus: "NOT_RUN", TokensUsed: 100, CostUSD: 0.01, DurationMS: 500, CreatedAt: t3,
	}, nil); err != nil {
		t.Fatalf("seed rev-hist-3: %v", err)
	}
}

func TestBuckbotHistory_TextFiltersByRepoAndPR(t *testing.T) {
	dbPath := setBuckbotHistoryTestDB(t)
	seedBuckbotHistoryDB(t, dbPath)

	var buf bytes.Buffer
	if err := runBuckbotHistoryCommand([]string{"--repo", "acme/buckley", "--pr", "42"}, &buf); err != nil {
		t.Fatalf("history --repo --pr: %v", err)
	}
	out := buf.String()
	for _, want := range []string{"acme/buckley#42", "CHANGES_REQUESTED", "head111aaaa", "rev-hist-1", "PASS"} {
		if !strings.Contains(out, want) {
			t.Fatalf("history output missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "rev-hist-2") || strings.Contains(out, "rev-hist-3") {
		t.Fatalf("history output leaked other reviews:\n%s", out)
	}

	buf.Reset()
	if err := runBuckbotHistoryCommand([]string{"--repo", "acme/buckley"}, &buf); err != nil {
		t.Fatalf("history --repo: %v", err)
	}
	out = buf.String()
	// Newest first: rev-hist-2 (Jan 3) before rev-hist-1 (Jan 2).
	if idxNew, idxOld := strings.Index(out, "rev-hist-2"), strings.Index(out, "rev-hist-1"); idxNew < 0 || idxOld < 0 || idxNew > idxOld {
		t.Fatalf("history not newest-first:\n%s", out)
	}
	if strings.Contains(out, "rev-hist-3") {
		t.Fatalf("history --repo leaked other repo:\n%s", out)
	}
}

func TestBuckbotHistory_LimitCapsResultsAndDefaultApplies(t *testing.T) {
	dbPath := setBuckbotHistoryTestDB(t)
	seedBuckbotHistoryDB(t, dbPath)

	var buf bytes.Buffer
	if err := runBuckbotHistoryCommand([]string{"--limit", "2"}, &buf); err != nil {
		t.Fatalf("history --limit 2: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	if len(lines) != 2 {
		t.Fatalf("history --limit 2 produced %d lines:\n%s", len(lines), buf.String())
	}
	if !strings.Contains(lines[0], "rev-hist-3") {
		t.Fatalf("newest review should be first, got:\n%s", buf.String())
	}

	buf.Reset()
	if err := runBuckbotHistoryCommand(nil, &buf); err != nil {
		t.Fatalf("history default: %v", err)
	}
	if got := len(strings.Split(strings.TrimSpace(buf.String()), "\n")); got != 3 {
		t.Fatalf("history default (limit 20) lines = %d, want 3 seeded reviews:\n%s", got, buf.String())
	}
}

func TestBuckbotHistory_JSONOutput(t *testing.T) {
	dbPath := setBuckbotHistoryTestDB(t)
	seedBuckbotHistoryDB(t, dbPath)

	var buf bytes.Buffer
	if err := runBuckbotHistoryCommand([]string{"--repo", "acme/buckley", "--json"}, &buf); err != nil {
		t.Fatalf("history --json: %v", err)
	}
	var reviews []reviewstate.ReviewRecord
	if err := json.Unmarshal(buf.Bytes(), &reviews); err != nil {
		t.Fatalf("decode history JSON: %v\n%s", err, buf.String())
	}
	if len(reviews) != 2 {
		t.Fatalf("history JSON len = %d, want 2", len(reviews))
	}
	if reviews[0].ID != "rev-hist-2" || reviews[0].PRNumber != 43 || reviews[0].Verdict != "APPROVE" || reviews[0].HeadSHA != "head222bbbb" {
		t.Fatalf("history JSON[0] = %+v, want rev-hist-2 PR43 APPROVE head222bbbb", reviews[0])
	}
	if reviews[1].Repository != "acme/buckley" || reviews[1].VerificationStatus != "PASS" {
		t.Fatalf("history JSON[1] = %+v, want acme/buckley PASS", reviews[1])
	}
}

func TestBuckbotHistory_EmptyResultsTextAndJSON(t *testing.T) {
	_ = setBuckbotHistoryTestDB(t)

	var buf bytes.Buffer
	if err := runBuckbotHistoryCommand([]string{"--repo", "no/such"}, &buf); err != nil {
		t.Fatalf("history empty text: %v", err)
	}
	if !strings.Contains(buf.String(), "No reviews found.") {
		t.Fatalf("empty history text = %q, want No reviews found.", buf.String())
	}

	buf.Reset()
	if err := runBuckbotHistoryCommand([]string{"--repo", "no/such", "--json"}, &buf); err != nil {
		t.Fatalf("history empty JSON: %v", err)
	}
	if strings.TrimSpace(buf.String()) != "[]" {
		t.Fatalf("empty history JSON = %q, want [] (not null)", buf.String())
	}
	var reviews []reviewstate.ReviewRecord
	if err := json.Unmarshal(buf.Bytes(), &reviews); err != nil || len(reviews) != 0 {
		t.Fatalf("decode empty history JSON: len=%d err=%v", len(reviews), err)
	}
}

func TestBuckbotHistory_InvalidFlags(t *testing.T) {
	_ = setBuckbotHistoryTestDB(t)
	cases := [][]string{
		{"--limit", "0"},
		{"--limit", "-2"},
		{"--pr", "-1"},
		{"--bogus"},
		{"positional"},
		{"--pr", "notanumber"},
	}
	for _, args := range cases {
		var buf bytes.Buffer
		if err := runBuckbotHistoryCommand(args, &buf); err == nil {
			t.Fatalf("history %v error = nil, want error", args)
		}
	}
}

func TestBuckbotHistory_ExplicitConfigSkipsLoader(t *testing.T) {
	dbPath := setBuckbotHistoryTestDB(t)
	seedBuckbotHistoryDB(t, dbPath)

	// Poison the loader: the explicit-config variant must not call it.
	buckbotHistoryLoadConfigFn = func() (*config.Config, error) {
		return nil, errors.New("loader must not be called with explicit cfg")
	}

	var buf bytes.Buffer
	if err := runBuckbotHistoryCommandWithConfig(&config.Config{}, []string{"--repo", "octo/widget"}, &buf); err != nil {
		t.Fatalf("history with explicit cfg: %v", err)
	}
	if !strings.Contains(buf.String(), "rev-hist-3") {
		t.Fatalf("history with explicit cfg output = %q, want rev-hist-3", buf.String())
	}

	buf.Reset()
	if err := runBuckbotStatsCommandWithConfig(&config.Config{}, nil, &buf); err != nil {
		t.Fatalf("stats with explicit cfg: %v", err)
	}
	buf.Reset()
	if err := runBuckbotFindingsCommandWithConfig(&config.Config{}, nil, &buf); err != nil {
		t.Fatalf("findings with explicit cfg: %v", err)
	}
}

func TestBuckbotHistory_StatsTextAndJSON(t *testing.T) {
	dbPath := setBuckbotHistoryTestDB(t)
	seedBuckbotHistoryDB(t, dbPath)

	var buf bytes.Buffer
	if err := runBuckbotStatsCommand(nil, &buf); err != nil {
		t.Fatalf("stats text: %v", err)
	}
	out := buf.String()
	for _, want := range []string{
		"Total reviews: 3",
		"Approved reviews: 1",
		"Total tokens: 2100",
		"Open findings: 2",
		"critical=1",
		"major=1",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("stats text missing %q:\n%s", want, out)
		}
	}

	buf.Reset()
	if err := runBuckbotStatsCommand([]string{"--json"}, &buf); err != nil {
		t.Fatalf("stats JSON: %v", err)
	}
	var stats reviewstate.ReviewStats
	if err := json.Unmarshal(buf.Bytes(), &stats); err != nil {
		t.Fatalf("decode stats JSON: %v\n%s", err, buf.String())
	}
	if stats.TotalReviews != 3 || stats.ApprovedReviews != 1 || stats.OpenFindings != 2 {
		t.Fatalf("stats JSON = %+v, want 3 total / 1 approved / 2 open", stats)
	}
	if stats.TotalTokens != 2100 {
		t.Fatalf("stats TotalTokens = %d, want 2100", stats.TotalTokens)
	}
	if stats.OpenFindingsBySeverity["critical"] != 1 || stats.OpenFindingsBySeverity["major"] != 1 {
		t.Fatalf("stats by severity = %v, want critical=1 major=1", stats.OpenFindingsBySeverity)
	}
	if stats.ApprovalRate < 0.33 || stats.ApprovalRate > 0.34 {
		t.Fatalf("stats ApprovalRate = %f, want ~1/3", stats.ApprovalRate)
	}
}

func TestBuckbotHistory_StatsEmptyDB(t *testing.T) {
	_ = setBuckbotHistoryTestDB(t)

	var buf bytes.Buffer
	if err := runBuckbotStatsCommand([]string{"--json"}, &buf); err != nil {
		t.Fatalf("stats empty JSON: %v", err)
	}
	if !strings.Contains(buf.String(), `"open_findings_by_severity": {}`) {
		t.Fatalf("empty stats JSON severity map should be {} not null:\n%s", buf.String())
	}
	var stats reviewstate.ReviewStats
	if err := json.Unmarshal(buf.Bytes(), &stats); err != nil {
		t.Fatalf("decode empty stats: %v", err)
	}
	if stats.TotalReviews != 0 || stats.OpenFindings != 0 {
		t.Fatalf("empty stats = %+v, want zero totals", stats)
	}
}

func TestBuckbotHistory_StatsInvalidFlags(t *testing.T) {
	_ = setBuckbotHistoryTestDB(t)
	for _, args := range [][]string{{"--bogus"}, {"positional"}} {
		var buf bytes.Buffer
		if err := runBuckbotStatsCommand(args, &buf); err == nil {
			t.Fatalf("stats %v error = nil, want error", args)
		}
	}
}

func TestBuckbotHistory_FindingsTextFilters(t *testing.T) {
	dbPath := setBuckbotHistoryTestDB(t)
	seedBuckbotHistoryDB(t, dbPath)

	var buf bytes.Buffer
	if err := runBuckbotFindingsCommand([]string{"--repo", "acme/buckley", "--status", "open"}, &buf); err != nil {
		t.Fatalf("findings open: %v", err)
	}
	out := buf.String()
	for _, want := range []string{"finding-open-1", "finding-open-2", "pkg/auth.go:10", "critical"} {
		if !strings.Contains(out, want) {
			t.Fatalf("findings open output missing %q:\n%s", want, out)
		}
	}
	for _, unwanted := range []string{"finding-resolved-1", "finding-dismissed-1"} {
		if strings.Contains(out, unwanted) {
			t.Fatalf("findings --status open leaked %q:\n%s", unwanted, out)
		}
	}

	buf.Reset()
	if err := runBuckbotFindingsCommand([]string{"--status", "RESOLVED"}, &buf); err != nil {
		t.Fatalf("findings resolved (case-insensitive status): %v", err)
	}
	if !strings.Contains(buf.String(), "finding-resolved-1") || strings.Contains(buf.String(), "finding-open-1") {
		t.Fatalf("findings resolved output = %q, want only resolved finding", buf.String())
	}

	buf.Reset()
	if err := runBuckbotFindingsCommand([]string{"--repo", "acme/buckley", "--pr", "43", "--status", "dismissed"}, &buf); err != nil {
		t.Fatalf("findings dismissed filter: %v", err)
	}
	if !strings.Contains(buf.String(), "finding-dismissed-1") {
		t.Fatalf("findings dismissed output = %q, want finding-dismissed-1", buf.String())
	}
}

func TestBuckbotHistory_FindingsLimitAndJSON(t *testing.T) {
	dbPath := setBuckbotHistoryTestDB(t)
	seedBuckbotHistoryDB(t, dbPath)

	var buf bytes.Buffer
	if err := runBuckbotFindingsCommand([]string{"--limit", "1"}, &buf); err != nil {
		t.Fatalf("findings --limit 1: %v", err)
	}
	if lines := strings.Split(strings.TrimSpace(buf.String()), "\n"); len(lines) != 1 {
		t.Fatalf("findings --limit 1 lines = %d, want 1:\n%s", len(lines), buf.String())
	}

	buf.Reset()
	if err := runBuckbotFindingsCommand([]string{"--json", "--status", "open"}, &buf); err != nil {
		t.Fatalf("findings JSON: %v", err)
	}
	var findings []reviewstate.Finding
	if err := json.Unmarshal(buf.Bytes(), &findings); err != nil {
		t.Fatalf("decode findings JSON: %v\n%s", err, buf.String())
	}
	if len(findings) != 2 {
		t.Fatalf("findings JSON len = %d, want 2 open", len(findings))
	}
	ids := map[string]bool{}
	for _, f := range findings {
		ids[f.ID] = true
		if f.Status != reviewstate.FindingStatusOpen || f.Repository != "acme/buckley" {
			t.Fatalf("unexpected finding JSON entry %+v", f)
		}
	}
	if !ids["finding-open-1"] || !ids["finding-open-2"] {
		t.Fatalf("findings JSON ids = %v, want both open findings", ids)
	}
}

func TestBuckbotHistory_FindingsEmptyAndInvalid(t *testing.T) {
	dbPath := setBuckbotHistoryTestDB(t)
	seedBuckbotHistoryDB(t, dbPath)

	var buf bytes.Buffer
	if err := runBuckbotFindingsCommand([]string{"--repo", "no/such"}, &buf); err != nil {
		t.Fatalf("findings empty text: %v", err)
	}
	if !strings.Contains(buf.String(), "No findings found.") {
		t.Fatalf("empty findings text = %q, want No findings found.", buf.String())
	}
	buf.Reset()
	if err := runBuckbotFindingsCommand([]string{"--repo", "no/such", "--json"}, &buf); err != nil {
		t.Fatalf("findings empty JSON: %v", err)
	}
	if strings.TrimSpace(buf.String()) != "[]" {
		t.Fatalf("empty findings JSON = %q, want []", buf.String())
	}

	for _, args := range [][]string{
		{"--status", "bogus"},
		{"--limit", "0"},
		{"--pr", "-1"},
		{"--nope"},
		{"positional"},
	} {
		buf.Reset()
		if err := runBuckbotFindingsCommand(args, &buf); err == nil {
			t.Fatalf("findings %v error = nil, want error", args)
		}
	}
}

func TestBuckbotHistory_TriageDismissUpdatesStore(t *testing.T) {
	dbPath := setBuckbotHistoryTestDB(t)
	seedBuckbotHistoryDB(t, dbPath)

	var buf bytes.Buffer
	err := runBuckbotTriageCommand(
		embeddings.ReviewOutcomeDismissedFalsePositive,
		[]string{"--reason", "fixture token in testdata", "finding-open-1"},
		&buf,
	)
	if err != nil {
		t.Fatalf("triage dismiss: %v", err)
	}
	out := buf.String()
	for _, want := range []string{"finding-open-1", "outcome=dismissed_false_positive", "status=dismissed", "fixture token in testdata"} {
		if !strings.Contains(out, want) {
			t.Fatalf("triage dismiss output missing %q:\n%s", want, out)
		}
	}

	store, err := reviewstate.Open(dbPath)
	if err != nil {
		t.Fatalf("reopen store: %v", err)
	}
	defer func() { _ = store.Close() }()
	stored, err := store.GetFinding(context.Background(), "finding-open-1")
	if err != nil {
		t.Fatalf("GetFinding after triage dismiss: %v", err)
	}
	if stored.Status != reviewstate.FindingStatusDismissed {
		t.Fatalf("finding-open-1 status = %q, want dismissed", stored.Status)
	}
	// The other open finding is untouched.
	other, err := store.GetFinding(context.Background(), "finding-open-2")
	if err != nil || other.Status != reviewstate.FindingStatusOpen {
		t.Fatalf("finding-open-2 mutated by dismissing finding-open-1: %+v err=%v", other, err)
	}
}

func TestBuckbotHistory_TriageConfirmJSONKeepsStatusOpen(t *testing.T) {
	dbPath := setBuckbotHistoryTestDB(t)
	seedBuckbotHistoryDB(t, dbPath)

	var buf bytes.Buffer
	err := runBuckbotTriageCommand(
		embeddings.ReviewOutcomeConfirmed,
		[]string{"--json", "--reason", "verified race", "finding-open-2"},
		&buf,
	)
	if err != nil {
		t.Fatalf("triage confirm JSON: %v", err)
	}
	var result struct {
		ID      string                   `json:"id"`
		Status  string                   `json:"status"`
		Title   string                   `json:"title"`
		Outcome embeddings.ReviewOutcome `json:"outcome"`
		Reason  string                   `json:"reason"`
	}
	if err := json.Unmarshal(buf.Bytes(), &result); err != nil {
		t.Fatalf("decode triage JSON: %v\n%s", err, buf.String())
	}
	if result.ID != "finding-open-2" || result.Outcome != embeddings.ReviewOutcomeConfirmed || result.Reason != "verified race" {
		t.Fatalf("triage JSON = %+v, want finding-open-2/confirmed/verified race", result)
	}
	if result.Status != reviewstate.FindingStatusOpen {
		t.Fatalf("triage JSON status = %q, want open (confirm records memory only)", result.Status)
	}
	if !strings.Contains(result.Title, "Unsynchronized cache map") {
		t.Fatalf("triage JSON title = %q, want finding title flattened at top level", result.Title)
	}

	store, err := reviewstate.Open(dbPath)
	if err != nil {
		t.Fatalf("reopen store: %v", err)
	}
	defer func() { _ = store.Close() }()
	stored, err := store.GetFinding(context.Background(), "finding-open-2")
	if err != nil {
		t.Fatalf("GetFinding after triage confirm: %v", err)
	}
	if stored.Status != reviewstate.FindingStatusOpen {
		t.Fatalf("finding-open-2 status = %q, want open", stored.Status)
	}
	// Memory recorded the confirmation under the finding ID.
	mem, err := openBuckbotReviewMemory(store)
	if err != nil {
		t.Fatalf("openBuckbotReviewMemory: %v", err)
	}
	matches, err := mem.RecallSimilar(context.Background(), "acme/buckley", "unsynchronized cache map verified race", 5)
	if err != nil {
		t.Fatalf("RecallSimilar after triage confirm: %v", err)
	}
	found := false
	for _, m := range matches {
		if m.Entry.ID == "finding-open-2" && m.Entry.Outcome == embeddings.ReviewOutcomeConfirmed && !m.IsFalsePositive {
			found = true
		}
	}
	if !found {
		t.Fatalf("confirmed triage not recorded in memory: %+v", matches)
	}
}

func TestBuckbotHistory_TriageErrors(t *testing.T) {
	dbPath := setBuckbotHistoryTestDB(t)
	seedBuckbotHistoryDB(t, dbPath)

	var buf bytes.Buffer
	// Invalid outcome is rejected before any mutation.
	if err := runBuckbotTriageCommand(embeddings.ReviewOutcome("bogus"), []string{"finding-open-1"}, &buf); err == nil {
		t.Fatal("triage invalid outcome error = nil, want error")
	}
	// Missing finding id.
	if err := runBuckbotTriageCommand(embeddings.ReviewOutcomeConfirmed, []string{"--reason", "x"}, &buf); err == nil {
		t.Fatal("triage missing id error = nil, want error")
	}
	// Extra positional argument.
	if err := runBuckbotTriageCommand(embeddings.ReviewOutcomeConfirmed, []string{"finding-open-1", "extra"}, &buf); err == nil {
		t.Fatal("triage extra arg error = nil, want error")
	}
	// Unknown finding propagates ErrNotFound.
	err := runBuckbotTriageCommand(embeddings.ReviewOutcomeDismissedFalsePositive, []string{"no-such-finding"}, &buf)
	if !errors.Is(err, reviewstate.ErrNotFound) {
		t.Fatalf("triage unknown finding error = %v, want ErrNotFound", err)
	}
	// Unknown flag.
	if err := runBuckbotTriageCommand(embeddings.ReviewOutcomeConfirmed, []string{"--bogus", "finding-open-1"}, &buf); err == nil {
		t.Fatal("triage unknown flag error = nil, want error")
	}

	// None of the failures mutated the seeded finding.
	store, err := reviewstate.Open(dbPath)
	if err != nil {
		t.Fatalf("reopen store: %v", err)
	}
	defer func() { _ = store.Close() }()
	stored, err := store.GetFinding(context.Background(), "finding-open-1")
	if err != nil {
		t.Fatalf("GetFinding after failed triages: %v", err)
	}
	if stored.Status != reviewstate.FindingStatusOpen {
		t.Fatalf("finding-open-1 status = %q after failed triages, want open", stored.Status)
	}
}

func TestBuckbotHistory_NilStdoutDoesNotPanic(t *testing.T) {
	dbPath := setBuckbotHistoryTestDB(t)
	seedBuckbotHistoryDB(t, dbPath)

	if err := runBuckbotHistoryCommand(nil, nil); err != nil {
		t.Fatalf("history nil stdout: %v", err)
	}
	if err := runBuckbotStatsCommand(nil, nil); err != nil {
		t.Fatalf("stats nil stdout: %v", err)
	}
	if err := runBuckbotFindingsCommand(nil, nil); err != nil {
		t.Fatalf("findings nil stdout: %v", err)
	}
	if err := runBuckbotTriageCommand(embeddings.ReviewOutcomeConfirmed, []string{"finding-open-2"}, nil); err != nil {
		t.Fatalf("triage nil stdout: %v", err)
	}
}

// runBuckbotCommandDispatch captures runBuckbotCommand's os.Stdout output.
func runBuckbotCommandDispatch(t *testing.T, args []string) (string, error) {
	t.Helper()
	var runErr error
	out := captureStdout(t, func() {
		runErr = runBuckbotCommand(args)
	})
	return out, runErr
}

func TestBuckbotCommandDispatch_HistoryStatsFindings(t *testing.T) {
	dbPath := setBuckbotHistoryTestDB(t)
	seedBuckbotHistoryDB(t, dbPath)

	out, err := runBuckbotCommandDispatch(t, []string{"history", "--repo", "acme/buckley", "--pr", "42"})
	if err != nil {
		t.Fatalf("buckbot history dispatch: %v", err)
	}
	for _, want := range []string{"acme/buckley#42", "rev-hist-1"} {
		if !strings.Contains(out, want) {
			t.Fatalf("history dispatch output missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "rev-hist-2") {
		t.Fatalf("history dispatch leaked other reviews:\n%s", out)
	}

	out, err = runBuckbotCommandDispatch(t, []string{"stats"})
	if err != nil {
		t.Fatalf("buckbot stats dispatch: %v", err)
	}
	for _, want := range []string{"Total reviews: 3", "Open findings: 2"} {
		if !strings.Contains(out, want) {
			t.Fatalf("stats dispatch output missing %q:\n%s", want, out)
		}
	}

	out, err = runBuckbotCommandDispatch(t, []string{"findings", "--status", "open"})
	if err != nil {
		t.Fatalf("buckbot findings dispatch: %v", err)
	}
	for _, want := range []string{"finding-open-1", "finding-open-2"} {
		if !strings.Contains(out, want) {
			t.Fatalf("findings dispatch output missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "finding-resolved-1") {
		t.Fatalf("findings dispatch leaked resolved finding:\n%s", out)
	}
}

func TestBuckbotCommandDispatch_DismissAndConfirm(t *testing.T) {
	dbPath := setBuckbotHistoryTestDB(t)
	seedBuckbotHistoryDB(t, dbPath)

	out, err := runBuckbotCommandDispatch(t, []string{"dismiss", "--reason", "dispatch fixture", "finding-open-1"})
	if err != nil {
		t.Fatalf("buckbot dismiss dispatch: %v", err)
	}
	for _, want := range []string{"finding-open-1", "outcome=dismissed_false_positive", "status=dismissed", "dispatch fixture"} {
		if !strings.Contains(out, want) {
			t.Fatalf("dismiss dispatch output missing %q:\n%s", want, out)
		}
	}

	out, err = runBuckbotCommandDispatch(t, []string{"confirm", "--reason", "dispatch verified", "finding-open-2"})
	if err != nil {
		t.Fatalf("buckbot confirm dispatch: %v", err)
	}
	for _, want := range []string{"finding-open-2", "outcome=confirmed", "status=open", "dispatch verified"} {
		if !strings.Contains(out, want) {
			t.Fatalf("confirm dispatch output missing %q:\n%s", want, out)
		}
	}

	store, err := reviewstate.Open(dbPath)
	if err != nil {
		t.Fatalf("reopen store after dispatch triage: %v", err)
	}
	defer func() { _ = store.Close() }()
	dismissed, err := store.GetFinding(context.Background(), "finding-open-1")
	if err != nil {
		t.Fatalf("GetFinding finding-open-1 after dismiss dispatch: %v", err)
	}
	if dismissed.Status != reviewstate.FindingStatusDismissed {
		t.Fatalf("finding-open-1 status = %q, want dismissed", dismissed.Status)
	}
	confirmed, err := store.GetFinding(context.Background(), "finding-open-2")
	if err != nil {
		t.Fatalf("GetFinding finding-open-2 after confirm dispatch: %v", err)
	}
	if confirmed.Status != reviewstate.FindingStatusOpen {
		t.Fatalf("finding-open-2 status = %q, want open (confirm records memory only)", confirmed.Status)
	}
}
