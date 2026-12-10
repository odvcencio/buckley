package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"m31labs.dev/buckley/pkg/config"
	"m31labs.dev/buckley/pkg/oneshot/commands"
	"m31labs.dev/buckley/pkg/reviewstate"
)

func runGitCmd(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=Buckley Test",
		"GIT_AUTHOR_EMAIL=test@buckley.local",
		"GIT_COMMITTER_NAME=Buckley Test",
		"GIT_COMMITTER_EMAIL=test@buckley.local",
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
	}
	return strings.TrimSpace(string(out))
}

func TestBuckbotIncremental_OpenStoreAndLifecycle(t *testing.T) {
	dataDir := t.TempDir()
	t.Setenv(envBuckleyDataDir, dataDir)
	t.Setenv(envBuckleyReviewDBPath, "")

	store, err := openBuckbotReviewStore(&config.Config{})
	if err != nil {
		t.Fatalf("openBuckbotReviewStore failed: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	dbFile := filepath.Join(dataDir, "buckley-reviews.db")
	info, err := os.Stat(dbFile)
	if err != nil {
		t.Fatalf("expected db file %s: %v", dbFile, err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("expected 0600 permissions, got %o", perm)
	}

	repoDir := t.TempDir()
	runGitCmd(t, repoDir, "init")
	if err := os.WriteFile(filepath.Join(repoDir, "auth.go"), []byte("package auth\nfunc Check() bool { return false }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repoDir, "cache.go"), []byte("package auth\nvar cache = map[string]string{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitCmd(t, repoDir, "add", ".")
	runGitCmd(t, repoDir, "commit", "-m", "initial")
	sha1 := runGitCmd(t, repoDir, "rev-parse", "HEAD")

	ctx := context.Background()

	// Push 1: no prior review -> full review fallback.
	scope1, err := prepareIncrementalPRReview(ctx, store, repoDir, "acme/buckley", 42, "", sha1)
	if err != nil {
		t.Fatalf("prepareIncrementalPRReview push 1: %v", err)
	}
	if scope1 != nil {
		t.Fatalf("expected full review on first push, got %+v", scope1)
	}

	parsed1 := &commands.ParsedReview{
		Summary:           "Found auth bypass and race in cache.",
		BuildVerification: commands.VerificationPass,
		TestVerification:  commands.VerificationPass,
		Approved:          false,
		Blockers:          []string{"FINDING-001"},
		Findings: []commands.Finding{
			{
				ID:       "FINDING-001",
				Severity: commands.SeverityCritical,
				Title:    "Auth check always returns false",
				File:     "auth.go",
				Line:     2,
				Evidence: "Check() hardcodes false.",
			},
			{
				ID:       "FINDING-002",
				Severity: commands.SeverityMajor,
				Title:    "Unsynchronized map access",
				File:     "cache.go",
				Line:     2,
				Evidence: "Global map mutated without lock.",
			},
		},
	}
	rec1, reconcile1, err := recordCompletedReview(ctx, store, buckbotCompletedReviewInput{
		ReviewID:        "rev-1",
		Repository:      "acme/buckley",
		Forge:           "github",
		PRNumber:        42,
		HeadSHA:         sha1,
		Depth:           "balanced",
		Model:           "codex/auto",
		ConfidenceScore: 0.91,
		TokensUsed:      1200,
		CostUSD:         0.04,
		Duration:        2500 * time.Millisecond,
		Parsed:          parsed1,
		Scope:           scope1,
	})
	if err != nil {
		t.Fatalf("recordCompletedReview push 1: %v", err)
	}
	if rec1.Verdict != "CHANGES_REQUESTED" || rec1.VerificationStatus != "PASS" {
		t.Fatalf("unexpected record 1 metadata: verdict=%q verification=%q", rec1.Verdict, rec1.VerificationStatus)
	}
	if len(reconcile1.NetNewFindings) != 2 {
		t.Fatalf("expected 2 net-new findings on push 1, got %d", len(reconcile1.NetNewFindings))
	}

	// Push 2: fix auth.go only; cache.go untouched.
	if err := os.WriteFile(filepath.Join(repoDir, "auth.go"), []byte("package auth\nfunc Check(ok bool) bool { return ok }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitCmd(t, repoDir, "add", "auth.go")
	runGitCmd(t, repoDir, "commit", "-m", "fix auth check")
	sha2 := runGitCmd(t, repoDir, "rev-parse", "HEAD")

	scope2, err := prepareIncrementalPRReview(ctx, store, repoDir, "acme/buckley", 42, "", sha2)
	if err != nil {
		t.Fatalf("prepareIncrementalPRReview push 2: %v", err)
	}
	if scope2 == nil || !scope2.Incremental {
		t.Fatalf("expected incremental scope on push 2, got %+v", scope2)
	}
	if len(scope2.TouchedOpenFindings) != 1 || scope2.TouchedOpenFindings[0].Path != "auth.go" {
		t.Fatalf("expected 1 touched finding on auth.go, got %+v", scope2.TouchedOpenFindings)
	}
	if len(scope2.UntouchedOpenFindings) != 1 || scope2.UntouchedOpenFindings[0].Path != "cache.go" {
		t.Fatalf("expected 1 untouched finding on cache.go, got %+v", scope2.UntouchedOpenFindings)
	}
	prompt2 := appendPRReviewHistory("original PR prompt", scope2, []string{"auth.go"})
	if !strings.Contains(prompt2, "rev-1:FINDING-001") || !strings.Contains(prompt2, "keep the required PR coverage") || strings.Contains(prompt2, "cache.go") || strings.Contains(prompt2, "```diff") {
		t.Fatalf("expected bounded focus for the current shard:\n%s", prompt2)
	}
	if scope, err := prepareIncrementalPRReview(ctx, store, repoDir, "acme/buckley", 42, "changed-base", sha2); err != nil || scope != nil {
		t.Fatalf("changed base yielded scope %+v, error %v", scope, err)
	}

	// Complete push 2: resolve FINDING-001, re-report FINDING-002 (should be suppressed as duplicate), add FINDING-003.
	parsed2 := &commands.ParsedReview{
		Summary:           "Auth issue resolved; added minor nit on auth.go.",
		BuildVerification: commands.VerificationPass,
		TestVerification:  commands.VerificationPass,
		Approved:          true,
		Findings: []commands.Finding{
			{
				ID:       "FINDING-002",
				Severity: commands.SeverityMajor,
				Title:    "Unsynchronized map access",
				File:     "cache.go",
				Line:     2,
				Evidence: "Still unguarded.",
			},
			{
				ID:       "FINDING-003",
				Severity: commands.SeverityMinor,
				Title:    "Missing doc comment on Check",
				File:     "auth.go",
				Line:     2,
				Evidence: "Exported function lacks doc comment.",
			},
		},
	}
	rec2, reconcile2, err := recordCompletedReview(ctx, store, buckbotCompletedReviewInput{
		ReviewID:   "rev-2",
		Repository: "acme/buckley",
		Forge:      "github",
		PRNumber:   42,
		HeadSHA:    sha2,
		Depth:      "spot",
		Model:      "codex/auto",
		Parsed:     parsed2,
		Scope:      scope2,
		Dispositions: map[string]string{
			"rev-1:FINDING-001": "resolved",
		},
	})
	if err != nil {
		t.Fatalf("recordCompletedReview push 2: %v", err)
	}
	if !rec2.Incremental || rec2.PreviousHeadSHA != sha1 {
		t.Fatalf("expected incremental review record linked to %s, got %+v", sha1, rec2)
	}
	if reconcile2.SuppressedCount != 1 {
		t.Fatalf("expected 1 suppressed duplicate finding, got %d", reconcile2.SuppressedCount)
	}
	if len(reconcile2.NetNewFindings) != 1 || reconcile2.NetNewFindings[0].Title != "Missing doc comment on Check" {
		t.Fatalf("expected 1 net-new finding, got %+v", reconcile2.NetNewFindings)
	}
	if len(reconcile2.Transitions) != 1 || reconcile2.Transitions[0].NewStatus != reviewstate.FindingStatusResolved {
		t.Fatalf("expected 1 resolved transition, got %+v", reconcile2.Transitions)
	}

	// Verify store state: 1 resolved finding, 2 open findings (cache.go from rev-1, auth.go from rev-2).
	openFindings, err := store.ListFindings(ctx, reviewstate.FindingFilter{
		Repository: "acme/buckley",
		PRNumber:   42,
		Status:     reviewstate.FindingStatusOpen,
	})
	if err != nil {
		t.Fatalf("ListFindings open: %v", err)
	}
	if len(openFindings) != 2 {
		t.Fatalf("expected 2 open findings after push 2, got %d", len(openFindings))
	}

	// Verify Q&A grounding helper pulls stored review & findings.
	cmd, qaPrompt, ok, err := buildBuckbotThreadQAPrompt(
		ctx,
		store,
		"acme/buckley",
		42,
		"@buckbot why is cache.go still flagged?",
		"buckbot",
		"go test ./... PASS",
		[]reviewstate.ThreadComment{{Author: "alice", Body: "Fixed auth.go in latest push."}},
	)
	if err != nil || !ok {
		t.Fatalf("buildBuckbotThreadQAPrompt failed: ok=%v err=%v", ok, err)
	}
	if cmd.Command != reviewstate.CommandQuestion {
		t.Fatalf("expected question command, got %q", cmd.Command)
	}
	if !strings.Contains(qaPrompt, "rev-2") || !strings.Contains(qaPrompt, "Unsynchronized map access") {
		t.Fatalf("expected Q&A prompt to include stored review and findings:\n%s", qaPrompt)
	}
}
