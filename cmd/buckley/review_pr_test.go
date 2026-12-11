package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"m31labs.dev/buckley/pkg/config"
	"m31labs.dev/buckley/pkg/gitwatcher"
	"m31labs.dev/buckley/pkg/oneshot/commands"
	"m31labs.dev/buckley/pkg/reviewpolicy"
)

func TestParseReviewPRCommandOptions(t *testing.T) {
	opts, err := parseReviewPRCommandOptions([]string{
		"-verbose",
		"-cost=false",
		"-post=false",
		"-model", "test/reviewer",
		"-critic-model", "test/critic",
		"-timeout", "30s",
		"-output", "review.md",
		"-budget", "0.25",
		"-max-turns", "3",
		"-max-tool-calls", "17",
		"-max-output-tokens", "4000",
		"-max-diff-bytes", "80000",
		"-max-context-tokens", "9000",
		"-max-validation-attempts", "2",
		"-depth", "balanced",
		"https://github.com/owner/repo/pull/123",
	})
	if err != nil {
		t.Fatalf("parseReviewPRCommandOptions() error = %v", err)
	}

	if !opts.verbose {
		t.Fatal("verbose = false, want true")
	}
	if opts.showCost {
		t.Fatal("showCost = true, want false")
	}
	if opts.post {
		t.Fatal("post = true, want false")
	}
	if opts.model != "test/reviewer" {
		t.Fatalf("model = %q, want test/reviewer", opts.model)
	}
	if opts.criticModel != "test/critic" {
		t.Fatalf("criticModel = %q, want test/critic", opts.criticModel)
	}
	if opts.timeout != 30*time.Second {
		t.Fatalf("timeout = %s, want 30s", opts.timeout)
	}
	if opts.outputFile != "review.md" {
		t.Fatalf("outputFile = %q, want review.md", opts.outputFile)
	}
	if opts.budgetUSD != 0.25 || opts.maxTurns != 3 || opts.maxToolCalls != 17 || opts.maxDiff != 80_000 || opts.maxSupportingContext != 9_000 || opts.maxRetries != 2 {
		t.Fatalf("budget controls = $%.2f/%d/%d/%d/%d/%d, want $0.25/3/17/80000/9000/2",
			opts.budgetUSD, opts.maxTurns, opts.maxToolCalls, opts.maxDiff, opts.maxSupportingContext, opts.maxRetries)
	}
	if opts.depth != reviewDepthBalanced {
		t.Fatalf("depth = %q, want balanced", opts.depth)
	}
	if opts.outputTokenLimit != 4000 {
		t.Fatalf("max-output-tokens = %d, want 4000", opts.outputTokenLimit)
	}
	if opts.prRef != "https://github.com/owner/repo/pull/123" {
		t.Fatalf("prRef = %q, want PR URL", opts.prRef)
	}
}

func TestParseReviewPRCommandOptionsDepthModes(t *testing.T) {
	for _, test := range []struct {
		name string
		args []string
		want reviewDepth
	}{
		{name: "default spot", args: []string{"123"}, want: reviewDepthSpot},
		{name: "detailed alias after ref", args: []string{"123", "--depth", "detailed"}, want: reviewDepthInDepth},
		{name: "in depth shorthand", args: []string{"--in-depth", "123"}, want: reviewDepthInDepth},
	} {
		t.Run(test.name, func(t *testing.T) {
			opts, err := parseReviewPRCommandOptions(test.args)
			if err != nil {
				t.Fatalf("parseReviewPRCommandOptions() error = %v", err)
			}
			if opts.depth != test.want {
				t.Fatalf("depth = %q, want %q", opts.depth, test.want)
			}
		})
	}
	if _, err := parseReviewPRCommandOptions([]string{"123", "--depth", "bogus"}); err == nil {
		t.Fatal("unknown review depth unexpectedly accepted")
	}
}

func TestRunReviewPRCommandInitializesExactNativeCriticBeforeProviders(t *testing.T) {
	const critic = "codex/gpt-5.6-sol-xhigh"
	sentinel := expectExactCriticDependencyInitialization(t, critic)

	err := runReviewPRCommand([]string{"123", "--critic-model", critic})
	if !errors.Is(err, sentinel) {
		t.Fatalf("runReviewPRCommand() error = %v, want %v", err, sentinel)
	}
}

func TestParseReviewPRCommandOptionsRejectsConflictingBudgetModes(t *testing.T) {
	_, err := parseReviewPRCommandOptions([]string{"123", "--budget", "0.25", "--no-budget"})
	if err == nil || !strings.Contains(err.Error(), "cannot be combined") {
		t.Fatalf("error = %v, want conflicting budget modes", err)
	}

	_, err = parseReviewPRCommandOptions([]string{"123", "--budget", "-0.25"})
	if err == nil || !strings.Contains(err.Error(), "must be zero or greater") {
		t.Fatalf("error = %v, want non-negative budget validation", err)
	}

	_, err = parseReviewPRCommandOptions([]string{"123", "--max-tool-calls", "-1"})
	if err == nil || !strings.Contains(err.Error(), "--max-tool-calls must be zero or greater") {
		t.Fatalf("error = %v, want non-negative tool-call validation", err)
	}

	opts, err := parseReviewPRCommandOptions([]string{"123", "--no-budget"})
	if err != nil {
		t.Fatalf("parseReviewPRCommandOptions(--no-budget) error = %v", err)
	}
	if !opts.noBudget {
		t.Fatal("noBudget = false, want true")
	}
}

func TestDefaultAutomatedReviewOptionsAndOverrides(t *testing.T) {
	cfg := config.DefaultConfig()
	defaults := defaultAutomatedReviewOptions(cfg)
	if defaults.maxIterations != 0 || defaults.maxToolCalls != 0 || defaults.maxRetries != 2 || defaults.maxDiffBytes != 240_000 ||
		defaults.maxSupportingContextTokens != 12_000 ||
		defaults.maxCostUSD != 0 || defaults.criticReserveUSD != 0 || !defaults.approvalCritic ||
		defaults.reasoningEffort != "medium" || !defaults.adaptiveReasoning {
		t.Fatalf("defaults = %#v, want Buckbot defaults", defaults)
	}

	got := defaults.withOverrides(automatedReviewOptions{
		maxIterations: 5,
		maxToolCalls:  11,
		maxCostUSD:    0.10,
	})
	// The critic ships enabled by default, so an overridden budget
	// recomputes its reserve instead of clearing it.
	if got.maxIterations != 5 || got.maxToolCalls != 11 || got.maxRetries != 2 || got.maxDiffBytes != 240_000 ||
		got.maxSupportingContextTokens != 12_000 ||
		got.maxCostUSD != 0.10 || got.criticReserveUSD != 0.012 || !got.approvalCritic {
		t.Fatalf("overrides = %#v, want selective CLI overrides", got)
	}

	cfg.Buckbot.CriticModel = "critic/model"
	withCritic := defaultAutomatedReviewOptions(cfg).withOverrides(automatedReviewOptions{maxCostUSD: 0.10})
	if withCritic.criticReserveUSD != 0.012 || !withCritic.approvalCritic {
		t.Fatalf("critic policy = %#v, want enabled with $0.012 reserve", withCritic)
	}

	cfg.Buckbot.PerReviewBudgetUSD = 0.60
	cfg.Buckbot.MaxToolCalls = 13
	configured := defaultAutomatedReviewOptions(cfg)
	if configured.maxCostUSD != 0.60 || configured.maxToolCalls != 13 || configured.criticReserveUSD != 0.072 {
		t.Fatalf("configured policy = %#v, want explicit $0.60 and tool-call caps", configured)
	}
	uncapped := configured.withOverrides(automatedReviewOptions{clearCostBudget: true})
	if uncapped.maxCostUSD != 0 || uncapped.criticReserveUSD != 0 {
		t.Fatalf("uncapped policy = %#v, want no monetary cap", uncapped)
	}
}

func TestBoundPRApprovalCriticUsesOnePassOnlyForAuthoritativeCI(t *testing.T) {
	base := automatedReviewOptions{
		approvalCritic:      true,
		criticMaxIterations: 2,
		criticMaxToolCalls:  2,
	}
	expectation := reviewpolicy.CIAdmissionExpectation{Identity: reviewpolicy.CIAdmissionIdentity{
		Host:       "github.com",
		Repository: "m31labs/buckley",
		PRNumber:   208,
		BaseBranch: "main",
		BaseSHA:    "base-sha",
		HeadBranch: "topic",
		HeadSHA:    "head-sha",
	}}
	receipt, err := reviewpolicy.NewCIAdmissionReceipt(reviewpolicy.CIAdmissionInput{
		Expectation:               expectation,
		RequiredContextsAvailable: true,
		RequiredContexts:          []reviewpolicy.CIRequiredContext{{Name: "required/unit", State: "SUCCESS"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	passing := boundPRApprovalCritic(base, commands.ReviewPRDef{
		CIStatus:               "passing (3/3)",
		CIProvenance:           "pull request head",
		CIAdmission:            receipt,
		CIAdmissionExpectation: expectation,
	})
	if passing.criticMaxIterations != 1 || passing.criticMaxToolCalls != 0 {
		t.Fatalf("passing CI critic = %#v, want one direct pass without a tool-call cap", passing)
	}

	pending := boundPRApprovalCritic(base, commands.ReviewPRDef{
		CIStatus:     "pending (2/3)",
		CIProvenance: "pull request head",
	})
	if pending.criticMaxIterations != 2 || pending.criticMaxToolCalls != 2 {
		t.Fatalf("pending CI critic = %#v, want independent verification pass", pending)
	}
}

func TestMarkIncompleteReviewPreservesCompletedRevalidationWork(t *testing.T) {
	review := markIncompleteReview(
		"## Summary\n\nCompleted review evidence.",
		"review target could not be revalidated: GitHub rate limited the request",
	)
	for _, want := range []string{
		"Incomplete review",
		"must not be used as an approval",
		"GitHub rate limited the request",
		"Completed review evidence",
	} {
		if !strings.Contains(review, want) {
			t.Fatalf("salvaged review missing %q:\n%s", want, review)
		}
	}
}

func TestParseReviewPRCommandOptionsAcceptsFlagsAfterReference(t *testing.T) {
	opts, err := parseReviewPRCommandOptions([]string{
		"208",
		"-model", "codex/gpt-5.6-terra-high",
		"-timeout=40m",
		"-output", "/tmp/pr208.md",
		"-cost=false",
		"-verbose",
	})
	if err != nil {
		t.Fatalf("parseReviewPRCommandOptions() error = %v", err)
	}
	if opts.prRef != "208" {
		t.Fatalf("prRef = %q, want 208", opts.prRef)
	}
	if opts.model != "codex/gpt-5.6-terra-high" {
		t.Fatalf("model = %q, want Terra High override", opts.model)
	}
	if opts.timeout != 40*time.Minute {
		t.Fatalf("timeout = %s, want 40m", opts.timeout)
	}
	if opts.outputFile != "/tmp/pr208.md" {
		t.Fatalf("outputFile = %q, want /tmp/pr208.md", opts.outputFile)
	}
	if opts.showCost {
		t.Fatal("showCost = true, want false")
	}
	if !opts.verbose {
		t.Fatal("verbose = false, want true")
	}
	if opts.post {
		t.Fatal("post = true, want default false")
	}
}

func TestParseReviewPRCommandOptionsRejectsIgnoredTrailingArguments(t *testing.T) {
	for _, args := range [][]string{
		{"208", "unexpected"},
		{"208", "-unknown"},
	} {
		if _, err := parseReviewPRCommandOptions(args); err == nil {
			t.Fatalf("parseReviewPRCommandOptions(%v) unexpectedly succeeded", args)
		}
	}
}

func TestParseReviewPRCommandOptionsRequiresReference(t *testing.T) {
	_, err := parseReviewPRCommandOptions(nil)
	if err == nil {
		t.Fatal("expected usage error")
	}
	if !strings.Contains(err.Error(), "buckley review-pr <pr-number-or-url>") {
		t.Fatalf("error = %q, want usage", err)
	}
}

func TestWritePRReviewOutputWritesFile(t *testing.T) {
	outputFile := filepath.Join(t.TempDir(), "review.md")

	if err := writePRReviewOutput(outputFile, "review body", nil); err != nil {
		t.Fatalf("writePRReviewOutput() error = %v", err)
	}

	got, err := os.ReadFile(outputFile)
	if err != nil {
		t.Fatalf("read output: %v", err)
	}
	if string(got) != "review body" {
		t.Fatalf("output = %q, want review body", got)
	}
}

func TestPostCompletedPRReviewRetriesWithoutAnotherModelRun(t *testing.T) {
	originalPost := postCompletedBuckbotReviewFn
	originalWait := waitCompletedBuckbotPostRetryFn
	t.Cleanup(func() {
		postCompletedBuckbotReviewFn = originalPost
		waitCompletedBuckbotPostRetryFn = originalWait
	})

	var posts, waits int
	postCompletedBuckbotReviewFn = func(ctx context.Context, event gitwatcher.PullRequestEvent, review string) error {
		posts++
		if event.HeadSHA != "head-sha" || review != "validated review" {
			t.Fatalf("post input = %#v / %q", event, review)
		}
		deadline, ok := ctx.Deadline()
		if !ok || time.Until(deadline) > completedBuckbotPostAttemptLimit {
			t.Fatalf("post attempt deadline = %v, want at most %s", deadline, completedBuckbotPostAttemptLimit)
		}
		if posts == 1 {
			return errors.New("GitHub secondary rate limit (HTTP 403)")
		}
		return nil
	}
	waitCompletedBuckbotPostRetryFn = func(_ context.Context, delay time.Duration) error {
		waits++
		if delay != time.Second {
			t.Fatalf("retry delay = %s, want 1s", delay)
		}
		return nil
	}

	err := postCompletedPRReview(context.Background(), &commands.PRInfo{
		Host:       "github.com",
		Repository: "owner/repo",
		Number:     42,
		HeadSHA:    "head-sha",
	}, "validated review")
	if err != nil {
		t.Fatalf("postCompletedPRReview() error = %v", err)
	}
	if posts != 2 || waits != 1 {
		t.Fatalf("posts/waits = %d/%d, want 2/1", posts, waits)
	}
}

func TestPostedReviewBudgetsStayBelowFiveMinutes(t *testing.T) {
	const observedQwenReview = 4*time.Minute + 9*time.Second
	if defaultReviewTimeout < observedQwenReview {
		t.Fatalf("review budget = %s, want at least observed qwen run %s", defaultReviewTimeout, observedQwenReview)
	}
	if total := defaultReviewTimeout + completedBuckbotPostBudget; total >= 5*time.Minute {
		t.Fatalf("review plus post budget = %s, want less than five minutes", total)
	}
	retryDelay := completedBuckbotPostRetryDelay + 2*completedBuckbotPostRetryDelay
	attemptBudget := maxCompletedBuckbotPostAttempts*completedBuckbotPostAttemptLimit + retryDelay
	if attemptBudget > completedBuckbotPostBudget {
		t.Fatalf("post attempt schedule = %s, exceeds post budget %s", attemptBudget, completedBuckbotPostBudget)
	}
	if defaultReviewTimeout != 4*time.Minute+25*time.Second ||
		completedBuckbotPostBudget != 25*time.Second ||
		completedBuckbotPostAttemptLimit != 7*time.Second {
		t.Fatalf("production budgets changed: review=%s post=%s attempt=%s",
			defaultReviewTimeout, completedBuckbotPostBudget, completedBuckbotPostAttemptLimit)
	}
}

func TestResolvePostedReviewTimeoutClampsOnlyUnderAHostedCeiling(t *testing.T) {
	effective, warning := resolvePostedReviewTimeout(20*time.Minute, true, defaultReviewTimeout)
	if effective != defaultReviewTimeout {
		t.Fatalf("effective = %s, want %s", effective, defaultReviewTimeout)
	}
	if !strings.Contains(warning, "20m0s") || !strings.Contains(warning, defaultReviewTimeout.String()) {
		t.Fatalf("warning = %q, want both the requested and effective timeouts", warning)
	}
	effective, warning = resolvePostedReviewTimeout(2*time.Minute, true, defaultReviewTimeout)
	if effective != 2*time.Minute || warning != "" {
		t.Fatalf("under the ceiling: effective=%s warning=%q, want 2m0s and none", effective, warning)
	}
}

func TestResolvePostedReviewTimeoutLocalRunKeepsRequestMinusPostBudget(t *testing.T) {
	effective, warning := resolvePostedReviewTimeout(20*time.Minute, true, 0)
	if want := 20*time.Minute - completedBuckbotPostBudget; effective != want {
		t.Fatalf("effective = %s, want %s", effective, want)
	}
	if warning != "" {
		t.Fatalf("warning = %q, want none", warning)
	}
	// A request too short to spare the reserve is used as given.
	if effective, _ := resolvePostedReviewTimeout(30*time.Second, true, 0); effective != 30*time.Second {
		t.Fatalf("short request effective = %s, want 30s", effective)
	}
}

func TestResolvePostedReviewTimeoutNoClampWithoutPost(t *testing.T) {
	effective, warning := resolvePostedReviewTimeout(20*time.Minute, false, defaultReviewTimeout)
	if effective != 20*time.Minute || warning != "" {
		t.Fatalf("effective=%s warning=%q, want 20m0s and none", effective, warning)
	}
}

func TestHostedReviewCeiling(t *testing.T) {
	tests := []struct {
		name string
		env  map[string]string
		want time.Duration
	}{
		{"local run", nil, 0},
		{"github actions", map[string]string{"GITHUB_ACTIONS": "true"}, defaultReviewTimeout},
		{"explicit duration", map[string]string{"BUCKLEY_POSTED_REVIEW_CEILING": "3m"}, 3 * time.Minute},
		{"explicit default", map[string]string{"BUCKLEY_POSTED_REVIEW_CEILING": "1"}, defaultReviewTimeout},
		{"explicit off beats actions", map[string]string{"BUCKLEY_POSTED_REVIEW_CEILING": "off", "GITHUB_ACTIONS": "true"}, 0},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := hostedReviewCeiling(func(k string) string { return tc.env[k] }); got != tc.want {
				t.Fatalf("ceiling = %s, want %s", got, tc.want)
			}
		})
	}
}
