package main

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"m31labs.dev/buckley/pkg/embeddings"
	"m31labs.dev/buckley/pkg/forge"
	"m31labs.dev/buckley/pkg/reviewstate"
)

func newBuckbotMemoryTestMemory(t *testing.T) (*reviewstate.Store, *embeddings.ReviewMemory) {
	t.Helper()
	store, err := reviewstate.Open(filepath.Join(t.TempDir(), "buckbot-memory-reviews.db"))
	if err != nil {
		t.Fatalf("reviewstate.Open: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	mem, err := openBuckbotReviewMemory(store)
	if err != nil {
		t.Fatalf("openBuckbotReviewMemory: %v", err)
	}
	if mem == nil {
		t.Fatalf("expected non-nil review memory for initialized store")
	}
	return store, mem
}

func buckbotMemoryFindMatch(matches []embeddings.ReviewMemoryMatch, id string) *embeddings.ReviewMemoryMatch {
	for i := range matches {
		if matches[i].Entry.ID == id {
			return &matches[i]
		}
	}
	return nil
}

func TestBuckbotMemory_OpenNilAndEmptyStore(t *testing.T) {
	mem, err := openBuckbotReviewMemory(nil)
	if err != nil || mem != nil {
		t.Fatalf("nil store: got mem=%v err=%v, want nil, nil", mem, err)
	}

	mem, err = openBuckbotReviewMemory(&reviewstate.Store{})
	if err != nil || mem != nil {
		t.Fatalf("empty store: got mem=%v err=%v, want nil, nil", mem, err)
	}

	store, mem := newBuckbotMemoryTestMemory(t)
	if store == nil || mem == nil {
		t.Fatalf("initialized store: got store=%v mem=%v, want both non-nil", store, mem)
	}
}

func TestBuckbotMemory_PromptBlockPartitionAndBound(t *testing.T) {
	_, mem := newBuckbotMemoryTestMemory(t)
	ctx := context.Background()
	repo := "acme/storage"

	fpSummary := "Dismissed fixturetoken false positive on rows helper in storage query"
	confirmedSummary := "Unclosed rowshandle leak in storage query iteration"
	fixedSummary := "Missing rowserr check after storage query iteration was fixed"
	entries := []embeddings.ReviewMemoryEntry{
		{Repo: repo, PRNumber: 11, Path: "pkg/storage/query.go", Category: "resource-leak", Severity: "medium", Summary: fpSummary, Outcome: embeddings.ReviewOutcomeDismissedFalsePositive},
		{Repo: repo, PRNumber: 12, Path: "pkg/storage/query.go", Category: "resource-leak", Severity: "high", Summary: confirmedSummary, Outcome: embeddings.ReviewOutcomeConfirmed},
		{Repo: repo, PRNumber: 13, Path: "pkg/storage/query.go", Category: "resource-leak", Severity: "medium", Summary: fixedSummary, Outcome: embeddings.ReviewOutcomeFixed},
	}
	for _, entry := range entries {
		if err := mem.RecordFinding(ctx, entry); err != nil {
			t.Fatalf("RecordFinding PR #%d: %v", entry.PRNumber, err)
		}
	}

	if got := buildBuckbotMemoryPromptBlock(ctx, nil, repo, []string{"pkg/storage/query.go"}, 6); got != "" {
		t.Fatalf("nil memory: got %q, want empty", got)
	}
	if got := buildBuckbotMemoryPromptBlock(ctx, mem, "  ", []string{"pkg/storage/query.go"}, 6); got != "" {
		t.Fatalf("blank repo: got %q, want empty", got)
	}

	block := buildBuckbotMemoryPromptBlock(ctx, mem, repo, []string{"pkg/storage/query.go", "rowshandle", "fixturetoken"}, 6)
	if block == "" {
		t.Fatalf("expected non-empty memory prompt block")
	}
	if len(block) > 2400 {
		t.Fatalf("prompt block length = %d bytes, want <= 2400:\n%s", len(block), block)
	}
	fpHeading := "Known false positives / dismissed patterns (avoid re-flagging unless new evidence contradicts)"
	confirmedHeading := "Past confirmed/fixed findings on similar paths (watch for regressions)"
	fpHeadingIdx := strings.Index(block, fpHeading)
	confirmedHeadingIdx := strings.Index(block, confirmedHeading)
	fpIdx := strings.Index(block, fpSummary)
	confirmedIdx := strings.Index(block, confirmedSummary)
	fixedIdx := strings.Index(block, fixedSummary)
	if fpHeadingIdx < 0 || confirmedHeadingIdx < 0 || fpIdx < 0 || confirmedIdx < 0 || fixedIdx < 0 {
		t.Fatalf("prompt block missing heading or summary (fpHeading=%d confirmedHeading=%d fp=%d confirmed=%d fixed=%d):\n%s", fpHeadingIdx, confirmedHeadingIdx, fpIdx, confirmedIdx, fixedIdx, block)
	}
	if !(fpHeadingIdx < fpIdx && fpIdx < confirmedHeadingIdx) {
		t.Fatalf("false positive summary not partitioned under false-positive heading:\n%s", block)
	}
	if !(confirmedHeadingIdx < confirmedIdx && confirmedHeadingIdx < fixedIdx) {
		t.Fatalf("confirmed/fixed summaries not partitioned under confirmed heading:\n%s", block)
	}
	if !strings.Contains(block, "pkg/storage/query.go") {
		t.Fatalf("prompt block missing recalled path:\n%s", block)
	}

	// Default maxMatches and empty changedFiles fall back to querying by repo.
	fallback := buildBuckbotMemoryPromptBlock(ctx, mem, repo, nil, 0)
	if fallback == "" {
		t.Fatalf("expected fallback query by repo to return a prompt block")
	}
	if len(fallback) > 2400 {
		t.Fatalf("fallback prompt block length = %d bytes, want <= 2400", len(fallback))
	}

	// Oversized summaries must still respect the total byte bound while keeping
	// both partition headings present.
	_, boundMem := newBuckbotMemoryTestMemory(t)
	for i := 0; i < 8; i++ {
		outcome := embeddings.ReviewOutcomeConfirmed
		if i%2 == 0 {
			outcome = embeddings.ReviewOutcomeDismissedFalsePositive
		}
		err := boundMem.RecordFinding(ctx, embeddings.ReviewMemoryEntry{
			Repo:     repo,
			PRNumber: 100 + i,
			Path:     "pkg/storage/query.go",
			Category: "resource-leak",
			Severity: "high",
			Summary:  fmt.Sprintf("rowshandle leak entry%d %s", i, strings.Repeat("repeatedtoken ", 160)),
			Outcome:  outcome,
		})
		if err != nil {
			t.Fatalf("RecordFinding bound entry %d: %v", i, err)
		}
	}
	bounded := buildBuckbotMemoryPromptBlock(ctx, boundMem, repo, []string{"rowshandle", "leak"}, 20)
	if bounded == "" {
		t.Fatalf("expected non-empty bounded prompt block")
	}
	if len(bounded) > 2400 {
		t.Fatalf("bounded prompt block length = %d bytes, want <= 2400", len(bounded))
	}
	if !strings.Contains(bounded, fpHeading) || !strings.Contains(bounded, confirmedHeading) {
		t.Fatalf("bounded prompt block missing a partition heading:\n%s", bounded)
	}
}

func TestBuckbotMemory_RecordTransitions(t *testing.T) {
	_, mem := newBuckbotMemoryTestMemory(t)
	ctx := context.Background()
	repo := "acme/buckley"

	// Nil-safety contract.
	recordBuckbotReviewMemory(ctx, nil, repo, 42, &reviewstate.ReconcileResult{})
	recordBuckbotReviewMemory(ctx, mem, repo, 42, nil)

	reconciled := &reviewstate.ReconcileResult{
		Transitions: []reviewstate.FindingTransition{
			{FindingID: "finding-resolved-1", Fingerprint: "zetauniquefp", OldStatus: reviewstate.FindingStatusOpen, NewStatus: reviewstate.FindingStatusResolved, ResolvedInSHA: "abc123"},
			{FindingID: "finding-dismissedtrans-1", Fingerprint: "etauniquefp", OldStatus: reviewstate.FindingStatusOpen, NewStatus: reviewstate.FindingStatusDismissed},
			{FindingID: "finding-opentrans-1", Fingerprint: "thetauniquefp", OldStatus: reviewstate.FindingStatusOpen, NewStatus: reviewstate.FindingStatusOpen},
		},
		NetNewFindings: []reviewstate.Finding{
			{ID: "finding-critical-1", Repository: repo, PRNumber: 42, Path: "pkg/auth/session.go", Category: "security", Severity: "critical", Title: "Timing flaw alphacritical token comparison", Body: "Compare the token in constant time betacritical details", Status: reviewstate.FindingStatusOpen},
			{ID: "finding-blocker-1", Repository: repo, PRNumber: 42, Path: "pkg/worker/pool.go", Category: "concurrency", Severity: "BLOCKER", Title: "Deadlock gammablocker in worker pool", Body: "Workers block on queue deltablocker", Status: reviewstate.FindingStatusOpen},
			{ID: "finding-minor-1", Repository: repo, PRNumber: 42, Path: "pkg/auth/session.go", Category: "style", Severity: "minor", Title: "Style nit epsilonminor comment", Body: "Add a comment iotaunique", Status: reviewstate.FindingStatusOpen},
			{ID: "finding-major-1", Repository: repo, PRNumber: 42, Path: "pkg/auth/session.go", Category: "logic", Severity: "major", Title: "Major logic issue kappaunique", Body: "Logic details lambdaunique", Status: reviewstate.FindingStatusOpen},
		},
	}
	recordBuckbotReviewMemory(ctx, mem, repo, 42, reconciled)

	assertRecall := func(query, wantID string, wantOutcome embeddings.ReviewOutcome) {
		t.Helper()
		matches, err := mem.RecallSimilar(ctx, repo, query, 10)
		if err != nil {
			t.Fatalf("RecallSimilar(%q): %v", query, err)
		}
		match := buckbotMemoryFindMatch(matches, wantID)
		if match == nil {
			t.Fatalf("RecallSimilar(%q): expected entry %q in %+v", query, wantID, matches)
		}
		if match.Entry.Outcome != wantOutcome {
			t.Fatalf("RecallSimilar(%q): entry %q outcome = %q, want %q", query, wantID, match.Entry.Outcome, wantOutcome)
		}
		if match.Entry.Repo != repo || match.Entry.PRNumber != 42 {
			t.Fatalf("RecallSimilar(%q): entry = %+v, want repo %q PR 42", query, match.Entry, repo)
		}
	}

	assertRecall("alphacritical", "finding-critical-1", embeddings.ReviewOutcomeConfirmed)
	assertRecall("gammablocker", "finding-blocker-1", embeddings.ReviewOutcomeConfirmed)
	// Major is the blocker severity for converted buckbot findings.
	assertRecall("kappaunique", "finding-major-1", embeddings.ReviewOutcomeConfirmed)
	assertRecall("zetauniquefp", "finding-resolved-1", embeddings.ReviewOutcomeFixed)

	resolvedMatches, err := mem.RecallSimilar(ctx, repo, "zetauniquefp", 10)
	if err != nil {
		t.Fatalf("RecallSimilar resolved: %v", err)
	}
	if match := buckbotMemoryFindMatch(resolvedMatches, "finding-resolved-1"); match == nil || match.IsFalsePositive {
		t.Fatalf("resolved entry should be present and not a false positive: %+v", resolvedMatches)
	}

	for _, query := range []string{"epsilonminor", "etauniquefp", "thetauniquefp"} {
		matches, err := mem.RecallSimilar(ctx, repo, query, 10)
		if err != nil {
			t.Fatalf("RecallSimilar(%q): %v", query, err)
		}
		if len(matches) != 0 {
			t.Fatalf("RecallSimilar(%q): expected no recorded entries, got %+v", query, matches)
		}
	}
}

func TestBuckbotMemory_TriageRoundTrip(t *testing.T) {
	store, mem := newBuckbotMemoryTestMemory(t)
	ctx := context.Background()
	repo := "acme/buckley"

	if err := store.SaveReview(ctx, reviewstate.ReviewRecord{
		ID:         "rev-triage-1",
		Repository: repo,
		Forge:      "github",
		PRNumber:   7,
		HeadSHA:    "headsha1",
		CreatedAt:  time.Now().UTC(),
	}, []reviewstate.Finding{
		{ID: "f-dismiss", ReviewID: "rev-triage-1", Repository: repo, PRNumber: 7, Path: "pkg/auth/token.go", Line: 12, Severity: "critical", Category: "security", Title: "Hardcoded fixture token in scanner output", Body: "Scanner flagged testdata secret", Status: reviewstate.FindingStatusOpen},
		{ID: "f-confirm", ReviewID: "rev-triage-1", Repository: repo, PRNumber: 7, Path: "pkg/db/conn.go", Line: 20, Severity: "major", Category: "reliability", Title: "Leaked rowshandle on scan error", Body: "Rows are not closed when scan fails", Status: reviewstate.FindingStatusOpen},
		{ID: "f-fixed", ReviewID: "rev-triage-1", Repository: repo, PRNumber: 7, Path: "pkg/auth/session.go", Line: 30, Severity: "major", Category: "logic", Title: "Session token expiry not checked", Body: "Expiry check missing in login handler", Status: reviewstate.FindingStatusOpen},
		{ID: "f-nomem", ReviewID: "rev-triage-1", Repository: repo, PRNumber: 7, Path: "pkg/util/helper.go", Line: 3, Severity: "minor", Category: "style", Title: "Unused helper thetanomem", Body: "Helper is unused everywhere", Status: reviewstate.FindingStatusOpen},
	}); err != nil {
		t.Fatalf("SaveReview: %v", err)
	}

	// Invalid outcome is rejected without touching the store or memory.
	got, err := triageBuckbotFinding(ctx, store, mem, "f-dismiss", embeddings.ReviewOutcome("bogus"), "reason")
	if err == nil || got != nil {
		t.Fatalf("invalid outcome: got finding=%v err=%v, want nil finding and error", got, err)
	}
	stored, err := store.GetFinding(ctx, "f-dismiss")
	if err != nil || stored.Status != reviewstate.FindingStatusOpen {
		t.Fatalf("invalid outcome mutated store: stored=%+v err=%v", stored, err)
	}

	// Unknown finding propagates ErrNotFound.
	got, err = triageBuckbotFinding(ctx, store, mem, "no-such-finding", embeddings.ReviewOutcomeDismissedFalsePositive, "reason")
	if !errors.Is(err, reviewstate.ErrNotFound) || got != nil {
		t.Fatalf("unknown finding: got finding=%v err=%v, want nil and ErrNotFound", got, err)
	}

	// Dismissed false positive: store status flips and memory records the reason.
	got, err = triageBuckbotFinding(ctx, store, mem, "f-dismiss", embeddings.ReviewOutcomeDismissedFalsePositive, "  fixture secret lives in testdata only  ")
	if err != nil {
		t.Fatalf("triage dismissed: %v", err)
	}
	if got == nil || got.ID != "f-dismiss" || got.Status != reviewstate.FindingStatusDismissed {
		t.Fatalf("triage dismissed: unexpected finding %+v", got)
	}
	stored, err = store.GetFinding(ctx, "f-dismiss")
	if err != nil || stored.Status != reviewstate.FindingStatusDismissed {
		t.Fatalf("triage dismissed: stored=%+v err=%v, want dismissed", stored, err)
	}
	matches, err := mem.RecallSimilar(ctx, repo, "hardcoded fixture token scanner", 10)
	if err != nil {
		t.Fatalf("RecallSimilar dismissed: %v", err)
	}
	match := buckbotMemoryFindMatch(matches, "f-dismiss")
	if match == nil {
		t.Fatalf("RecallSimilar dismissed: expected f-dismiss in %+v", matches)
	}
	if !match.IsFalsePositive || match.Entry.Outcome != embeddings.ReviewOutcomeDismissedFalsePositive {
		t.Fatalf("dismissed match should be a false positive: %+v", match)
	}
	if !strings.Contains(match.Entry.Summary, "Hardcoded fixture token") || !strings.Contains(match.Entry.Summary, "fixture secret lives in testdata only") {
		t.Fatalf("dismissed summary missing title or trimmed reason: %q", match.Entry.Summary)
	}
	if match.Entry.Path != "pkg/auth/token.go" || match.Entry.Category != "security" || match.Entry.Severity != "critical" || match.Entry.PRNumber != 7 {
		t.Fatalf("dismissed entry fields not carried over: %+v", match.Entry)
	}

	// With only the false positive recorded, only its heading is rendered.
	block := buildBuckbotMemoryPromptBlock(ctx, mem, repo, []string{"pkg/auth/token.go", "fixture", "token"}, 6)
	if !strings.Contains(block, "Known false positives / dismissed patterns (avoid re-flagging unless new evidence contradicts)") {
		t.Fatalf("expected false-positive heading in block:\n%s", block)
	}
	if strings.Contains(block, "Past confirmed/fixed findings on similar paths (watch for regressions)") {
		t.Fatalf("did not expect confirmed heading in false-positive-only block:\n%s", block)
	}

	// Confirmed outcome records memory without dismissing the stored finding.
	got, err = triageBuckbotFinding(ctx, store, mem, "f-confirm", embeddings.ReviewOutcomeConfirmed, "verified leak on scan error path")
	if err != nil {
		t.Fatalf("triage confirmed: %v", err)
	}
	if got == nil || got.Status != reviewstate.FindingStatusOpen {
		t.Fatalf("triage confirmed: unexpected finding %+v", got)
	}
	stored, err = store.GetFinding(ctx, "f-confirm")
	if err != nil || stored.Status != reviewstate.FindingStatusOpen {
		t.Fatalf("triage confirmed mutated store: stored=%+v err=%v", stored, err)
	}
	matches, err = mem.RecallSimilar(ctx, repo, "leaked rowshandle scan error", 10)
	if err != nil {
		t.Fatalf("RecallSimilar confirmed: %v", err)
	}
	match = buckbotMemoryFindMatch(matches, "f-confirm")
	if match == nil || match.IsFalsePositive || match.Entry.Outcome != embeddings.ReviewOutcomeConfirmed {
		t.Fatalf("confirmed match missing or wrong outcome: %+v", matches)
	}
	if !strings.Contains(match.Entry.Summary, "verified leak on scan error path") {
		t.Fatalf("confirmed summary missing reason: %q", match.Entry.Summary)
	}

	// Fixed outcome likewise leaves the stored status untouched.
	got, err = triageBuckbotFinding(ctx, store, mem, "f-fixed", embeddings.ReviewOutcomeFixed, "added expiry check in login handler")
	if err != nil {
		t.Fatalf("triage fixed: %v", err)
	}
	if got == nil || got.Status != reviewstate.FindingStatusOpen {
		t.Fatalf("triage fixed: unexpected finding %+v", got)
	}
	matches, err = mem.RecallSimilar(ctx, repo, "session token expiry login handler", 10)
	if err != nil {
		t.Fatalf("RecallSimilar fixed: %v", err)
	}
	match = buckbotMemoryFindMatch(matches, "f-fixed")
	if match == nil || match.IsFalsePositive || match.Entry.Outcome != embeddings.ReviewOutcomeFixed {
		t.Fatalf("fixed match missing or wrong outcome: %+v", matches)
	}

	// Combined block partitions both kinds under their respective headings.
	block = buildBuckbotMemoryPromptBlock(ctx, mem, repo, []string{"pkg/auth/token.go", "pkg/db/conn.go", "fixture", "rowshandle"}, 10)
	fpHeadingIdx := strings.Index(block, "Known false positives / dismissed patterns (avoid re-flagging unless new evidence contradicts)")
	confirmedHeadingIdx := strings.Index(block, "Past confirmed/fixed findings on similar paths (watch for regressions)")
	fpIdx := strings.Index(block, "Hardcoded fixture token")
	confirmedIdx := strings.Index(block, "Leaked rowshandle")
	if fpHeadingIdx < 0 || confirmedHeadingIdx < 0 || fpIdx < 0 || confirmedIdx < 0 {
		t.Fatalf("combined block missing heading or summary (fpHeading=%d confirmedHeading=%d fp=%d confirmed=%d):\n%s", fpHeadingIdx, confirmedHeadingIdx, fpIdx, confirmedIdx, block)
	}
	if !(fpHeadingIdx < fpIdx && fpIdx < confirmedHeadingIdx && confirmedHeadingIdx < confirmedIdx) {
		t.Fatalf("combined block not partitioned correctly:\n%s", block)
	}
	if len(block) > 2400 {
		t.Fatalf("combined block length = %d bytes, want <= 2400", len(block))
	}

	// Nil memory is tolerated: the store update still succeeds.
	got, err = triageBuckbotFinding(ctx, store, nil, "f-nomem", embeddings.ReviewOutcomeDismissedFalsePositive, "unused helper")
	if err != nil {
		t.Fatalf("triage with nil memory: %v", err)
	}
	if got == nil || got.Status != reviewstate.FindingStatusDismissed {
		t.Fatalf("triage with nil memory: unexpected finding %+v", got)
	}
	stored, err = store.GetFinding(ctx, "f-nomem")
	if err != nil || stored.Status != reviewstate.FindingStatusDismissed {
		t.Fatalf("triage with nil memory did not update store: stored=%+v err=%v", stored, err)
	}
}

func TestBuckbotMemory_ReviewPRForgeAndForgeAPIURLFlags(t *testing.T) {
	valid := []struct {
		name   string
		args   []string
		kind   forge.Kind
		apiURL string
	}{
		{name: "omitted", args: []string{"acme/buckley#42"}, kind: ""},
		{name: "empty forge allowed", args: []string{"--forge", "", "acme/buckley#42"}, kind: ""},
		{name: "github", args: []string{"--forge", "github", "acme/buckley#42"}, kind: forge.KindGitHub},
		{name: "gitlab mixed case", args: []string{"--forge", "GitLab", "acme/buckley#42"}, kind: forge.KindGitLab},
		{name: "forgejo upper with api url", args: []string{"--forge", "FORGEJO", "--forge-api-url", "  https://forgejo.example.com  ", "acme/buckley#42"}, kind: forge.KindForgejo, apiURL: "https://forgejo.example.com"},
		{name: "gitea interspersed after ref", args: []string{"acme/buckley#42", "--forge", "gitea", "--forge-api-url", "https://gitea.example.com"}, kind: forge.KindGitea, apiURL: "https://gitea.example.com"},
		{name: "forge inline value", args: []string{"acme/buckley#42", "--forge=Forgejo", "--forge-api-url=https://codeberg.org"}, kind: forge.KindForgejo, apiURL: "https://codeberg.org"},
	}
	for _, tc := range valid {
		t.Run(tc.name, func(t *testing.T) {
			opts, err := parseReviewPRCommandOptions(tc.args)
			if err != nil {
				t.Fatalf("parseReviewPRCommandOptions(%q): %v", tc.args, err)
			}
			if opts.forgeKind != tc.kind {
				t.Fatalf("forgeKind = %q, want %q", opts.forgeKind, tc.kind)
			}
			if opts.forgeAPIURL != tc.apiURL {
				t.Fatalf("forgeAPIURL = %q, want %q", opts.forgeAPIURL, tc.apiURL)
			}
		})
	}

	for _, value := range []string{"bitbucket", "unknown", "githubb", "git-lab"} {
		args := []string{"--forge", value, "acme/buckley#42"}
		if _, err := parseReviewPRCommandOptions(args); err == nil {
			t.Fatalf("parseReviewPRCommandOptions(--forge %q): error = nil, want validation error", value)
		} else if !strings.Contains(err.Error(), "--forge") {
			t.Fatalf("parseReviewPRCommandOptions(--forge %q): error = %v, want it to mention --forge", value, err)
		}
	}

	// The parsed forge values propagate into automatedReviewOptions policy
	// through withOverrides, which is how runReviewPRCommand builds policy.
	policy := automatedReviewOptions{}.withOverrides(automatedReviewOptions{
		forgeKind:   forge.KindGitLab,
		forgeAPIURL: "https://gitlab.example.com",
	})
	if policy.forgeKind != forge.KindGitLab || policy.forgeAPIURL != "https://gitlab.example.com" {
		t.Fatalf("policy forge = (%q, %q), want (gitlab, https://gitlab.example.com)", policy.forgeKind, policy.forgeAPIURL)
	}
}
