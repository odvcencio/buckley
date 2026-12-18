package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"math"
	"os"
	"strings"
	"sync"
	"time"

	"m31labs.dev/buckley/pkg/agentloop"
	"m31labs.dev/buckley/pkg/config"
	"m31labs.dev/buckley/pkg/diffsignal"
	"m31labs.dev/buckley/pkg/embeddings"
	"m31labs.dev/buckley/pkg/forge"
	"m31labs.dev/buckley/pkg/gitwatcher"
	knowledgehyphae "m31labs.dev/buckley/pkg/knowledge/hyphae"
	"m31labs.dev/buckley/pkg/model"
	"m31labs.dev/buckley/pkg/modelprofile"
	"m31labs.dev/buckley/pkg/oneshot"
	"m31labs.dev/buckley/pkg/oneshot/commands"
	"m31labs.dev/buckley/pkg/reviewstate"
	"m31labs.dev/buckley/pkg/rules"
	"m31labs.dev/buckley/pkg/transparency"
)

var postCompletedBuckbotReviewFn buckbotPoster = postBuckbotReview
var waitCompletedBuckbotPostRetryFn = waitForBuckbotRetry

const (
	maxCompletedBuckbotPostAttempts  = 3
	completedBuckbotPostRetryDelay   = time.Second
	completedBuckbotPostAttemptLimit = 7 * time.Second
	completedBuckbotPostBudget       = 25 * time.Second
)

type reviewPRCommandOptions struct {
	annotations          diffsignal.Annotations
	verbose              bool
	showCost             bool
	post                 bool
	model                string
	backend              string
	effort               string
	criticModel          string
	timeout              time.Duration
	outputFile           string
	prRef                string
	imagePaths           []string
	budgetUSD            float64
	budgetTokens         config.TokenBudget
	noBudget             bool
	maxTurns             int
	maxToolCalls         int
	outputTokenLimit     int
	maxModelRequests     int
	maxDiff              int
	evidenceTimeout      time.Duration
	requireVerification  string
	runVerification      bool
	maxSupportingContext int
	maxRetries           int
	forceSinglePass      bool
	forceShards          int
	concurrency          int
	depth                reviewDepth
	fullDepth            bool
	forgeKind            forge.Kind
	forgeAPIURL          string
}

func parseReviewPRCommandOptions(args []string) (reviewPRCommandOptions, error) {
	fs := flag.NewFlagSet("review-pr", flag.ContinueOnError)
	var annotations diffsignal.Annotations
	fs.Var(&annotations, "annotate", "attach a question to an added line as path:line:note (repeatable)")
	verbose := fs.Bool("verbose", false, "show full context and reasoning")
	showCost := fs.Bool("cost", true, "show token/cost breakdown")
	post := fs.Bool("post", false, "post the completed review to GitHub (default: dry run)")
	modelFlag := fs.String("model", "", "model to use; codex/auto scales Luna to Terra to Sol")
	backendFlag := fs.String("backend", "", "review backend: api, codex, or antigravity/agy (default: BUCKLEY_REVIEW_BACKEND, BUCKLEY_ONESHOT_BACKEND, or api)")
	effortFlag := fs.String("effort", "", "reasoning effort: low, medium, high, xhigh, or max (default: BUCKLEY_EFFORT_REVIEW, BUCKLEY_ONESHOT_EFFORT, or config)")
	criticModel := fs.String("critic-model", "", "opt-in approval critic model for large or business-critical reviews")
	timeout := fs.Duration("timeout", reviewTimeoutDefault(), "total review timeout")
	outputFile := fs.String("output", "", "write review to file instead of stdout")
	budgetUSD := fs.Float64("budget", 0, "maximum model spend in USD (0 = configured policy; defaults to uncapped)")
	var budgetTokens config.TokenBudget
	registerReviewTokenBudgetFlag(fs, &budgetTokens)
	noBudget := fs.Bool("no-budget", false, "ignore a configured review cost cap for this run")
	maxTurns := fs.Int("max-turns", 0, "hard model turn limit per review pass (0 = adaptive)")
	maxToolCalls := fs.Int("max-tool-calls", 0, "maximum inspection/verification tool calls per review pass (0 = unlimited)")
	outputTokenLimit := fs.Int("max-output-tokens", 0, "maximum completion tokens per model request, including reasoning (0 = adaptive)")
	maxModelRequests := fs.Int("max-model-requests", 0, "maximum model requests across the whole review, including shards, retries, synthesis, and critic (0 = unlimited)")
	maxDiff := fs.Int("max-diff-bytes", 0, "maximum prioritized diff bytes (0 = Buckbot default)")
	requireVerification := fs.String("require-verification", "", "evidence required before the review starts: none, receipt, or receipt-or-ci (overrides PR labels and config)")
	runVerification := fs.Bool("run-verification", false, "let the review run build and test commands in its sandbox (off by default, not recommended: record receipts with `buckley verify record` instead)")
	evidenceTimeout := fs.Duration("evidence-timeout", 0, "cap on host verification before the model runs (0 = half of the time left; the model keeps at least a quarter)")
	maxSupportingContext := fs.Int("max-context-tokens", 0, "maximum supporting-context tokens; diff and evidence IDs are protected (0 = Buckbot default)")
	maxRetries := fs.Int("max-validation-attempts", 0, "maximum schema-validation attempts (0 = Buckbot default)")
	var imagePaths []string
	fs.Func("image", "attach one explicitly supplied local PNG, JPEG, or GIF screenshot (repeatable; maximum 5)", func(value string) error {
		if strings.TrimSpace(value) == "" {
			return fmt.Errorf("--image requires a local screenshot path")
		}
		imagePaths = append(imagePaths, value)
		return nil
	})
	depthFlag := fs.String("depth", string(reviewDepthSpot), "review depth: spot, balanced, or in-depth")
	inDepth := fs.Bool("in-depth", false, "alias for --depth in-depth")
	singlePass := fs.Bool("single-pass", false, "force one review pass even if the diff would otherwise fan out into shards")
	shards := fs.Int("shards", 0, "number of review shards, up to the number of high-signal files (0 = derive from content)")
	concurrency := fs.Int("concurrency", defaultShardConcurrency, "maximum number of shards reviewed at once")
	fullDepth := fs.Bool("full-depth", false, "disable the review-depth Decisions gate and always run at full configured reasoning")
	forgeFlag := fs.String("forge", "", "forge type for --post: github, gitlab, forgejo, or gitea (empty uses the GitHub flow)")
	forgeAPIURLFlag := fs.String("forge-api-url", "", "forge API base URL for non-GitHub --post (used with --forge)")

	if err := fs.Parse(interspersedReviewPRArgs(fs, args)); err != nil {
		return reviewPRCommandOptions{}, err
	}
	effort, err := resolveOneshotEffort("review", *effortFlag)
	if err != nil {
		return reviewPRCommandOptions{}, err
	}
	backend, err := resolveReviewBackend(*backendFlag)
	if err != nil {
		return reviewPRCommandOptions{}, err
	}
	if *budgetUSD < 0 || math.IsNaN(*budgetUSD) || math.IsInf(*budgetUSD, 0) {
		return reviewPRCommandOptions{}, fmt.Errorf("--budget must be zero or greater")
	}
	if *maxToolCalls < 0 {
		return reviewPRCommandOptions{}, fmt.Errorf("--max-tool-calls must be zero or greater")
	}
	if *outputTokenLimit < 0 {
		return reviewPRCommandOptions{}, fmt.Errorf("--max-output-tokens must be zero or greater")
	}
	if *maxModelRequests < 0 {
		return reviewPRCommandOptions{}, fmt.Errorf("--max-model-requests must be zero or greater")
	}
	if *noBudget && *budgetUSD > 0 {
		return reviewPRCommandOptions{}, fmt.Errorf("--no-budget cannot be combined with --budget")
	}
	if *noBudget && !budgetTokens.IsZero() {
		return reviewPRCommandOptions{}, fmt.Errorf("--no-budget cannot be combined with --budget-tokens")
	}
	depthWasSet := false
	fs.Visit(func(flag *flag.Flag) {
		if flag.Name == "depth" {
			depthWasSet = true
		}
	})
	if *inDepth && depthWasSet {
		parsed, err := parseReviewDepth(*depthFlag)
		if err != nil || parsed != reviewDepthSpot {
			return reviewPRCommandOptions{}, fmt.Errorf("--in-depth cannot be combined with --depth %q", *depthFlag)
		}
		*depthFlag = string(reviewDepthInDepth)
	} else if *inDepth {
		*depthFlag = string(reviewDepthInDepth)
	}
	depth, err := parseReviewDepth(*depthFlag)
	if err != nil {
		return reviewPRCommandOptions{}, err
	}
	var forgeKind forge.Kind
	if trimmedForge := strings.TrimSpace(*forgeFlag); trimmedForge != "" {
		switch forge.Kind(strings.ToLower(trimmedForge)) {
		case forge.KindGitHub:
			forgeKind = forge.KindGitHub
		case forge.KindGitLab:
			forgeKind = forge.KindGitLab
		case forge.KindForgejo:
			forgeKind = forge.KindForgejo
		case forge.KindGitea:
			forgeKind = forge.KindGitea
		default:
			return reviewPRCommandOptions{}, fmt.Errorf("unsupported --forge %q (use github, gitlab, forgejo, or gitea)", *forgeFlag)
		}
	}

	if fs.NArg() != 1 || fs.Arg(0) == "" {
		return reviewPRCommandOptions{}, reviewPRUsageError()
	}
	return reviewPRCommandOptions{
		annotations:          annotations,
		verbose:              *verbose,
		showCost:             *showCost,
		post:                 *post,
		model:                *modelFlag,
		backend:              backend,
		effort:               effort,
		criticModel:          *criticModel,
		timeout:              *timeout,
		outputFile:           *outputFile,
		prRef:                fs.Arg(0),
		imagePaths:           imagePaths,
		budgetUSD:            *budgetUSD,
		budgetTokens:         budgetTokens,
		noBudget:             *noBudget,
		maxTurns:             *maxTurns,
		maxToolCalls:         *maxToolCalls,
		outputTokenLimit:     *outputTokenLimit,
		maxModelRequests:     *maxModelRequests,
		maxDiff:              *maxDiff,
		evidenceTimeout:      *evidenceTimeout,
		requireVerification:  *requireVerification,
		runVerification:      *runVerification,
		maxSupportingContext: *maxSupportingContext,
		maxRetries:           *maxRetries,
		forceSinglePass:      *singlePass,
		forceShards:          *shards,
		concurrency:          *concurrency,
		depth:                depth,
		fullDepth:            *fullDepth,
		forgeKind:            forgeKind,
		forgeAPIURL:          strings.TrimSpace(*forgeAPIURLFlag),
	}, nil
}

// interspersedReviewPRArgs lets callers use the natural
// `review-pr <ref> -model ...` form without silently treating every trailing
// flag as an ignored positional argument. The standard flag package stops at
// the first positional argument, so move the one PR reference behind the
// command's flags before parsing.
func interspersedReviewPRArgs(fs *flag.FlagSet, args []string) []string {
	flags := make([]string, 0, len(args))
	positionals := make([]string, 0, 1)
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			positionals = append(positionals, args[i+1:]...)
			break
		}
		if arg == "-" || !strings.HasPrefix(arg, "-") {
			positionals = append(positionals, arg)
			continue
		}

		flags = append(flags, arg)
		name, hasInlineValue := reviewPRFlagName(arg)
		defined := fs.Lookup(name)
		if hasInlineValue || defined == nil || i+1 >= len(args) {
			continue
		}
		if boolean, ok := defined.Value.(interface{ IsBoolFlag() bool }); ok && boolean.IsBoolFlag() {
			continue
		}
		flags = append(flags, args[i+1])
		i++
	}
	return append(flags, positionals...)
}

func reviewPRFlagName(arg string) (string, bool) {
	name := strings.TrimLeft(arg, "-")
	if before, _, ok := strings.Cut(name, "="); ok {
		return before, true
	}
	return name, false
}

// hostedReviewCeiling is the longest a posted review may run when an external
// caller enforces its own deadline (a hosted CI job or the Buckbot service,
// which cut a run off near five minutes). Local runs have no such caller, so
// the ceiling is 0 (none) unless the environment asks for it:
// BUCKLEY_POSTED_REVIEW_CEILING is a duration, "1" for the default, or "off";
// GITHUB_ACTIONS=true implies the default.
func hostedReviewCeiling(getenv func(string) string) time.Duration {
	switch v := strings.TrimSpace(getenv("BUCKLEY_POSTED_REVIEW_CEILING")); v {
	case "":
		if getenv("GITHUB_ACTIONS") == "true" {
			return defaultReviewTimeout
		}
		return 0
	case "off", "0":
		return 0
	case "1", "true":
		return defaultReviewTimeout
	default:
		if d, err := time.ParseDuration(v); err == nil && d > 0 {
			return d
		}
		return defaultReviewTimeout
	}
}

// resolvePostedReviewTimeout returns the review deadline for a run that posts
// its result. The post-back runs on its own completedBuckbotPostBudget after
// the review, so a local run gives the review the requested timeout minus that
// budget. Under a hosted ceiling the review is clamped to the ceiling instead,
// with a warning; the ceiling already leaves room for the post-back. A request
// too short to spare the budget is used as given.
func resolvePostedReviewTimeout(requested time.Duration, post bool, ceiling time.Duration) (effective time.Duration, warning string) {
	if !post {
		return requested, ""
	}
	if ceiling > 0 {
		if requested <= ceiling {
			return requested, ""
		}
		return ceiling, fmt.Sprintf(
			"Warning: --timeout %s exceeds the hosted posted-review ceiling; using %s because --post is set and BUCKLEY_POSTED_REVIEW_CEILING or GITHUB_ACTIONS applies (posted reviews must leave room for the post-back attempt budget)",
			requested, ceiling,
		)
	}
	if requested > 2*completedBuckbotPostBudget {
		return requested - completedBuckbotPostBudget, ""
	}
	return requested, ""
}

func reviewPRUsageError() error {
	return fmt.Errorf("usage: buckley review-pr <pr-number-or-url> [flags]\n\nExamples:\n  buckley review-pr 123\n  buckley review-pr 123 -model codex/auto\n  buckley review-pr 123 -model codex/gpt-5.6-terra-high\n  buckley review-pr https://github.com/owner/repo/pull/123")
}

// runReviewPRCommand reviews a remote PR using gh CLI integration.
func runReviewPRCommand(args []string) (returnErr error) {
	started := time.Now()
	sweepStaleReviewWorkspaces()

	opts, err := parseReviewPRCommandOptions(args)
	if err != nil {
		return err
	}
	imageParts, err := loadReviewImages(opts.imagePaths)
	if err != nil {
		return err
	}
	reviewTimeout, timeoutWarning := resolvePostedReviewTimeout(opts.timeout, opts.post, hostedReviewCeiling(os.Getenv))
	if timeoutWarning != "" {
		fmt.Fprintln(os.Stderr, timeoutWarning)
	}
	ctx, cancel := newReviewCommandContext(time.Now(), reviewTimeout)
	defer cancel()

	primaryModelOverride := strings.TrimSpace(opts.model)
	if primaryModelOverride == "" {
		primaryModelOverride = strings.TrimSpace(os.Getenv("BUCKLEY_MODEL_REVIEW"))
	}
	primaryModelOverride = resolveReviewBackendModelOverride(opts.backend, primaryModelOverride)
	restoreModelOverride := applyCommandModelOverride(primaryModelOverride)
	defer restoreModelOverride()

	cfg, mgr, store, err := initReviewDependenciesFn(opts.criticModel)
	if store != nil {
		defer store.Close()
	}
	archive := configuredReviewLedger(cfg)
	retryReviewLedger(archive)
	var result *reviewCommandResult
	var prInfo *commands.PRInfo
	if archive != nil {
		record := reviewLedgerPRIdentity(started, opts.prRef, resolveReviewModel(cfg))
		defer func() { finishReviewLedger(archive, record, result, prInfo, returnErr) }()
	}
	if err != nil {
		return fmt.Errorf("init dependencies: %w", err)
	}
	installReviewGeneratedResolver(cfg, false)
	runtime, err := newReviewCommandRuntime(ctx, cfg, mgr, store, opts.effort)
	if err != nil {
		return fmt.Errorf("initialize review runtime: %w", err)
	}
	defer runtime.Close()

	if err := ctx.Err(); err != nil {
		return fmt.Errorf("review deadline exhausted during initialization: %w", err)
	}
	if err := checkReviewImages(imageParts, runtime); err != nil {
		return err
	}

	if !quietMode {
		printReviewModelSelection(runtime)
		if runtime.policy.adaptiveReasoning {
			termOut.Dim("Reasoning effort: adaptive by model and review size")
		} else if runtime.reasoningEffort != "" {
			termOut.Dim("Reasoning effort: %s", runtime.reasoningEffort)
		}
		termOut.Dim("Reviewing PR: %s", opts.prRef)
		termOut.Dim("Review depth: %s", reviewDepthLabel(opts.depth))
	}

	basePolicy, explicitBudgetUSD, err := withReviewTokenBudgets(runtime.policy, runtime.mgr, runtime.modelID, cfg.Buckbot.PerReviewBudgetTokens, opts.budgetTokens, opts.budgetUSD, opts.noBudget, os.Stderr)
	if err != nil {
		return err
	}
	var requestBudget *agentloop.RequestBudget
	if opts.maxModelRequests > 0 {
		requestBudget = agentloop.NewRequestBudget(opts.maxModelRequests)
	}
	policy := basePolicy.withOverrides(automatedReviewOptions{
		imageParts:                 imageParts,
		maxIterations:              opts.maxTurns,
		maxIterationsExplicit:      opts.maxTurns > 0,
		maxToolCalls:               opts.maxToolCalls,
		maxToolCallsExplicit:       opts.maxToolCalls > 0,
		outputTokenLimit:           opts.outputTokenLimit,
		requestBudget:              requestBudget,
		maxRetries:                 opts.maxRetries,
		maxDiffBytes:               opts.maxDiff,
		hostEvidenceTimeout:        opts.evidenceTimeout,
		requireVerification:        opts.requireVerification,
		executeVerification:        opts.runVerification,
		maxSupportingContextTokens: opts.maxSupportingContext,
		maxCostUSD:                 explicitBudgetUSD,
		clearCostBudget:            opts.noBudget,
		forceSinglePass:            opts.forceSinglePass,
		forceShards:                opts.forceShards,
		concurrency:                opts.concurrency,
		depth:                      opts.depth,
		annotations:                opts.annotations,
		forgeKind:                  opts.forgeKind,
		forgeAPIURL:                opts.forgeAPIURL,
		decisionsGate:              reviewDepthGateConfig{forceFullDepth: opts.fullDepth},
	})
	if err := runtime.preflightApprovalCritic(policy); err != nil {
		return err
	}
	history, err := openBuckbotReviewStore(cfg)
	if err != nil {
		warnReviewLedger("open Buckbot review history", err)
	} else {
		defer history.Close()
		policy.reviewHistory = history
	}
	mem, err := openBuckbotReviewMemory(history)
	if err != nil {
		warnReviewLedger("open Buckbot review memory", err)
	}
	policy.reviewMemory = mem
	var forgeClient forge.Client
	if opts.post && opts.forgeKind != "" && opts.forgeKind != forge.KindGitHub {
		token := resolveBuckbotForgeToken(opts.forgeKind, "")
		client, err := newBuckbotForgeClient(opts.forgeKind, opts.forgeAPIURL, token)
		if err != nil {
			return fmt.Errorf("initialize %s forge client for --post: %w", opts.forgeKind, err)
		}
		forgeClient = client
	}
	if opts.post {
		policy.contextReady = func(ctx context.Context, prInfo *commands.PRInfo, plan automatedReviewOptions) error {
			if prInfo == nil {
				return fmt.Errorf("post GitHub review intake: pull request metadata unavailable")
			}
			if opts.forgeKind != "" && opts.forgeKind != forge.KindGitHub {
				_, ref, err := parseBuckbotForgePRRef(prInfo.Repository, prInfo.Number)
				if err != nil {
					return fmt.Errorf("post %s review intake: parse PR reference %q#%d: %w", opts.forgeKind, prInfo.Repository, prInfo.Number, err)
				}
				return postBuckbotCommitStatus(ctx, forgeClient, ref, prInfo.HeadSHA, forge.CommitStatePending, "buckbot review pending")
			}
			return postBuckbotReviewLifecycle(ctx, gitwatcher.PullRequestEvent{
				Repository: prInfo.Repository,
				Number:     prInfo.Number,
				HeadSHA:    prInfo.HeadSHA,
			}, buckbotReviewIntake{
				Model:           plan.modelID,
				ReasoningEffort: plan.reasoningEffort,
				SizeClass:       plan.sizeClass,
				Depth:           reviewDepthLabel(plan.depth),
				BudgetUSD:       plan.maxCostUSD,
			})
		}
	}
	var reviewErr error
	result, prInfo, reviewErr = runPRReviewWithOptions(ctx, opts.prRef, runtime.framework, policy, opts.post)

	if opts.verbose && result != nil && result.contextAudit != nil {
		printReviewContextAudit(result.contextAudit)
	}
	if reviewErr != nil {
		if !quietMode && result != nil {
			printReviewAttemptCounts(result)
		}
		if opts.showCost && result != nil && result.trace != nil {
			printReviewCost(result.trace, runtime.ledger)
		}
		return salvageIncompleteReview(opts.outputFile, reviewErr, result)
	}

	if result.reviewText == "" {
		return fmt.Errorf("no review generated")
	}
	if !quietMode {
		printReviewAttemptCounts(result)
	}

	if err := writePRReviewOutput(opts.outputFile, result.reviewText, prInfo); err != nil {
		return err
	}
	if opts.post {
		postCtx, postCancel := context.WithTimeout(context.Background(), completedBuckbotPostBudget)
		defer postCancel()
		if opts.forgeKind != "" && opts.forgeKind != forge.KindGitHub {
			if prInfo == nil {
				return fmt.Errorf("post %s review: pull request metadata unavailable", opts.forgeKind)
			}
			_, ref, err := parseBuckbotForgePRRef(prInfo.Repository, prInfo.Number)
			if err != nil {
				return fmt.Errorf("post %s review: parse PR reference %q#%d: %w", opts.forgeKind, prInfo.Repository, prInfo.Number, err)
			}
			if err := postBuckbotForgeReview(postCtx, forgeClient, ref, prInfo.HeadSHA, result.reviewText); err != nil {
				return err
			}
			if !quietMode {
				termOut.Success("Review posted to %s", opts.forgeKind)
			}
		} else {
			if err := postCompletedPRReview(postCtx, prInfo, result.reviewText); err != nil {
				return err
			}
			if !quietMode {
				termOut.Success("Review posted to GitHub")
			}
		}
	}

	if opts.showCost && result.trace != nil {
		printReviewCost(result.trace, runtime.ledger)
	}

	return nil
}

func postCompletedPRReview(ctx context.Context, prInfo *commands.PRInfo, reviewText string) error {
	if prInfo == nil {
		return fmt.Errorf("post GitHub review: pull request metadata unavailable")
	}
	if prInfo.Host != "" && prInfo.Host != "github.com" {
		return fmt.Errorf("post GitHub review: unsupported host %q", prInfo.Host)
	}
	if strings.TrimSpace(prInfo.Repository) == "" || prInfo.Number <= 0 || strings.TrimSpace(prInfo.HeadSHA) == "" {
		return fmt.Errorf("post GitHub review: incomplete pull request identity")
	}
	event := gitwatcher.PullRequestEvent{
		Repository: prInfo.Repository,
		Number:     prInfo.Number,
		HeadSHA:    prInfo.HeadSHA,
	}
	var lastErr error
	for attempt := 0; attempt < maxCompletedBuckbotPostAttempts; attempt++ {
		attemptCtx, attemptCancel := context.WithTimeout(ctx, completedBuckbotPostAttemptLimit)
		lastErr = postCompletedBuckbotReviewFn(attemptCtx, event, reviewText)
		attemptCancel()
		if lastErr == nil {
			return nil
		}
		if !isRetryableBuckbotPostError(lastErr) || attempt+1 == maxCompletedBuckbotPostAttempts {
			return lastErr
		}
		delay := completedBuckbotPostRetryDelay * time.Duration(1<<attempt)
		if err := waitCompletedBuckbotPostRetryFn(ctx, delay); err != nil {
			return fmt.Errorf("post GitHub review retry: %w", err)
		}
	}
	return lastErr
}

// defaultShardConcurrency bounds how many shards review-pr reviews at once
// when a PR fans out. Shard count itself has no cap (see
// diffsignal.PrioritizeShards); this only bounds wall-clock parallelism, so
// cost and time scale with PR size instead of coverage being sacrificed.
const defaultShardConcurrency = 4

type automatedReviewOptions struct {
	annotations                diffsignal.Annotations
	reviewHistory              *reviewstate.Store
	reviewMemory               *embeddings.ReviewMemory
	forgeKind                  forge.Kind
	forgeAPIURL                string
	reviewHistoryScope         *reviewstate.IncrementalScope
	imageParts                 []model.ContentPart
	maxIterations              int
	maxIterationsExplicit      bool
	maxToolCalls               int
	maxToolCallsExplicit       bool
	maxVerificationCalls       int
	maxRetries                 int
	maxDiffBytes               int
	maxSupportingContextTokens int
	requestBudget              *agentloop.RequestBudget
	maxCostUSD                 float64
	tokenBudget                *agentloop.TokenBudget
	clearCostBudget            bool
	criticReserveUSD           float64
	approvalCritic             bool
	verificationTimeout        time.Duration
	// hostEvidenceTimeout caps the whole host verification phase that runs
	// before the model (--evidence-timeout, buckbot.host_evidence_timeout_seconds).
	hostEvidenceTimeout time.Duration
	// budgetPerKlocUSD and maxBudgetUSD scale maxCostUSD with review size (see
	// withSizeScaledBudget); costOverridden is set by --budget and --no-budget,
	// which are never rescaled.
	// requireVerification is the --require-verification flag value. The
	// configured policy fields come from buckbot.verification and
	// review.verification.declared.
	requireVerification     string
	userVerificationRequire string
	executeVerification     bool
	declaredVerification    []commands.DeclaredVerification
	// verification is the evidence report for the reviewed head, set before
	// any model call.
	verification     *commands.VerificationReport
	budgetPerKlocUSD float64
	maxBudgetUSD     float64
	costOverridden   bool
	// verificationTimeoutFloor keeps a configured/derived verification
	// timeout (see review.verification.runner in config) from being
	// shrunk back down by withExecutionPlan's rules-engine-derived default.
	// Zero applies no floor.
	verificationTimeoutFloor time.Duration
	// verificationWrapper and verificationParallelism mirror
	// config.ReviewVerificationRunnerConfig: see
	// oneshot.AgentRunOpts.VerificationWrapper/VerificationParallelism.
	verificationWrapper     []string
	verificationCleanup     []string
	verificationParallelism int
	explorationTimeout      time.Duration
	synthesisLead           time.Duration
	criticReserve           time.Duration
	criticMaxIterations     int
	criticMaxToolCalls      int
	criticExploration       time.Duration
	criticSynthesisLead     time.Duration
	sizeClass               string
	modelID                 string
	reasoningEffort         string
	reasoningMaxTokens      int
	maxOutputTokens         int
	outputTokenLimit        int
	reviewBehavior          *modelprofile.ReviewBehavior
	depth                   reviewDepth
	adaptiveCodexModel      bool
	adaptiveReasoning       bool
	engine                  *rules.Engine
	contextReady            func(context.Context, *commands.PRInfo, automatedReviewOptions) error

	// decisionsGate configures Gate 1 (see applyReviewDepthGate). Off
	// unless decisions.enabled and decisions.gates.review_depth.enabled
	// are both set.
	decisionsGate reviewDepthGateConfig

	// forceSinglePass and forceShards are CLI testing knobs (see -single-pass
	// and -shards on review-pr). forceShards > 0 partitions the diff by count;
	// forceSinglePass overrides it
	// back to exactly one shard covering the whole diff.
	forceSinglePass bool
	forceShards     int

	// concurrency bounds how many shards run at once; it never bounds shard
	// count. 0 uses defaultShardConcurrency.
	concurrency int

	// costPerMillionTokens feeds commands.ProjectShardCost's dollar
	// estimate. 0 skips the dollar projection (token/shard counts still
	// report) rather than fabricating a rate.
	costPerMillionTokens float64

	// postingGate configures the posted-review size gate (see
	// runPRReviewWithOptions's willPost parameter). A zero value (nil
	// CoreAssociations) means "unset"; postingGateOrDefault substitutes
	// commands.DefaultPostingGateConfig() in that case.
	postingGate commands.PostingGateConfig
}

func (opts automatedReviewOptions) postingGateOrDefault() commands.PostingGateConfig {
	if opts.postingGate.CoreAssociations == nil {
		return commands.DefaultPostingGateConfig()
	}
	return opts.postingGate
}

// buckbotPostingGateConfig builds the posting gate config from Buckbot's
// configuration section, falling back to commands.DefaultPostingGateConfig
// for any field left at its zero value.
func buckbotPostingGateConfig(cfg config.BuckbotConfig) commands.PostingGateConfig {
	gate := commands.DefaultPostingGateConfig()
	if len(cfg.PostingCoreAssociations) > 0 {
		gate.CoreAssociations = make(map[string]bool, len(cfg.PostingCoreAssociations))
		for _, association := range cfg.PostingCoreAssociations {
			association = strings.TrimSpace(association)
			if association != "" {
				gate.CoreAssociations[association] = true
			}
		}
	}
	if len(cfg.PostingAllowlist) > 0 {
		gate.AllowlistUsernames = make(map[string]bool, len(cfg.PostingAllowlist))
		for _, username := range cfg.PostingAllowlist {
			username = strings.ToLower(strings.TrimSpace(username))
			if username != "" {
				gate.AllowlistUsernames[username] = true
			}
		}
	}
	if cfg.PostingSizeThresholdBytes > 0 {
		gate.HighSignalByteThreshold = cfg.PostingSizeThresholdBytes
	}
	return gate
}

func defaultAutomatedReviewOptions(cfg *config.Config) automatedReviewOptions {
	if cfg == nil {
		return automatedReviewOptions{}
	}
	opts := automatedReviewOptions{
		maxIterations:              cfg.Buckbot.MaxReviewIterations,
		maxIterationsExplicit:      cfg.Buckbot.MaxReviewIterations > 0,
		maxToolCalls:               cfg.Buckbot.MaxToolCalls,
		maxToolCallsExplicit:       cfg.Buckbot.MaxToolCalls > 0,
		maxRetries:                 cfg.Buckbot.MaxValidationAttempts,
		maxDiffBytes:               cfg.Buckbot.MaxDiffBytes,
		maxSupportingContextTokens: cfg.Buckbot.MaxSupportingContextTokens,
		maxCostUSD:                 cfg.Buckbot.PerReviewBudgetUSD,
		hostEvidenceTimeout:        time.Duration(max(cfg.Buckbot.HostEvidenceTimeoutSeconds, 0)) * time.Second,
		userVerificationRequire:    cfg.Buckbot.Verification.Require,
		executeVerification:        cfg.Buckbot.Verification.Execute,
		declaredVerification:       declaredVerifications(cfg),
		budgetPerKlocUSD:           cfg.Buckbot.BudgetPerKlocUSD,
		maxBudgetUSD:               cfg.Buckbot.MaxReviewBudgetUSD,
		reasoningEffort:            resolveConfiguredReviewReasoning(cfg),
		adaptiveReasoning:          reviewReasoningIsAdaptive(cfg, reviewReasoningOverride()),
		depth:                      reviewDepthSpot,
		postingGate:                buckbotPostingGateConfig(cfg.Buckbot),
		decisionsGate:              reviewDepthGateConfigFromConfig(cfg),
	}
	if strings.TrimSpace(cfg.Buckbot.CriticModel) != "" {
		opts.criticReserveUSD = cfg.Buckbot.PerReviewBudgetUSD * 0.12
		opts.approvalCritic = true
	}

	runner := cfg.Review.Verification.Runner
	opts.verificationCleanup = append([]string(nil), runner.Cleanup...)
	if len(runner.Wrapper) > 0 {
		opts.verificationWrapper = append([]string(nil), runner.Wrapper...)
	}
	opts.verificationParallelism = runner.Parallelism
	switch {
	case runner.Timeout > 0:
		// An explicitly configured timeout always wins, whether or not a
		// wrapper is set.
		opts.verificationTimeoutFloor = runner.Timeout
	case len(runner.Wrapper) > 0:
		// A batched remote invocation can cover many packages; the fixed
		// local default (90s-2m, see resolveReviewExecutionPlan) would
		// produce the same fixed-timeout/INCONCLUSIVE failure mode this
		// feature exists to fix. remoteVerificationDefaultTimeout scales
		// that up without requiring explicit configuration.
		opts.verificationTimeoutFloor = remoteVerificationDefaultTimeout
	}
	return opts
}

// remoteVerificationDefaultTimeout is the floor applied to each
// verification command (or each batched wrapper invocation) when a remote
// verification wrapper is configured but review.verification.runner.timeout
// is not set explicitly. See reviewsandbox's own batchDefaultTimeout, which
// this matches: both exist so one remote invocation covering several
// packages gets a budget proportional to a batch, not a single package.
const remoteVerificationDefaultTimeout = 10 * time.Minute

func (defaults automatedReviewOptions) withOverrides(overrides automatedReviewOptions) automatedReviewOptions {
	if overrides.maxIterations > 0 {
		defaults.maxIterations = overrides.maxIterations
		defaults.maxIterationsExplicit = true
	}
	if overrides.maxIterationsExplicit {
		defaults.maxIterationsExplicit = true
	}
	if overrides.maxToolCalls > 0 {
		defaults.maxToolCalls = overrides.maxToolCalls
		defaults.maxToolCallsExplicit = true
	}
	if overrides.maxToolCallsExplicit {
		defaults.maxToolCallsExplicit = true
	}
	if overrides.outputTokenLimit > 0 {
		defaults.outputTokenLimit = overrides.outputTokenLimit
	}
	if overrides.requestBudget != nil {
		defaults.requestBudget = overrides.requestBudget
	}
	if overrides.maxRetries > 0 {
		defaults.maxRetries = overrides.maxRetries
	}
	if overrides.maxDiffBytes > 0 {
		defaults.maxDiffBytes = overrides.maxDiffBytes
	}
	if overrides.hostEvidenceTimeout > 0 {
		defaults.hostEvidenceTimeout = overrides.hostEvidenceTimeout
	}
	if strings.TrimSpace(overrides.requireVerification) != "" {
		defaults.requireVerification = overrides.requireVerification
	}
	if overrides.executeVerification {
		defaults.executeVerification = true
	}
	if overrides.maxSupportingContextTokens > 0 {
		defaults.maxSupportingContextTokens = overrides.maxSupportingContextTokens
	}
	if overrides.clearCostBudget {
		defaults.maxCostUSD = 0
		defaults.criticReserveUSD = 0
		defaults.costOverridden = true
	} else if overrides.maxCostUSD > 0 {
		defaults.costOverridden = true
		defaults.maxCostUSD = overrides.maxCostUSD
		if defaults.approvalCritic {
			defaults.criticReserveUSD = overrides.maxCostUSD * 0.12
		}
	}
	if len(overrides.imageParts) > 0 {
		defaults.imageParts = overrides.imageParts
	}
	if overrides.forceSinglePass {
		defaults.forceSinglePass = true
	}
	if overrides.forceShards > 0 {
		defaults.forceShards = overrides.forceShards
	}
	if overrides.concurrency > 0 {
		defaults.concurrency = overrides.concurrency
	}
	if overrides.depth != "" {
		defaults.depth = normalizedReviewDepth(overrides.depth)
	}
	if overrides.costPerMillionTokens > 0 {
		defaults.costPerMillionTokens = overrides.costPerMillionTokens
	}
	if overrides.decisionsGate.forceFullDepth {
		defaults.decisionsGate.forceFullDepth = true
	}
	if overrides.forgeKind != "" {
		defaults.forgeKind = overrides.forgeKind
	}
	if strings.TrimSpace(overrides.forgeAPIURL) != "" {
		defaults.forgeAPIURL = overrides.forgeAPIURL
	}
	if overrides.reviewMemory != nil {
		defaults.reviewMemory = overrides.reviewMemory
	}
	return defaults
}

func reviewContextProvidersForModel(modelID string) []commands.PRContextProvider {
	return reviewContextProvidersForBehavior(modelID, nil)
}

func reviewContextProvidersForBehavior(modelID string, behavior *modelprofile.ReviewBehavior) []commands.PRContextProvider {
	providers := []commands.PRContextProvider{knowledgehyphae.NewReviewContextProvider()}
	opts := automatedReviewOptions{modelID: modelID, reviewBehavior: behavior}
	if effective := effectiveReviewBehavior(opts); effective != nil && effective.WorkflowRiskSignals {
		providers = append(providers, commands.NewWorkflowRiskContextProvider())
	}
	return providers
}

func reviewSupportingContextBudget(modelID string, requested int) int {
	return reviewSupportingContextBudgetForBehavior(modelID, requested, nil)
}

func reviewSupportingContextBudgetForBehavior(modelID string, requested int, behavior *modelprofile.ReviewBehavior) int {
	if requested > 0 {
		return requested
	}
	opts := automatedReviewOptions{modelID: modelID, reviewBehavior: behavior}
	if effective := effectiveReviewBehavior(opts); effective != nil && effective.SupportingContextTokens > 0 {
		return effective.SupportingContextTokens
	}
	return 0
}

// runPRReviewWithOptions reviews prRef. willPost tells the posting-size gate
// whether this run's result will be written back to the pull request: a
// local/dry-run review (willPost=false) is always unrestricted, at any PR
// size and from any author, because its cost is the caller's own to spend.
// A posted review (willPost=true) that exceeds the gate's high-signal-byte
// threshold requires a core maintainer or owner author; otherwise it
// declines before running any shard (see commands.EvaluatePostingGate).
func runPRReviewWithOptions(ctx context.Context, prRef string, framework *oneshot.Framework, opts automatedReviewOptions, willPost bool) (result *reviewCommandResult, pr *commands.PRInfo, runErr error) {
	spinner := newReviewProgress("Fetching PR details...")
	spinner.Start()

	contextOpts := commands.DefaultPRContextOptions()
	contextOpts.Context = ctx
	contextOpts.Providers = reviewContextProvidersForBehavior(opts.modelID, opts.reviewBehavior)
	if opts.maxDiffBytes > 0 {
		contextOpts.MaxDiffBytes = opts.maxDiffBytes
	}
	if supportingContext := reviewSupportingContextBudgetForBehavior(opts.modelID, opts.maxSupportingContextTokens, opts.reviewBehavior); supportingContext > 0 {
		contextOpts.MaxSupportingContextTokens = supportingContext
	}
	prCtx, audit, err := commands.AssemblePRContextWithOptions(prRef, contextOpts)
	if err != nil {
		spinner.StopWithError(err.Error())
		return nil, nil, fmt.Errorf("assemble PR context: %w", err)
	}
	if err := opts.annotations.Validate(prCtx.RawDiff); err != nil {
		spinner.StopWithError(err.Error())
		return nil, prCtx.PR, err
	}
	// Resolve verification evidence before any model call. A required policy
	// with missing or failing evidence stops here and costs no tokens.
	verification, verifyErr := opts.resolveVerificationReport(ctx, verificationTarget{
		Files: prCtx.Files, Labels: prCtx.PR.Labels, HeadRev: prCtx.PR.HeadSHA,
		Checks: prCtx.Checks, ChecksOnHead: prCtx.ChecksOnHead(),
	})
	if verifyErr != nil {
		spinner.StopWithError("verification evidence check failed")
		return nil, prCtx.PR, verifyErr
	}
	opts.verification = verification
	spinner.SetMessage("Reviewing immutable PR head...")

	if willPost {
		gateCfg := opts.postingGateOrDefault()
		decision := commands.EvaluatePostingGate(gateCfg, true, prCtx.Shards, prCtx.PR.Author, prCtx.PR.AuthorAssoc, nil)
		if decision.Blocked {
			spinner.StopWithError("declined: pull request exceeds the posting size threshold")
			comment := commands.BuildDeclineComment(decision, gateCfg.HighSignalByteThreshold)
			return &reviewCommandResult{reviewText: comment, contextAudit: audit}, prCtx.PR, nil
		}
	}
	if opts.reviewHistory != nil {
		if strings.EqualFold(prCtx.CheckoutSHA, prCtx.PR.HeadSHA) && prCtx.CheckoutSHA != "" {
			if cwd, err := os.Getwd(); err == nil {
				opts.reviewHistoryScope, err = prepareIncrementalPRReview(ctx, opts.reviewHistory, cwd, prCtx.PR.Repository, prCtx.PR.Number, prCtx.PR.BaseSHA, prCtx.PR.HeadSHA)
				if err != nil {
					warnReviewLedger("read Buckbot review history", err)
				}
			}
		}
		started := time.Now()
		defer func() {
			if runErr != nil || result == nil || result.incomplete || result.parsed == nil {
				return
			}
			saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
			defer cancel()
			input := buckbotCompletedReviewInput{
				Forge: prCtx.PR.Host, Repository: prCtx.PR.Repository, PRNumber: prCtx.PR.Number,
				BaseSHA: prCtx.PR.BaseSHA, HeadSHA: prCtx.PR.HeadSHA, Depth: string(opts.depth), Model: opts.modelID,
				EvidenceDigest: prCtx.CIAdmission.Digest, Duration: time.Since(started), Parsed: result.parsed, Scope: opts.reviewHistoryScope,
			}
			if result.trace != nil {
				input.TokensUsed = result.trace.Tokens.Total()
				if !result.trace.CostUnknown {
					input.CostUSD = result.trace.Cost
				}
			}
			_, reconciled, err := recordCompletedReview(saveCtx, opts.reviewHistory, input)
			if err != nil {
				warnReviewLedger("save Buckbot review history", err)
			}
			if err == nil {
				recordBuckbotReviewMemory(saveCtx, opts.reviewMemory, prCtx.PR.Repository, prCtx.PR.Number, reconciled)
			}
		}()
	}
	shards := effectivePRShards(prCtx, opts)
	if len(shards.Shards) > 1 {
		return runPRReviewSharded(ctx, framework, opts, prCtx, audit, shards, spinner)
	}

	plan := resolveReviewExecutionPlan(opts.engine, rules.ReviewPlanFacts{
		FileCount:         len(prCtx.Files),
		DiffBytes:         len(prCtx.Diff),
		BlastRadius:       prCtx.CanopyBlastRadius,
		ContextIncomplete: prCtx.HasIncompleteContext(),
		HasFeedback:       prCtx.HasReviewFeedback(),
	})
	opts = opts.withExecutionPlan(plan)
	opts = opts.withSizeScaledBudget(countChangedLines(prCtx.Diff))
	opts = applyReviewDepthGate(ctx, opts, prCtx)
	opts = opts.withVerificationTargetBudget(prCtx.Files)
	if opts.contextReady != nil {
		if err := opts.contextReady(ctx, prCtx.PR, opts); err != nil {
			spinner.StopWithError(err.Error())
			return nil, prCtx.PR, fmt.Errorf("prepare posted review: %w", err)
		}
	}
	spinner.SetMessage(fmt.Sprintf("Running %s %s review with %s reasoning...", reviewDepthLabel(opts.depth), opts.sizeClass, opts.reasoningEffort))
	userPrompt := appendPRReviewHistory(commands.BuildPRPrompt(prCtx), opts.reviewHistoryScope, prCtx.Files) + opts.annotations.Prompt(nil)
	if memBlock := buildBuckbotMemoryPromptBlock(ctx, opts.reviewMemory, prCtx.PR.Repository, prCtx.Files, 6); memBlock != "" {
		userPrompt += "\n\n" + memBlock
	}
	userPrompt = withVerificationPrompt(appendReviewExecutionPlan(userPrompt, opts), opts.verification)
	reviewDef := commands.ReviewPRDef{
		SuppliedEvidenceOnly:        !opts.executeVerification,
		Verification:                opts.verification,
		ChangedFiles:                prCtx.Files,
		GeneratedFiles:              prCtx.GeneratedFiles,
		ContextIncomplete:           prCtx.HasIncompleteContext(),
		CIStatus:                    prCtx.PR.CIStatus,
		CIProvenance:                prCtx.CIProvenance,
		CIAdmission:                 prCtx.CIAdmission,
		CIAdmissionExpectation:      prCtx.CIAdmissionExpectation(),
		RequiresFeedbackDisposition: prCtx.HasReviewFeedback(),
		RequiredFeedbackIDs:         prCtx.RequiredFeedbackIDs(),
		MaxIterations:               opts.maxIterations,
		ApprovalCritic:              opts.approvalCritic,
		Depth:                       string(opts.depth),
	}
	opts = boundPRApprovalCritic(opts, reviewDef)
	fwResult, runErr := framework.RunAgent(ctx, reviewDef, oneshot.AgentRunOpts{
		UserPrompt:               userPrompt,
		ImageParts:               opts.imageParts,
		Audit:                    audit,
		MaxRetries:               opts.maxRetries,
		MaxIterations:            opts.maxIterations,
		MaxToolCalls:             opts.maxToolCalls,
		MaxVerificationCalls:     opts.maxVerificationCalls,
		MaxCostUSD:               opts.maxCostUSD,
		RequestBudget:            opts.requestBudget,
		TokenBudget:              opts.tokenBudget,
		ApprovalCriticReserveUSD: opts.criticReserveUSD,
		ApprovalCriticReserve:    enabledReviewDuration(opts.approvalCritic, opts.criticReserve),
		CriticMaxIterations:      opts.criticMaxIterations,
		CriticMaxToolCalls:       opts.criticMaxToolCalls,
		CriticExplorationTimeout: opts.criticExploration,
		CriticSynthesisLead:      opts.criticSynthesisLead,
		ExplorationTimeout:       opts.explorationTimeout,
		SynthesisLead:            opts.synthesisLead,
		VerificationTimeout:      opts.verificationTimeout,
		HostEvidenceTimeout:      opts.hostEvidenceTimeout,
		VerificationWrapper:      opts.verificationWrapper,
		VerificationCleanup:      opts.verificationCleanup,
		VerificationParallelism:  opts.verificationParallelism,
		ModelID:                  opts.modelID,
		ReasoningEffort:          opts.reasoningEffort,
		ReasoningMaxTokens:       opts.reasoningMaxTokens,
		MaxOutputTokens:          opts.maxOutputTokens,
		FixedOutputLimit:         opts.outputTokenLimit > 0,
		SnapshotPolicy: model.ReviewSnapshotPolicy{
			Mode:           model.ReviewSnapshotHead,
			ExpectedCommit: prCtx.PR.HeadSHA,
		},
	})

	if runErr != nil {
		spinner.StopWithError(runErr.Error())
		partial := reviewResultFromAgent(fwResult, audit)
		if strings.TrimSpace(partial.reviewText) != "" {
			partial.reviewText = appendVerificationSection(partial.reviewText, opts.verification)
			partial.reviewText = commands.AppendGeneratedSummary(partial.reviewText, prCtx.GeneratedGroups, opts.verification)
			return partial, prCtx.PR, fmt.Errorf("review failed: %w", runErr)
		}
		return nil, prCtx.PR, fmt.Errorf("review failed: %w", runErr)
	}
	spinner.SetMessage("Revalidating PR head...")
	if err := commands.RevalidatePRContextWithContext(ctx, prCtx); err != nil {
		spinner.StopWithError(err.Error())
		revalidationErr := fmt.Errorf("review target changed or could not be revalidated: %w", err)
		partial := reviewResultFromAgent(fwResult, audit)
		partial.incomplete = true
		partial.incompleteWhy = revalidationErr.Error()
		partial.reviewText = markIncompleteReview(partial.reviewText, partial.incompleteWhy)
		partial.parsed = nil
		return partial, prCtx.PR, revalidationErr
	}

	spinner.StopWithSuccess("PR review complete")
	complete := reviewResultFromAgent(fwResult, audit)
	complete.reviewText = appendVerificationSection(complete.reviewText, opts.verification)
	complete.reviewText = commands.AppendGeneratedSummary(complete.reviewText, prCtx.GeneratedGroups, opts.verification)
	return complete, prCtx.PR, nil
}

func boundPRApprovalCritic(opts automatedReviewOptions, def commands.ReviewPRDef) automatedReviewOptions {
	if !opts.approvalCritic || !def.AuthoritativeRemoteCIPasses() {
		return opts
	}
	opts.criticMaxIterations = 1
	opts.criticMaxToolCalls = 0
	return opts
}

// effectivePRShards decides the shard partitioning runPRReviewWithOptions
// reviews against: prCtx.Shards by default, forced to exactly one shard
// (opts.forceSinglePass) or a caller-chosen shard count (opts.forceShards),
// for testing. Shard count itself is otherwise derived purely from content
// (see diffsignal.PrioritizeShards) and never capped.
func effectivePRShards(prCtx *commands.PRContext, opts automatedReviewOptions) diffsignal.ShardResult {
	switch {
	case opts.forceSinglePass:
		return diffsignal.ShardResult{
			Shards:          []diffsignal.Shard{{Context: prCtx.Diff, Files: prCtx.LedgerFiles()}},
			LowSignal:       prCtx.Shards.LowSignal,
			Summary:         prCtx.Shards.Summary,
			HighSignalBytes: prCtx.Shards.HighSignalBytes,
			HighSignalFiles: prCtx.Shards.HighSignalFiles,
			Truncated:       prCtx.Shards.Truncated,
		}
	case opts.forceShards > 0 && prCtx.Shards.HighSignalBytes > 0:
		return diffsignal.PrioritizeShardsByCount(prCtx.RawDiff, opts.forceShards)
	default:
		return prCtx.Shards
	}
}

// runPRReviewSharded reviews a PR whose diff was fanned out into more than
// one shard: it projects and logs the cost before running anything, refuses
// (without running a single shard) if the projection exceeds a configured
// budget, runs every shard through a concurrency-bounded worker pool, and
// reduces the results into one final review. Every high-signal file is
// reviewed by exactly one shard; low-signal files and shards that never ran
// are never silently omitted from the final coverage ledger (see
// commands.MergeShardedPRReview).
func runPRReviewSharded(
	ctx context.Context,
	framework *oneshot.Framework,
	opts automatedReviewOptions,
	prCtx *commands.PRContext,
	audit *transparency.ContextAudit,
	shards diffsignal.ShardResult,
	spinner reviewProgress,
) (*reviewCommandResult, *commands.PRInfo, error) {
	concurrency := opts.concurrency
	if concurrency <= 0 {
		concurrency = defaultShardConcurrency
	}

	opts = opts.withSizeScaledBudget(countChangedLines(prCtx.Diff))
	projection := commands.ProjectShardCostWithContext(shards, prCtx, opts.costPerMillionTokens)
	if !quietMode {
		termOut.Dim("PR fan-out: %d shards, %d high-signal bytes across %d files, concurrency %d, ~%d estimated tokens",
			projection.ShardCount, projection.HighSignalBytes, projection.HighSignalFiles, concurrency, projection.EstimatedTotalTokens)
		if projection.EstimatedTotalCostUSD > 0 {
			termOut.Dim("Estimated shard review cost: $%.4f", projection.EstimatedTotalCostUSD)
		}
	}
	if !quietMode && opts.maxCostUSD > 0 && projection.EstimatedTotalCostUSD > opts.maxCostUSD {
		termOut.Dim("The $%.4f review budget may leave some shards incomplete", opts.maxCostUSD)
	}

	// Use the PR-wide plan for intake reporting and evaluate depth once.
	// Shard plans below still use the caller's unset limits as defaults.
	plan := resolveReviewExecutionPlan(opts.engine, rules.ReviewPlanFacts{
		FileCount:         len(prCtx.Files),
		DiffBytes:         len(prCtx.Diff),
		ContextIncomplete: prCtx.HasIncompleteContext(),
		HasFeedback:       prCtx.HasReviewFeedback(),
	})
	planOpts := opts.withExecutionPlan(plan)
	reasoningBeforeGate := planOpts.reasoningEffort
	planOpts = applyReviewDepthGate(ctx, planOpts, prCtx)
	gateLoweredReasoning := planOpts.reasoningEffort != reasoningBeforeGate
	if planOpts.contextReady != nil {
		if err := planOpts.contextReady(ctx, prCtx.PR, planOpts); err != nil {
			spinner.StopWithError(err.Error())
			return nil, prCtx.PR, fmt.Errorf("prepare posted review: %w", err)
		}
	}
	spinner.SetMessage(fmt.Sprintf("Running %s %d-shard review with %s reasoning...", reviewDepthLabel(opts.depth), len(shards.Shards), planOpts.reasoningEffort))

	shardResults := make([]*reviewCommandResult, len(shards.Shards))
	shardIncompleteErrors := make([]error, len(shards.Shards))
	shardSizes := make([]int, len(shards.Shards))
	for i, shard := range shards.Shards {
		shardSizes[i] = len(shard.Context)
	}
	allWeights := reviewShardWeights(shardSizes, prCtx.HasReviewFeedback())
	selectedCount := len(shards.Shards)
	if opts.requestBudget != nil {
		selectedCount = min(max(opts.requestBudget.Remaining(), 0), len(shards.Shards))
		if selectedCount < len(shards.Shards) {
			concurrency = 1
		}
	}
	weights := allWeights[:selectedCount]
	var selectedWeight float64
	for _, w := range weights {
		selectedWeight += w
	}
	budget := newReviewShardBudget(opts.maxCostUSD, weights)
	var tokenMu sync.Mutex
	remainingWeight := selectedWeight
	markBudgetExhausted := func(index int, shard diffsignal.Shard) {
		shardIncompleteErrors[index] = fmt.Errorf("shard %d: review model request budget exhausted before shard preparation; unreviewed files: %s", index+1, strings.Join(shard.Files, ", "))
	}
	for i := selectedCount; i < len(shards.Shards); i++ {
		markBudgetExhausted(i, shards.Shards[i])
	}
	run := func(shardCtx context.Context, shard diffsignal.Shard, index int) (*commands.ParsedReview, error) {
		if opts.requestBudget != nil && opts.requestBudget.Remaining() <= 0 {
			markBudgetExhausted(index, shard)
			return nil, nil
		}
		if err := shardCtx.Err(); err != nil {
			return nil, err
		}
		primary := index == 0
		shardPlan := resolveReviewExecutionPlan(opts.engine, rules.ReviewPlanFacts{
			FileCount:         len(shard.Files),
			DiffBytes:         len(shard.Context),
			ContextIncomplete: prCtx.HasIncompleteContext(),
			HasFeedback:       primary && prCtx.HasReviewFeedback(),
		})
		shardOpts := opts.withExecutionPlan(shardPlan)
		if opts.tokenBudget != nil {
			tokenMu.Lock()
			w := weights[index]
			rem := remainingWeight
			remainingWeight -= w
			child := opts.tokenBudget.ReserveShare(w, max(w, rem))
			tokenMu.Unlock()
			shardOpts.tokenBudget = child
			if child != nil {
				defer child.ReturnUnusedTo(opts.tokenBudget)
			}
		}
		if gateLoweredReasoning {
			shardOpts.reasoningEffort = lowerReasoningEffort(shardOpts.reasoningEffort)
		}
		shardOpts = shardOpts.withVerificationTargetBudget(shard.Files)
		if opts.maxCostUSD > 0 {
			shardOpts.maxCostUSD = budget.reserve(index)
			if shardOpts.maxCostUSD <= 0 {
				return nil, fmt.Errorf("review cost budget exhausted before shard %d", index+1)
			}
		}
		prompt := appendPRReviewHistory(commands.BuildPRShardPrompt(prCtx, shard, index, len(shards.Shards), primary), opts.reviewHistoryScope, shard.Files) + opts.annotations.Prompt(shard.Files)
		if memBlock := buildBuckbotMemoryPromptBlock(shardCtx, opts.reviewMemory, prCtx.PR.Repository, shard.Files, 6); memBlock != "" {
			prompt += "\n\n" + memBlock
		}
		var shardImageParts []model.ContentPart
		if primary {
			shardImageParts = opts.imageParts
		} else if len(opts.imageParts) > 0 {
			prompt += "\n\nThe primary shard reviews the user-supplied screenshots. Identify any conclusions about this diff that need visual evidence.\n"
		}
		prompt = withVerificationPrompt(appendReviewExecutionPlan(prompt, shardOpts), opts.verification)
		reviewDef := commands.ReviewPRDef{
			SuppliedEvidenceOnly:   !opts.executeVerification,
			Verification:           opts.verification,
			ChangedFiles:           shard.Files,
			ContextIncomplete:      prCtx.HasIncompleteContext(),
			CIStatus:               prCtx.PR.CIStatus,
			CIProvenance:           prCtx.CIProvenance,
			CIAdmission:            prCtx.CIAdmission,
			CIAdmissionExpectation: prCtx.CIAdmissionExpectation(),
			MaxIterations:          shardOpts.maxIterations,
			Depth:                  string(shardOpts.depth),
		}
		if primary {
			reviewDef.RequiresFeedbackDisposition = prCtx.HasReviewFeedback()
			reviewDef.RequiredFeedbackIDs = prCtx.RequiredFeedbackIDs()
		}
		fwResult, runErr := framework.RunAgent(shardCtx, reviewDef, oneshot.AgentRunOpts{
			UserPrompt:              prompt,
			ImageParts:              shardImageParts,
			MaxRetries:              opts.maxRetries,
			MaxIterations:           shardOpts.maxIterations,
			MaxToolCalls:            shardOpts.maxToolCalls,
			MaxVerificationCalls:    shardOpts.maxVerificationCalls,
			MaxCostUSD:              shardOpts.maxCostUSD,
			RequestBudget:           opts.requestBudget,
			TokenBudget:             shardOpts.tokenBudget,
			ExplorationTimeout:      shardOpts.explorationTimeout,
			SynthesisLead:           shardOpts.synthesisLead,
			VerificationTimeout:     shardOpts.verificationTimeout,
			VerificationWrapper:     shardOpts.verificationWrapper,
			VerificationCleanup:     shardOpts.verificationCleanup,
			VerificationParallelism: shardOpts.verificationParallelism,
			ModelID:                 shardOpts.modelID,
			ReasoningEffort:         shardOpts.reasoningEffort,
			ReasoningMaxTokens:      shardOpts.reasoningMaxTokens,
			MaxOutputTokens:         shardOpts.maxOutputTokens,
			FixedOutputLimit:        shardOpts.outputTokenLimit > 0,
			SnapshotPolicy: model.ReviewSnapshotPolicy{
				Mode:           model.ReviewSnapshotHead,
				ExpectedCommit: prCtx.PR.HeadSHA,
			},
		})
		shardResult := reviewResultFromAgent(fwResult, audit)
		shardResults[index] = shardResult
		if opts.maxCostUSD > 0 {
			if err := budget.settle(shardOpts.maxCostUSD, fwResult); err != nil {
				return nil, errors.Join(err, runErr)
			}
		}
		if runErr != nil {
			kind, _ := classifyReviewStop(runErr.Error())
			if kind == reviewStopOutputLimit || ((opts.maxCostUSD > 0 || opts.tokenBudget != nil || opts.requestBudget != nil) && kind == reviewStopBudget) {
				shardIncompleteErrors[index] = fmt.Errorf("shard %d: %w", index+1, runErr)
				return nil, nil
			}
			return nil, runErr
		}
		if shardResult.parsed == nil {
			return nil, fmt.Errorf("shard %d produced no parsed review", index+1)
		}
		return shardResult.parsed, nil
	}

	shardReviews, runErr := commands.RunPRShardsConcurrently(ctx, shards.Shards[:selectedCount], concurrency, run)
	runErr = errors.Join(runErr, errors.Join(shardIncompleteErrors...))
	if runErr != nil {
		spinner.StopWithError(runErr.Error())
		reviewErr := fmt.Errorf("sharded review failed: %w", runErr)
		return incompleteShardedPRReviewResult(audit, shardResults, reviewErr), prCtx.PR, reviewErr
	}

	merged, rendered := commands.MergeShardedPRReview(shardReviews, shards.LowSignal, prCtx.Files, commands.DefaultSynthesisFanIn)
	rendered = appendVerificationSection(rendered, opts.verification)
	rendered = commands.AppendGeneratedSummary(rendered, prCtx.GeneratedGroups, opts.verification)

	if err := commands.RevalidatePRContextWithContext(ctx, prCtx); err != nil {
		spinner.StopWithError(err.Error())
		revalidationErr := fmt.Errorf("review target changed or could not be revalidated: %w", err)
		return (&reviewCommandResult{
			reviewText:    rendered,
			incomplete:    true,
			incompleteWhy: revalidationErr.Error(),
			contextAudit:  audit,
			trace:         aggregatePRShardTraces(shardResults),
		}).withShardedReviewEvidence(shardResults), prCtx.PR, revalidationErr
	}

	spinner.StopWithSuccess(fmt.Sprintf("%d-shard PR review complete", len(shards.Shards)))
	return (&reviewCommandResult{
		reviewText:   rendered,
		parsed:       merged,
		contextAudit: audit,
		trace:        aggregatePRShardTraces(shardResults),
	}).withShardedReviewEvidence(shardResults), prCtx.PR, nil
}

func incompleteShardedPRReviewResult(audit *transparency.ContextAudit, shardResults []*reviewCommandResult, reviewErr error) *reviewCommandResult {
	result := &reviewCommandResult{
		reviewText:    renderIncompleteShardDrafts(shardResults),
		incomplete:    true,
		incompleteWhy: reviewErr.Error(),
		contextAudit:  audit,
		trace:         aggregatePRShardTraces(shardResults),
	}
	return result.withShardedReviewEvidence(shardResults)
}

func (result *reviewCommandResult) withShardedReviewEvidence(shardResults []*reviewCommandResult) *reviewCommandResult {
	if result == nil {
		return nil
	}
	for _, shardResult := range shardResults {
		if shardResult == nil {
			continue
		}
		result.attempts += shardResult.attempts
		result.primary += shardResult.primary
		result.criticAttempts += shardResult.criticAttempts
		result.hostEvidence += shardResult.hostEvidence
		result.hostPasses += shardResult.hostPasses
		result.hostNotApplicable += shardResult.hostNotApplicable
		result.toolEvidence = append(result.toolEvidence, shardResult.toolEvidence...)
		result.commandEvidence = append(result.commandEvidence, shardResult.commandEvidence...)
	}
	result.reviewText = appendReviewInfrastructureDiagnostics(result.reviewText, result.toolEvidence)
	if result.incomplete {
		result.reviewText = appendReviewEvidenceDiagnostics(result.reviewText, result.toolEvidence, result.commandEvidence)
		result.reviewText = appendReviewAttemptDiagnostics(result.reviewText, result.trace)
		result.reviewText = markIncompleteReview(result.reviewText, result.incompleteWhy)
		result.parsed = nil
	}
	return result
}

func aggregatePRShardTraces(shardResults []*reviewCommandResult) *transparency.Trace {
	var attempts []transparency.TraceAttempt
	for i, shardResult := range shardResults {
		if shardResult == nil {
			continue
		}
		attempts = append(attempts, shardTraceAttempts(i, shardResult.trace)...)
	}
	return transparency.AggregateTraceAttempts(attempts)
}

func shardTraceAttempts(shardIndex int, trace *transparency.Trace) []transparency.TraceAttempt {
	if trace == nil {
		return nil
	}
	prefix := fmt.Sprintf("shard %d", shardIndex+1)
	if len(trace.Attempts) == 0 {
		return []transparency.TraceAttempt{{Phase: prefix, Attempt: 1, Trace: trace}}
	}
	attempts := make([]transparency.TraceAttempt, 0, len(trace.Attempts))
	for _, attempt := range trace.Attempts {
		if attempt.Trace == nil {
			continue
		}
		phase := strings.TrimSpace(attempt.Phase)
		if phase == "" {
			phase = "attempt"
		}
		attempts = append(attempts, transparency.TraceAttempt{
			Phase:           prefix + "/" + phase,
			Attempt:         attempt.Attempt,
			ValidationError: attempt.ValidationError,
			Trace:           attempt.Trace,
		})
	}
	return attempts
}

func renderIncompleteShardDrafts(shardResults []*reviewCommandResult) string {
	var b strings.Builder
	b.WriteString("## Incomplete sharded review\n\n")
	b.WriteString("The sharded PR review did not complete. Completed shard drafts and execution evidence are preserved below for diagnosis only.\n")
	for i, shardResult := range shardResults {
		if shardResult == nil || strings.TrimSpace(shardResult.reviewText) == "" {
			continue
		}
		fmt.Fprintf(&b, "\n### Shard %d draft\n\n%s\n", i+1, strings.TrimSpace(shardResult.reviewText))
	}
	return b.String()
}

func writePRReviewOutput(outputFile, reviewText string, prInfo *commands.PRInfo) error {
	if outputFile != "" {
		if err := os.WriteFile(outputFile, []byte(reviewText), 0o644); err != nil {
			return fmt.Errorf("failed to write output file: %w", err)
		}
		termOut.Success("Review written to %s", outputFile)
		return nil
	}
	printPRReview(reviewText, prInfo)
	return nil
}

func printPRReview(reviewText string, prInfo *commands.PRInfo) {
	termOut.Newline()
	if prInfo != nil {
		termOut.Header(fmt.Sprintf("PR #%d: %s", prInfo.Number, prInfo.Title))
		termOut.Dim("By @%s · %s · CI: %s", prInfo.Author, prInfo.State, prInfo.CIStatus)
	} else {
		termOut.Header("PR REVIEW")
	}
	termOut.Newline()
	fmt.Println(reviewText)
}

// textOnlyReviewProviders cannot carry image attachments yet: the Codex CLI, the Agy CLI,
// native Anthropic, Google and Ollama transports turn each message into text
// (messageContentToText) and drop image parts, so a review would run without
// the pixels while the caller believes it saw them. Remove a provider from this
// list when its image conversion exists.
var textOnlyReviewProviders = map[string]bool{"codex": true, "agy": true, "anthropic": true, "google": true, "ollama": true}

// rejectImagesForTextOnlyProviders refuses --image when the primary or the
// critic model runs on a provider that cannot carry images, and names it.
func rejectImagesForTextOnlyProviders(images []model.ContentPart, providerOf func(string) string, adaptiveCodex bool, models ...string) error {
	if len(images) == 0 {
		return nil
	}
	if adaptiveCodex {
		return fmt.Errorf("--image is not supported with the codex provider: its transport drops image attachments; choose a model on another provider")
	}
	for _, id := range models {
		if strings.TrimSpace(id) == "" {
			continue
		}
		if provider := providerOf(id); textOnlyReviewProviders[provider] {
			return fmt.Errorf("--image is not supported with the %s provider (model %s): its transport drops image attachments; choose a model on another provider", provider, id)
		}
	}
	return nil
}

// checkReviewImages applies the image guard to the runtime of a review: its
// primary model, its critic and the adaptive Codex selector.
func checkReviewImages(images []model.ContentPart, runtime *reviewCommandRuntime) error {
	return rejectImagesForTextOnlyProviders(images, runtime.mgr.ProviderIDForModel, runtime.policy.adaptiveCodexModel, runtime.modelID, runtime.criticModel)
}
