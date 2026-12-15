package reviewstate

import (
	"context"
	"database/sql"
	"errors"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func initTestGitRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	runTestGit(t, dir, "init")
	return dir
}

func runTestGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=ReviewState Test",
		"GIT_AUTHOR_EMAIL=test@buckley.local",
		"GIT_COMMITTER_NAME=ReviewState Test",
		"GIT_COMMITTER_EMAIL=test@buckley.local",
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
	}
	return strings.TrimSpace(string(out))
}

func writeTestFile(t *testing.T, dir, relPath, content string) {
	t.Helper()
	full := filepath.Join(dir, relPath)
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", full, err)
	}
	if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", full, err)
	}
}

func TestOpen_PermissionsWALAndRoundTrip(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "nested", "reviews.db")
	store, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open failed: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	info, err := os.Stat(dbPath)
	if err != nil {
		t.Fatalf("stat db file: %v", err)
	}
	if got := info.Mode().Perm(); got != 0o600 {
		t.Fatalf("expected 0600 file perms, got %o", got)
	}

	var journalMode string
	if err := store.db.QueryRow("PRAGMA journal_mode").Scan(&journalMode); err != nil {
		t.Fatalf("query journal_mode: %v", err)
	}
	if !strings.EqualFold(journalMode, "wal") {
		t.Fatalf("expected WAL journal_mode, got %q", journalMode)
	}

	ctx := context.Background()
	t1 := time.Date(2026, 5, 1, 10, 0, 0, 123000000, time.UTC)
	t2 := time.Date(2026, 5, 1, 10, 5, 0, 0, time.UTC)

	rec1 := ReviewRecord{
		ID:                 "rev-1",
		Repository:         "m31labs/buckley",
		Forge:              "github",
		PRNumber:           101,
		BaseSHA:            "base0001",
		HeadSHA:            "head0001",
		Incremental:        false,
		Depth:              "balanced",
		Model:              "codex/auto",
		Verdict:            "CHANGES_REQUESTED",
		ConfidenceScore:    0.88,
		Summary:            "Found nil dereference and SQL injection risk.",
		VerificationStatus: "PASS",
		EvidenceDigest:     "sha256:abc123",
		TokensUsed:         2400,
		CostUSD:            0.06,
		DurationMS:         3100,
		CreatedAt:          t1,
	}
	f1 := Finding{
		ID:       "f-1",
		Path:     "./pkg/api/handler.go",
		Line:     42,
		Severity: "CRITICAL",
		Category: "security",
		Title:    "Unescaped SQL interpolation",
		Body:     "Query concatenates user input directly.",
	}
	f2 := Finding{
		ID:       "f-2",
		Path:     "pkg/api/client.go",
		Line:     19,
		Severity: "MAJOR",
		Category: "correctness",
		Title:    "Nil pointer dereference on retry",
		Body:     "resp may be nil when err != nil.",
	}

	if err := store.SaveReview(ctx, rec1, []Finding{f1, f2}); err != nil {
		t.Fatalf("SaveReview rev-1: %v", err)
	}

	gotRec, gotFindings, err := store.GetReview(ctx, "rev-1")
	if err != nil {
		t.Fatalf("GetReview rev-1: %v", err)
	}
	if gotRec.Repository != rec1.Repository || gotRec.PRNumber != 101 || gotRec.HeadSHA != "head0001" {
		t.Fatalf("unexpected review record: %+v", gotRec)
	}
	if !gotRec.CreatedAt.Equal(t1) {
		t.Fatalf("expected CreatedAt %v, got %v", t1, gotRec.CreatedAt)
	}
	if len(gotFindings) != 2 {
		t.Fatalf("expected 2 findings, got %d", len(gotFindings))
	}
	if gotFindings[0].Path != "pkg/api/handler.go" {
		t.Fatalf("expected normalized path, got %q", gotFindings[0].Path)
	}
	if gotFindings[0].Fingerprint != FindingFingerprint("pkg/api/handler.go", "security", "Unescaped SQL interpolation") {
		t.Fatalf("unexpected fingerprint %q", gotFindings[0].Fingerprint)
	}
	if gotFindings[0].Status != FindingStatusOpen {
		t.Fatalf("expected default open status, got %q", gotFindings[0].Status)
	}

	// Save a second review on the same PR with whole-second timestamp to verify ordering stability.
	rec2 := ReviewRecord{
		ID:                 "rev-2",
		Repository:         "m31labs/buckley",
		Forge:              "github",
		PRNumber:           101,
		BaseSHA:            "base0001",
		HeadSHA:            "head0002",
		PreviousHeadSHA:    "head0001",
		Incremental:        true,
		Depth:              "spot",
		Model:              "codex/auto",
		Verdict:            "APPROVE",
		ConfidenceScore:    0.95,
		Summary:            "All blockers resolved.",
		VerificationStatus: "PASS",
		TokensUsed:         800,
		CostUSD:            0.02,
		DurationMS:         900,
		CreatedAt:          t2,
	}
	if err := store.SaveReview(ctx, rec2, nil); err != nil {
		t.Fatalf("SaveReview rev-2: %v", err)
	}

	latest, latestFindings, err := store.LatestPRReview(ctx, "m31labs/buckley", 101)
	if err != nil {
		t.Fatalf("LatestPRReview: %v", err)
	}
	if latest.ID != "rev-2" || !latest.Incremental || latest.PreviousHeadSHA != "head0001" {
		t.Fatalf("expected rev-2 as latest, got %+v", latest)
	}
	if len(latestFindings) != 0 {
		t.Fatalf("expected 0 findings directly on rev-2, got %d", len(latestFindings))
	}

	// Update finding status and test error paths.
	if err := store.UpdateFindingStatus(ctx, "f-1", FindingStatusResolved, "head0002"); err != nil {
		t.Fatalf("UpdateFindingStatus f-1: %v", err)
	}
	if err := store.UpdateFindingStatus(ctx, "f-1", "bogus", "head0002"); !errors.Is(err, ErrInvalidStatus) {
		t.Fatalf("expected ErrInvalidStatus, got %v", err)
	}
	if err := store.UpdateFindingStatus(ctx, "missing", FindingStatusResolved, "head0002"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound, got %v", err)
	}

	// Verify ListReviews filters.
	incTrue := true
	incList, err := store.ListReviews(ctx, ReviewFilter{
		Repository:  "m31labs/buckley",
		PRNumber:    101,
		Incremental: &incTrue,
		Limit:       5,
	})
	if err != nil {
		t.Fatalf("ListReviews incremental: %v", err)
	}
	if len(incList) != 1 || incList[0].ID != "rev-2" {
		t.Fatalf("expected only rev-2 in incremental list, got %+v", incList)
	}

	// Verify ListFindings filters.
	openFindings, err := store.ListFindings(ctx, FindingFilter{
		Repository: "m31labs/buckley",
		PRNumber:   101,
		Status:     FindingStatusOpen,
	})
	if err != nil {
		t.Fatalf("ListFindings open: %v", err)
	}
	if len(openFindings) != 1 || openFindings[0].ID != "f-2" {
		t.Fatalf("expected only f-2 open, got %+v", openFindings)
	}
	resolvedFindings, err := store.ListFindings(ctx, FindingFilter{
		Repository: "m31labs/buckley",
		Status:     FindingStatusResolved,
	})
	if err != nil {
		t.Fatalf("ListFindings resolved: %v", err)
	}
	if len(resolvedFindings) != 1 || resolvedFindings[0].ResolvedInSHA != "head0002" {
		t.Fatalf("expected f-1 resolved in head0002, got %+v", resolvedFindings)
	}
}

func TestNewStore_ExistingDBAndIdempotentDDL(t *testing.T) {
	rawDB, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}
	t.Cleanup(func() { _ = rawDB.Close() })

	store1, err := NewStore(rawDB)
	if err != nil {
		t.Fatalf("NewStore first init: %v", err)
	}
	// Running NewStore again must be idempotent.
	store2, err := NewStore(rawDB)
	if err != nil {
		t.Fatalf("NewStore second init: %v", err)
	}
	// Closing a NewStore wrapper must not close caller's *sql.DB.
	if err := store1.Close(); err != nil {
		t.Fatalf("store1.Close: %v", err)
	}
	if err := rawDB.Ping(); err != nil {
		t.Fatalf("expected caller DB to remain open after NewStore.Close: %v", err)
	}
	if err := store2.SaveReview(context.Background(), ReviewRecord{
		ID:         "r1",
		Repository: "org/repo",
		PRNumber:   1,
		Verdict:    "APPROVE",
	}, nil); err != nil {
		t.Fatalf("SaveReview via store2: %v", err)
	}
}

func TestFindingFingerprint_DeterministicNormalization(t *testing.T) {
	a := FindingFingerprint("./pkg/auth/token.go", "Security", "  Missing   Signature   Check ")
	b := FindingFingerprint("pkg/auth/token.go", "security", "missing signature check")
	c := FindingFingerprint("pkg/auth/token.go", "correctness", "missing signature check")

	if a == "" || len(a) != 32 {
		t.Fatalf("expected 32-char hex SHA-256 prefix, got %q (len=%d)", a, len(a))
	}
	if a != b {
		t.Fatalf("expected identical normalized fingerprints: %q != %q", a, b)
	}
	if a == c {
		t.Fatalf("expected different category to produce different fingerprint")
	}
}

func TestComputeIncrementalScope_NormalPushAndForcePushFallback(t *testing.T) {
	repoDir := initTestGitRepo(t)
	ctx := context.Background()

	writeTestFile(t, repoDir, "a.go", "package demo\nfunc A() int { return 1 }\n")
	writeTestFile(t, repoDir, "b.go", "package demo\nfunc B() int { return 2 }\n")
	runTestGit(t, repoDir, "add", ".")
	runTestGit(t, repoDir, "commit", "-m", "commit 1")
	sha1 := runTestGit(t, repoDir, "rev-parse", "HEAD")

	// Commit 2 modifies only a.go.
	writeTestFile(t, repoDir, "a.go", "package demo\nfunc A() int { return 42 }\n")
	runTestGit(t, repoDir, "add", "a.go")
	runTestGit(t, repoDir, "commit", "-m", "commit 2")
	sha2 := runTestGit(t, repoDir, "rev-parse", "HEAD")

	prior := &ReviewRecord{
		ID:         "rev-1",
		Repository: "org/demo",
		PRNumber:   7,
		HeadSHA:    sha1,
	}
	priorFindings := []Finding{
		{ID: "f-open-a", Path: "a.go", Line: 2, Severity: "major", Category: "logic", Title: "Wrong return value", Status: FindingStatusOpen},
		{ID: "f-open-b", Path: "b.go", Line: 2, Severity: "minor", Category: "style", Title: "Rename B", Status: FindingStatusOpen},
		{ID: "f-closed-a", Path: "a.go", Line: 1, Severity: "minor", Category: "style", Title: "Already fixed", Status: FindingStatusResolved},
	}

	scope, err := ComputeIncrementalScope(ctx, repoDir, prior, priorFindings, sha2)
	if err != nil {
		t.Fatalf("ComputeIncrementalScope ancestor push: %v", err)
	}
	if !scope.Incremental || scope.FallbackReason != FallbackNone {
		t.Fatalf("expected incremental scope, got incremental=%v reason=%q", scope.Incremental, scope.FallbackReason)
	}
	if len(scope.ChangedFiles) != 1 || scope.ChangedFiles[0] != "a.go" {
		t.Fatalf("expected ChangedFiles=[a.go], got %v", scope.ChangedFiles)
	}
	if !strings.Contains(scope.Interdiff, "+func A() int { return 42 }") {
		t.Fatalf("expected interdiff to show a.go change, got:\n%s", scope.Interdiff)
	}
	if len(scope.TouchedOpenFindings) != 1 || scope.TouchedOpenFindings[0].ID != "f-open-a" {
		t.Fatalf("expected 1 touched open finding (f-open-a), got %+v", scope.TouchedOpenFindings)
	}
	if len(scope.UntouchedOpenFindings) != 1 || scope.UntouchedOpenFindings[0].ID != "f-open-b" {
		t.Fatalf("expected 1 untouched open finding (f-open-b), got %+v", scope.UntouchedOpenFindings)
	}

	// Verify BuildIncrementalPrompt embeds range, touched findings, untouched notice, and interdiff.
	prompt := BuildIncrementalPrompt(scope)
	for _, want := range []string{
		"Review ONLY the interdiff",
		"f-open-a",
		"`resolved` | `still_open`",
		"f-open-b",
		"Do Not Re-Comment",
		"+func A() int { return 42 }",
	} {
		if !strings.Contains(prompt, want) {
			t.Errorf("incremental prompt missing %q:\n%s", want, prompt)
		}
	}

	// Verify bounded interdiff truncation.
	boundedScope, err := computeIncrementalScope(ctx, repoDir, prior, priorFindings, sha2, 24)
	if err != nil {
		t.Fatalf("computeIncrementalScope bounded: %v", err)
	}
	if !boundedScope.InterdiffTruncated || len(boundedScope.Interdiff) > 24 {
		t.Fatalf("expected truncated interdiff <= 24 bytes, got truncated=%v len=%d", boundedScope.InterdiffTruncated, len(boundedScope.Interdiff))
	}

	// Simulate force push: reset back to sha1, amend/rewrite commit so prior sha2 is NOT an ancestor of shaForce.
	runTestGit(t, repoDir, "reset", "--hard", sha1)
	writeTestFile(t, repoDir, "a.go", "package demo\nfunc A() int { return 99 }\n")
	runTestGit(t, repoDir, "add", "a.go")
	runTestGit(t, repoDir, "commit", "--amend", "-m", "rewritten history")
	shaForce := runTestGit(t, repoDir, "rev-parse", "HEAD")

	priorAtSHA2 := &ReviewRecord{
		ID:         "rev-2",
		Repository: "org/demo",
		PRNumber:   7,
		HeadSHA:    sha2,
	}
	fallbackScope, err := ComputeIncrementalScope(ctx, repoDir, priorAtSHA2, priorFindings, shaForce)
	if err != nil {
		t.Fatalf("ComputeIncrementalScope force push: %v", err)
	}
	if fallbackScope.Incremental {
		t.Fatalf("expected full-review fallback after force push")
	}
	if fallbackScope.FallbackReason != FallbackHistoryRewritten {
		t.Fatalf("expected FallbackReason %q, got %q", FallbackHistoryRewritten, fallbackScope.FallbackReason)
	}
	if len(fallbackScope.TouchedOpenFindings) != 2 {
		t.Fatalf("expected all 2 open prior findings marked for re-verification on fallback, got %d", len(fallbackScope.TouchedOpenFindings))
	}

	// No prior review case.
	noPriorScope, err := ComputeIncrementalScope(ctx, repoDir, nil, nil, shaForce)
	if err != nil {
		t.Fatalf("ComputeIncrementalScope no prior: %v", err)
	}
	if noPriorScope.Incremental || noPriorScope.FallbackReason != FallbackNoPriorReview {
		t.Fatalf("expected no_prior_review fallback, got %+v", noPriorScope)
	}
}

func TestReconcileFindings_DeduplicationAndTransitions(t *testing.T) {
	fpA := FindingFingerprint("a.go", "logic", "Off by one")
	fpB := FindingFingerprint("b.go", "concurrency", "Data race on map")
	fpOldResolved := FindingFingerprint("c.go", "security", "Weak hash")

	prior := []Finding{
		{ID: "f-a", Fingerprint: fpA, Path: "a.go", Category: "logic", Title: "Off by one", Status: FindingStatusOpen},
		{ID: "f-b", Fingerprint: fpB, Path: "b.go", Category: "concurrency", Title: "Data race on map", Status: FindingStatusOpen},
		{ID: "f-old", Fingerprint: fpOldResolved, Path: "c.go", Category: "security", Title: "Weak hash", Status: FindingStatusResolved},
	}

	newFindings := []Finding{
		// Duplicate of still-open f-b (different formatting, same fingerprint) -> must be suppressed.
		{ID: "new-dup-b", Path: "./b.go", Category: "CONCURRENCY", Title: "  data   race on map ", Severity: "major"},
		// Genuinely net-new finding.
		{ID: "new-1", Path: "a.go", Category: "logic", Title: "Division by zero", Severity: "critical"},
		// Duplicate within the same newFindings slice -> must be suppressed.
		{ID: "new-1-dup", Path: "a.go", Category: "logic", Title: "Division by zero", Severity: "critical"},
		// Re-introduced regression of previously resolved finding -> must be emitted as net-new.
		{ID: "new-reg", Path: "c.go", Category: "security", Title: "Weak hash", Severity: "major"},
	}

	dispositions := map[string]string{
		"f-a": "resolved",
		"f-b": "still_open",
	}

	res := ReconcileFindings(prior, newFindings, dispositions, "sha-new-123")

	if len(res.Transitions) != 1 {
		t.Fatalf("expected 1 transition, got %+v", res.Transitions)
	}
	tr := res.Transitions[0]
	if tr.FindingID != "f-a" || tr.OldStatus != FindingStatusOpen || tr.NewStatus != FindingStatusResolved || tr.ResolvedInSHA != "sha-new-123" {
		t.Fatalf("unexpected transition: %+v", tr)
	}
	if len(res.CarriedForward) != 1 || res.CarriedForward[0].ID != "f-b" {
		t.Fatalf("expected f-b carried forward, got %+v", res.CarriedForward)
	}
	if res.SuppressedCount != 2 {
		t.Fatalf("expected 2 suppressed duplicates, got %d", res.SuppressedCount)
	}
	if len(res.NetNewFindings) != 2 {
		t.Fatalf("expected 2 net-new findings, got %+v", res.NetNewFindings)
	}
	if res.NetNewFindings[0].ID != "new-1" || res.NetNewFindings[1].ID != "new-reg" {
		t.Fatalf("unexpected net-new findings: %+v", res.NetNewFindings)
	}
}

func TestParseMentionCommand_Scenarios(t *testing.T) {
	tests := []struct {
		name    string
		body    string
		handle  string
		wantOK  bool
		wantCmd string
		wantArg string
	}{
		{
			name:    "direct mention question",
			body:    "@buckbot why did you flag line 42?",
			handle:  "buckbot",
			wantOK:  true,
			wantCmd: CommandQuestion,
			wantArg: "why did you flag line 42?",
		},
		{
			name:    "case insensitive mention with colon and multiline",
			body:    "Hey @BuckBot: can you explain FINDING-001?\nSpecifically the lock order.",
			handle:  "@BUCKBOT",
			wantOK:  true,
			wantCmd: CommandQuestion,
			wantArg: "can you explain FINDING-001?\nSpecifically the lock order.",
		},
		{
			name:    "slash review",
			body:    "/buckbot review",
			handle:  "buckbot",
			wantOK:  true,
			wantCmd: CommandReview,
			wantArg: "",
		},
		{
			name:    "slash re-review case insensitive",
			body:    "  /BUCKBOT RE-REVIEW --full",
			handle:  "buckbot",
			wantOK:  true,
			wantCmd: CommandReReview,
			wantArg: "--full",
		},
		{
			name:    "slash explain",
			body:    "/buckbot explain FINDING-002",
			handle:  "buckbot",
			wantOK:  true,
			wantCmd: CommandExplain,
			wantArg: "FINDING-002",
		},
		{
			name:    "slash status",
			body:    "/buckbot status",
			handle:  "buckbot",
			wantOK:  true,
			wantCmd: CommandStatus,
			wantArg: "",
		},
		{
			name:    "slash dismiss",
			body:    "/buckbot dismiss f1 false positive",
			handle:  "buckbot",
			wantOK:  true,
			wantCmd: CommandDismiss,
			wantArg: "f1 false positive",
		},
		{
			name:    "slash confirm",
			body:    "/buckbot confirm f2",
			handle:  "buckbot",
			wantOK:  true,
			wantCmd: CommandConfirm,
			wantArg: "f2",
		},
		{
			name:    "slash dismiss case insensitive",
			body:    "  /BUCKBOT DISMISS f1 false positive",
			handle:  "buckbot",
			wantOK:  true,
			wantCmd: CommandDismiss,
			wantArg: "f1 false positive",
		},
		{
			name:    "mention dismiss",
			body:    "@buckbot dismiss f1 reason",
			handle:  "buckbot",
			wantOK:  true,
			wantCmd: CommandDismiss,
			wantArg: "f1 reason",
		},
		{
			name:    "mention confirm",
			body:    "@buckbot confirm f2",
			handle:  "buckbot",
			wantOK:  true,
			wantCmd: CommandConfirm,
			wantArg: "f2",
		},
		{
			name:    "mention dismiss case insensitive verb",
			body:    "@BuckBot DISMISS f1 reason",
			handle:  "buckbot",
			wantOK:  true,
			wantCmd: CommandDismiss,
			wantArg: "f1 reason",
		},
		{
			name:    "bare mention dismiss falls back to question",
			body:    "@buckbot dismiss",
			handle:  "buckbot",
			wantOK:  true,
			wantCmd: CommandQuestion,
			wantArg: "dismiss",
		},
		{
			name:    "direct mention question about matter",
			body:    "@buckbot why does this matter?",
			handle:  "buckbot",
			wantOK:  true,
			wantCmd: CommandQuestion,
			wantArg: "why does this matter?",
		},
		{
			name:   "ignores fenced dismiss and confirm in code block",
			body:   "```\n@buckbot dismiss f1 reason\n/buckbot confirm f2\n```\nNo real command here.",
			handle: "buckbot",
			wantOK: false,
		},
		{
			name:   "ignores inline dismiss and confirm in code span",
			body:   "Use `@buckbot dismiss f1 reason` or ``/buckbot confirm f2`` in a comment.",
			handle: "buckbot",
			wantOK: false,
		},
		{
			name:   "ignores fenced backtick code block",
			body:   "Example usage:\n```markdown\n@buckbot how does this work?\n/buckbot re-review\n```\nNo real command here.",
			handle: "buckbot",
			wantOK: false,
		},
		{
			name:   "ignores fenced tilde code block",
			body:   "~~~\n@buckbot ignore me\n~~~",
			handle: "buckbot",
			wantOK: false,
		},
		{
			name:   "ignores inline code span",
			body:   "Use `@buckbot question` or ``/buckbot review`` in a comment.",
			handle: "buckbot",
			wantOK: false,
		},
		{
			name:    "parses real mention after fenced code block",
			body:    "```go\n// @buckbot ignored inside code\n```\n@buckbot is this race fixed now?",
			handle:  "buckbot",
			wantOK:  true,
			wantCmd: CommandQuestion,
			wantArg: "is this race fixed now?",
		},
		{
			name:   "ignores email address",
			body:   "Contact alerts@buckbot.dev for help.",
			handle: "buckbot",
			wantOK: false,
		},
		{
			name:   "ignores URL path containing slash handle",
			body:   "See https://example.com/buckbot review docs.",
			handle: "buckbot",
			wantOK: false,
		},
		{
			name:   "ignores partial handle prefix",
			body:   "@buckbot-admin please check",
			handle: "buckbot",
			wantOK: false,
		},
		{
			name:   "ignores bare mention without question",
			body:   "@buckbot   ",
			handle: "buckbot",
			wantOK: false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := ParseMentionCommand(tc.body, tc.handle)
			if ok != tc.wantOK {
				t.Fatalf("ParseMentionCommand ok=%v, want %v (got=%+v)", ok, tc.wantOK, got)
			}
			if !tc.wantOK {
				return
			}
			if got.Command != tc.wantCmd {
				t.Fatalf("Command=%q, want %q", got.Command, tc.wantCmd)
			}
			if got.Argument != tc.wantArg {
				t.Fatalf("Argument=%q, want %q", got.Argument, tc.wantArg)
			}
		})
	}
}

func TestThreadQA_PromptGroundingAndReplyMarkers(t *testing.T) {
	prompt := BuildThreadQAPrompt(ThreadQARequest{
		Review: &ReviewRecord{
			ID:                 "rev-99",
			Repository:         "m31labs/buckley",
			PRNumber:           55,
			HeadSHA:            "deadbeef1234",
			PreviousHeadSHA:    "cafebabe0000",
			Incremental:        true,
			Depth:              "balanced",
			Model:              "codex/auto",
			Verdict:            "CHANGES_REQUESTED",
			ConfidenceScore:    0.92,
			Summary:            "Missing context cancellation check.",
			VerificationStatus: "NOT_RUN",
			EvidenceDigest:     "sha256:999",
		},
		Findings: []Finding{
			{
				ID:       "f-ctx",
				Path:     "pkg/worker/loop.go",
				Line:     88,
				Severity: "major",
				Category: "reliability",
				Title:    "Loop ignores ctx.Done()",
				Body:     "Long-running loop never checks ctx.Err().",
				Status:   FindingStatusOpen,
			},
		},
		EvidenceExcerpt: "Static inspection only; unit tests were NOT_RUN.",
		ThreadHistory: []ThreadComment{
			{Author: "alice", Body: "I added a timeout in main.go."},
		},
		Question:  "Did unit tests pass?",
		Command:   CommandQuestion,
		BotHandle: "buckbot",
	})

	for _, want := range []string{
		"NEVER claim PASS",
		"NEVER fabricate",
		"rev-99",
		"NOT_RUN",
		"f-ctx",
		"pkg/worker/loop.go:88",
		"Static inspection only",
		"**alice**: I added a timeout in main.go.",
		"Did unit tests pass?",
	} {
		if !strings.Contains(prompt, want) {
			t.Errorf("Q&A prompt missing %q:\n%s", want, prompt)
		}
	}

	// Nil review should still produce a safe grounded prompt.
	nilPrompt := BuildThreadQAPrompt(ThreadQARequest{Question: "What is the status?"})
	if !strings.Contains(nilPrompt, "none available") || !strings.Contains(nilPrompt, "NEVER claim PASS") {
		t.Fatalf("unexpected nil-review prompt:\n%s", nilPrompt)
	}

	reply := FormatThreadReply("comment-777", "Tests were NOT_RUN in the stored review.")
	if !strings.HasPrefix(reply, "<!-- buckbot:qa:comment-777 -->\n") {
		t.Fatalf("unexpected formatted reply: %q", reply)
	}
	if !HasReplyMarker([]string{"unrelated", reply}, "comment-777") {
		t.Fatalf("expected HasReplyMarker to detect comment-777")
	}
	if HasReplyMarker([]string{"unrelated", reply}, "comment-778") {
		t.Fatalf("did not expect HasReplyMarker to match comment-778")
	}
	if HasReplyMarker([]string{reply}, "") {
		t.Fatalf("empty marker key should not match")
	}
}

func TestStore_DBAndGetFinding(t *testing.T) {
	var nilStore *Store
	if got := nilStore.DB(); got != nil {
		t.Fatalf("nil Store DB() = %v, want nil", got)
	}
	if got := (&Store{}).DB(); got != nil {
		t.Fatalf("empty Store DB() = %v, want nil", got)
	}
	if _, err := nilStore.GetFinding(context.Background(), "f1"); err == nil {
		t.Fatalf("nil Store GetFinding: expected error, got nil")
	}

	store, err := Open(":memory:")
	if err != nil {
		t.Fatalf("Open memory store: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	if got := store.DB(); got == nil || got != store.db {
		t.Fatalf("Store DB() = %v, want the underlying *sql.DB", got)
	}

	ctx := context.Background()
	if err := store.SaveReview(ctx, ReviewRecord{
		ID:         "rev-getfinding",
		Repository: "org/repo",
		PRNumber:   12,
		Verdict:    "CHANGES_REQUESTED",
	}, []Finding{{
		ID:       "f1",
		Path:     "pkg/api/handler.go",
		Line:     42,
		Severity: "major",
		Category: "correctness",
		Title:    "Nil pointer dereference",
		Body:     "resp may be nil when err != nil.",
	}}); err != nil {
		t.Fatalf("SaveReview: %v", err)
	}

	found, err := store.GetFinding(ctx, "  f1  ")
	if err != nil {
		t.Fatalf("GetFinding found: %v", err)
	}
	if found.ID != "f1" || found.ReviewID != "rev-getfinding" || found.Repository != "org/repo" || found.PRNumber != 12 || found.Path != "pkg/api/handler.go" || found.Line != 42 || found.Title != "Nil pointer dereference" || found.Status != FindingStatusOpen {
		t.Fatalf("unexpected GetFinding result: %+v", found)
	}

	missingTests := []struct {
		name string
		id   string
	}{
		{name: "missing", id: "missing-id"},
		{name: "empty", id: ""},
		{name: "whitespace only", id: "   "},
	}
	for _, tc := range missingTests {
		t.Run("not found/"+tc.name, func(t *testing.T) {
			finding, err := store.GetFinding(ctx, tc.id)
			if !errors.Is(err, ErrNotFound) {
				t.Fatalf("GetFinding(%q) err = %v, want ErrNotFound", tc.id, err)
			}
			if finding != nil {
				t.Fatalf("GetFinding(%q) = %+v, want nil", tc.id, finding)
			}
		})
	}
}

func TestParseTriageArgument(t *testing.T) {
	tests := []struct {
		name       string
		arg        string
		wantID     string
		wantReason string
	}{
		{name: "empty", arg: "", wantID: "", wantReason: ""},
		{name: "whitespace only", arg: "  \t ", wantID: "", wantReason: ""},
		{name: "id only", arg: "f1", wantID: "f1", wantReason: ""},
		{name: "id and reason", arg: "f1 false positive", wantID: "f1", wantReason: "false positive"},
		{name: "surrounding whitespace", arg: "  f1   false positive  ", wantID: "f1", wantReason: "false positive"},
		{name: "tab separator", arg: "f2\tconfirmed by alice", wantID: "f2", wantReason: "confirmed by alice"},
		{name: "reason preserves internal spacing", arg: "f1  false   positive", wantID: "f1", wantReason: "false   positive"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			gotID, gotReason := ParseTriageArgument(tc.arg)
			if gotID != tc.wantID {
				t.Fatalf("ParseTriageArgument(%q) findingID = %q, want %q", tc.arg, gotID, tc.wantID)
			}
			if gotReason != tc.wantReason {
				t.Fatalf("ParseTriageArgument(%q) reason = %q, want %q", tc.arg, gotReason, tc.wantReason)
			}
		})
	}
}

func TestAggregateStats_EmptyAndPopulated(t *testing.T) {
	store, err := Open(":memory:")
	if err != nil {
		t.Fatalf("Open memory store: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	ctx := context.Background()

	emptyStats, err := store.AggregateStats(ctx)
	if err != nil {
		t.Fatalf("AggregateStats empty: %v", err)
	}
	if emptyStats.TotalReviews != 0 || emptyStats.ApprovalRate != 0 || emptyStats.OpenFindingsBySeverity == nil {
		t.Fatalf("unexpected empty stats: %+v", emptyStats)
	}

	reviews := []struct {
		rec      ReviewRecord
		findings []Finding
	}{
		{
			rec: ReviewRecord{
				ID:          "r1",
				Repository:  "org/repo",
				PRNumber:    1,
				Verdict:     "APPROVE",
				TokensUsed:  1000,
				CostUSD:     0.10,
				DurationMS:  1000,
				Incremental: false,
			},
		},
		{
			rec: ReviewRecord{
				ID:          "r2",
				Repository:  "org/repo",
				PRNumber:    2,
				Verdict:     "CHANGES_REQUESTED",
				TokensUsed:  2000,
				CostUSD:     0.25,
				DurationMS:  3000,
				Incremental: true,
			},
			findings: []Finding{
				{ID: "f1", Path: "a.go", Severity: "CRITICAL", Category: "sec", Title: "Bug 1", Status: FindingStatusOpen},
				{ID: "f2", Path: "b.go", Severity: "critical", Category: "sec", Title: "Bug 2", Status: FindingStatusOpen},
				{ID: "f3", Path: "c.go", Severity: "Major", Category: "bug", Title: "Bug 3", Status: FindingStatusOpen},
				{ID: "f4", Path: "d.go", Severity: "minor", Category: "style", Title: "Fixed nit", Status: FindingStatusResolved},
			},
		},
		{
			rec: ReviewRecord{
				ID:          "r3",
				Repository:  "org/repo",
				PRNumber:    3,
				Verdict:     "approved",
				TokensUsed:  500,
				CostUSD:     0.05,
				DurationMS:  2000,
				Incremental: true,
			},
		},
	}

	for _, item := range reviews {
		if err := store.SaveReview(ctx, item.rec, item.findings); err != nil {
			t.Fatalf("SaveReview %s: %v", item.rec.ID, err)
		}
	}

	stats, err := store.AggregateStats(ctx)
	if err != nil {
		t.Fatalf("AggregateStats populated: %v", err)
	}
	if stats.TotalReviews != 3 || stats.ApprovedReviews != 2 || stats.IncrementalReviews != 2 {
		t.Fatalf("unexpected counts: %+v", stats)
	}
	if math.Abs(stats.ApprovalRate-(2.0/3.0)) > 1e-9 {
		t.Fatalf("ApprovalRate=%v, want %v", stats.ApprovalRate, 2.0/3.0)
	}
	if stats.TotalTokens != 3500 {
		t.Fatalf("TotalTokens=%d, want 3500", stats.TotalTokens)
	}
	if math.Abs(stats.TotalCostUSD-0.40) > 1e-9 {
		t.Fatalf("TotalCostUSD=%v, want 0.40", stats.TotalCostUSD)
	}
	if math.Abs(stats.AvgDurationMS-2000.0) > 1e-9 {
		t.Fatalf("AvgDurationMS=%v, want 2000", stats.AvgDurationMS)
	}
	if stats.OpenFindings != 3 {
		t.Fatalf("OpenFindings=%d, want 3", stats.OpenFindings)
	}
	if stats.OpenFindingsBySeverity["critical"] != 2 || stats.OpenFindingsBySeverity["major"] != 1 || stats.OpenFindingsBySeverity["minor"] != 0 {
		t.Fatalf("unexpected OpenFindingsBySeverity: %+v", stats.OpenFindingsBySeverity)
	}
}
