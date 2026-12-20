package main

import (
	"context"
	"flag"
	"fmt"
	"math"
	"os"
	"strconv"
	"strings"
	"time"

	"golang.org/x/term"

	"m31labs.dev/buckley/pkg/agentloop"
	"m31labs.dev/buckley/pkg/config"
	"m31labs.dev/buckley/pkg/diffsignal"
	"m31labs.dev/buckley/pkg/execmode"
	"m31labs.dev/buckley/pkg/model"
	"m31labs.dev/buckley/pkg/modelprofile"
	"m31labs.dev/buckley/pkg/oneshot"
	"m31labs.dev/buckley/pkg/oneshot/commands"
	"m31labs.dev/buckley/pkg/protocol"
	"m31labs.dev/buckley/pkg/rules"
	"m31labs.dev/buckley/pkg/storage"
	"m31labs.dev/buckley/pkg/terminal"
	"m31labs.dev/buckley/pkg/tool"
	"m31labs.dev/buckley/pkg/transparency"
)

type reviewCommandOptions struct {
	annotations         diffsignal.Annotations
	projectMode         bool
	scope               string
	baseBranch          string
	includeUnstaged     bool
	untrackedPaths      []string
	verbose             bool
	showCost            bool
	model               string
	backend             string
	effort              string
	criticModel         string
	timeout             time.Duration
	outputFile          string
	interactive         bool
	budgetUSD           float64
	budgetTokens        config.TokenBudget
	noBudget            bool
	maxTurns            int
	maxModelRequests    int
	outputTokenLimit    int
	maxToolCalls        int
	maxDiff             int
	evidenceTimeout     time.Duration
	requireVerification string
	runVerification     bool
	maxRetries          int
	depth               reviewDepth
}

type reviewCommandRuntime struct {
	mgr             *model.Manager
	registry        *tool.Registry
	ledger          *transparency.CostLedger
	framework       *oneshot.Framework
	modelID         string
	criticModel     string // "" when the critic runs on the primary route
	reasoningEffort string
	policy          automatedReviewOptions
	durableCleanup  func()
}

type reviewCommandResult struct {
	snapshot          *model.ReviewSnapshot
	baseSHA           string
	reviewRef         string
	reviewText        string
	parsed            *commands.ParsedReview
	trace             *transparency.Trace
	contextAudit      *transparency.ContextAudit
	attempts          int
	primary           int
	criticAttempts    int
	hostEvidence      int
	hostPasses        int
	hostFailures      int
	hostNotApplicable int
	toolEvidence      []oneshot.AgentToolCall
	commandEvidence   []model.CommandExecutionEvidence
	incomplete        bool
	incompleteWhy     string
}

// reviewProgress keeps model-review output machine-readable when the caller
// requests quiet mode or redirects stdout, while preserving the interactive spinner.
type reviewProgress interface {
	Start()
	SetMessage(string)
	StopWithSuccess(string)
	StopWithError(string)
}

type silentReviewProgress struct{}

var reviewOutputIsTerminalFn = func() bool { return term.IsTerminal(int(os.Stdout.Fd())) }

func (silentReviewProgress) Start()                 {}
func (silentReviewProgress) SetMessage(string)      {}
func (silentReviewProgress) StopWithSuccess(string) {}
func (silentReviewProgress) StopWithError(string)   {}

func newReviewProgress(message string) reviewProgress {
	if quietMode || !reviewOutputIsTerminalFn() {
		return silentReviewProgress{}
	}
	return terminal.NewSpinner(message)
}

func registerReviewTokenBudgetFlag(fs *flag.FlagSet, target *config.TokenBudget) {
	fs.Func("budget-tokens", "review allowance <input>:<output> such as 2M:200k, counted in tokens on known zero-price routes and converted to a dollar cap on paid routes", func(value string) error {
		parsed, err := config.ParseTokenBudget(value)
		if err != nil {
			return err
		}
		*target = parsed
		return nil
	})
}

func parseReviewCommandOptions(args []string) (reviewCommandOptions, error) {
	fs := flag.NewFlagSet("review", flag.ContinueOnError)
	var annotations diffsignal.Annotations
	fs.Var(&annotations, "annotate", "attach a question to an added line as path:line:note (repeatable)")
	projectMode := fs.Bool("project", false, "review the entire project instead of branch diff")
	scope := fs.String("scope", commands.ReviewScopeWorktree, "review scope: worktree, branch, or changes")
	baseBranch := fs.String("base", "", "base branch to compare against (default: auto-detect main/master)")
	includeUnstaged := fs.Bool("unstaged", true, "include unstaged changes in review")
	var untrackedPaths stringSliceFlag
	fs.Var(&untrackedPaths, "include-untracked", "include one untracked repository-relative text path in model input (repeatable; review for secrets)")
	verbose := fs.Bool("verbose", false, "show full context and reasoning")
	showCost := fs.Bool("cost", true, "show token/cost breakdown")
	modelFlag := fs.String("model", "", "model to use; codex/auto scales Luna to Terra to Sol")
	backendFlag := fs.String("backend", "", "review backend: api, codex, or antigravity/agy (default: BUCKLEY_REVIEW_BACKEND, BUCKLEY_ONESHOT_BACKEND, or api)")
	effortFlag := fs.String("effort", "", "reasoning effort: low, medium, high, xhigh, or max (default: BUCKLEY_EFFORT_REVIEW, BUCKLEY_ONESHOT_EFFORT, or config)")
	criticModel := fs.String("critic-model", "", "opt-in approval critic model for large or business-critical reviews")
	timeout := fs.Duration("timeout", reviewTimeoutDefault(), "total review timeout (project reviews default to 20m)")
	outputFile := fs.String("output", "", "write review to file instead of stdout")
	interactive := fs.Bool("interactive", true, "show a menu to fix findings; only when standard input and output are terminals")
	noInteractive := fs.Bool("no-interactive", false, "disable interactive mode")
	budgetUSD := fs.Float64("budget", 0, "maximum model spend in USD (0 = configured policy; defaults to uncapped)")
	var budgetTokens config.TokenBudget
	registerReviewTokenBudgetFlag(fs, &budgetTokens)
	noBudget := fs.Bool("no-budget", false, "ignore a configured review cost cap for this run")
	maxTurns := fs.Int("max-turns", 0, "hard model turn limit per review pass (0 = adaptive)")
	maxToolCalls := fs.Int("max-tool-calls", 0, "maximum inspection/verification tool calls per review pass (0 = unlimited)")
	outputTokenLimit := fs.Int("max-output-tokens", 0, "maximum completion tokens per model request, including reasoning (0 = adaptive)")
	maxModelRequests := fs.Int("max-model-requests", 0, "maximum model requests across the whole review, including shards, retries, synthesis, and critic (0 = unlimited)")
	maxDiff := fs.Int("max-diff-bytes", 0, "maximum prioritized diff bytes (0 = Buckbot default)")
	requireVerification := fs.String("require-verification", "", "evidence required before the review starts: none, receipt, or receipt-or-ci (overrides config)")
	runVerification := fs.Bool("run-verification", false, "let the review run build and test commands in its sandbox (off by default, not recommended: record receipts with `buckley verify record` instead)")
	evidenceTimeout := fs.Duration("evidence-timeout", 0, "cap on host verification before the model runs (0 = half of the time left; the model keeps at least a quarter)")
	maxRetries := fs.Int("max-validation-attempts", 0, "maximum schema-validation attempts (0 = Buckbot default)")
	depthFlag := fs.String("depth", string(reviewDepthSpot), "review depth: spot, balanced, or in-depth")
	inDepth := fs.Bool("in-depth", false, "alias for --depth in-depth")

	if err := fs.Parse(args); err != nil {
		return reviewCommandOptions{}, err
	}
	backend, err := resolveReviewBackend(*backendFlag)
	if err != nil {
		return reviewCommandOptions{}, err
	}
	effort, err := resolveOneshotEffort("review", *effortFlag)
	if err != nil {
		return reviewCommandOptions{}, err
	}
	timeoutWasSet := false
	fs.Visit(func(flag *flag.Flag) {
		if flag.Name == "timeout" {
			timeoutWasSet = true
		}
	})
	if *projectMode && !timeoutWasSet {
		*timeout = defaultProjectReviewTimeout
	}
	if *budgetUSD < 0 || math.IsNaN(*budgetUSD) || math.IsInf(*budgetUSD, 0) {
		return reviewCommandOptions{}, fmt.Errorf("--budget must be zero or greater")
	}
	if *maxToolCalls < 0 {
		return reviewCommandOptions{}, fmt.Errorf("--max-tool-calls must be zero or greater")
	}
	if *outputTokenLimit < 0 {
		return reviewCommandOptions{}, fmt.Errorf("--max-output-tokens must be zero or greater")
	}
	if *maxModelRequests < 0 {
		return reviewCommandOptions{}, fmt.Errorf("--max-model-requests must be zero or greater")
	}
	if *noBudget && *budgetUSD > 0 {
		return reviewCommandOptions{}, fmt.Errorf("--no-budget cannot be combined with --budget")
	}
	if *noBudget && !budgetTokens.IsZero() {
		return reviewCommandOptions{}, fmt.Errorf("--no-budget cannot be combined with --budget-tokens")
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
			return reviewCommandOptions{}, fmt.Errorf("--in-depth cannot be combined with --depth %q", *depthFlag)
		}
		*depthFlag = string(reviewDepthInDepth)
	} else if *inDepth {
		*depthFlag = string(reviewDepthInDepth)
	}
	depth, err := parseReviewDepth(*depthFlag)
	if err != nil {
		return reviewCommandOptions{}, err
	}

	if *projectMode && len(annotations) > 0 {
		return reviewCommandOptions{}, fmt.Errorf("--annotate requires a diff review")
	}
	opts := reviewCommandOptions{
		annotations:         annotations,
		projectMode:         *projectMode,
		scope:               *scope,
		baseBranch:          *baseBranch,
		includeUnstaged:     *includeUnstaged,
		untrackedPaths:      append([]string(nil), untrackedPaths...),
		verbose:             *verbose,
		showCost:            *showCost,
		model:               *modelFlag,
		backend:             backend,
		effort:              effort,
		criticModel:         *criticModel,
		timeout:             *timeout,
		outputFile:          *outputFile,
		interactive:         *interactive,
		budgetUSD:           *budgetUSD,
		budgetTokens:        budgetTokens,
		noBudget:            *noBudget,
		maxTurns:            *maxTurns,
		maxModelRequests:    *maxModelRequests,
		outputTokenLimit:    *outputTokenLimit,
		maxToolCalls:        *maxToolCalls,
		maxDiff:             *maxDiff,
		evidenceTimeout:     *evidenceTimeout,
		requireVerification: *requireVerification,
		runVerification:     *runVerification,
		maxRetries:          *maxRetries,
		depth:               depth,
	}
	if *noInteractive {
		opts.interactive = false
	}
	if len(opts.untrackedPaths) > 0 && (opts.projectMode || normalizeReviewCommandScope(opts.scope) != commands.ReviewScopeWorktree || !opts.includeUnstaged) {
		return reviewCommandOptions{}, fmt.Errorf("--include-untracked requires --scope worktree, --unstaged=true, and non-project review")
	}
	return opts, nil
}

func resolveReviewBackendModelOverride(backend, explicitModel string) string {
	explicitModel = strings.TrimSpace(explicitModel)
	switch backend {
	case oneshot.CLIBackendAntigravity:
		if explicitModel == "" {
			return "agy/default"
		}
		if strings.HasPrefix(explicitModel, "agy/") {
			return explicitModel
		}
		explicitModel = strings.TrimPrefix(explicitModel, "antigravity/")
		explicitModel = strings.TrimPrefix(explicitModel, "google/")
		return "agy/" + explicitModel
	case oneshot.CLIBackendCodex:
		if explicitModel == "" {
			return "codex/auto"
		}
		if strings.HasPrefix(explicitModel, "codex/") {
			return explicitModel
		}
		explicitModel = strings.TrimPrefix(explicitModel, "openai/")
		return "codex/" + explicitModel
	default:
		return explicitModel
	}
}

// runReviewCommand performs code review on a branch or project.
func runReviewCommand(args []string) (returnErr error) {
	started := time.Now()
	if len(args) > 0 && args[0] == "ledger" {
		return runReviewLedgerCommand(args[1:])
	}
	sweepStaleReviewWorkspaces()

	opts, err := parseReviewCommandOptions(args)
	if err != nil {
		return err
	}
	defer routeDiagnosticsAwayFromRedirectedOutput()()
	ctx, cancel := newReviewCommandContext(time.Now(), opts.timeout)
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
	if archive != nil {
		record := reviewLedgerIdentity(started, "", opts.baseBranch, resolveReviewModel(cfg))
		if opts.projectMode {
			record.BaseSHA = ""
		}
		defer func() { finishReviewLedger(archive, record, result, nil, returnErr) }()
	}
	if err != nil {
		return fmt.Errorf("init dependencies: %w", err)
	}
	installReviewGeneratedResolver(cfg, true)
	runtime, err := newReviewCommandRuntime(ctx, cfg, mgr, store, opts.effort)
	if err != nil {
		return fmt.Errorf("initialize review runtime: %w", err)
	}
	defer runtime.Close()

	if err := ctx.Err(); err != nil {
		return fmt.Errorf("review deadline exhausted during initialization: %w", err)
	}

	if !quietMode {
		printReviewModelSelection(runtime)
		if runtime.policy.adaptiveReasoning {
			termOut.Dim("Reasoning effort: adaptive by model and review size")
		} else if runtime.reasoningEffort != "" {
			termOut.Dim("Reasoning effort: %s", runtime.reasoningEffort)
		}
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
		maxIterations:         opts.maxTurns,
		maxIterationsExplicit: opts.maxTurns > 0,
		maxToolCalls:          opts.maxToolCalls,
		maxToolCallsExplicit:  opts.maxToolCalls > 0,
		outputTokenLimit:      opts.outputTokenLimit,
		requestBudget:         requestBudget,
		maxRetries:            opts.maxRetries,
		maxDiffBytes:          opts.maxDiff,
		hostEvidenceTimeout:   opts.evidenceTimeout,
		requireVerification:   opts.requireVerification,
		executeVerification:   opts.runVerification,
		maxCostUSD:            explicitBudgetUSD,
		clearCostBudget:       opts.noBudget,
		depth:                 opts.depth,
		annotations:           opts.annotations,
	})
	if !opts.projectMode {
		if err := runtime.preflightApprovalCritic(policy); err != nil {
			return err
		}
	}
	var reviewErr error
	result, reviewErr = runReviewWithPolicy(ctx, opts, runtime.framework, policy)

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

	if err := writeReviewOutput(opts.outputFile, result.reviewText); err != nil {
		return err
	}

	if opts.showCost && result.trace != nil {
		printReviewCost(result.trace, runtime.ledger)
	}

	if reviewMenuWanted(opts) {
		parsed := result.parsed
		if parsed == nil {
			parsed = commands.ParseReview(result.reviewText)
		}
		if parsed != nil && len(parsed.Findings) > 0 {
			runReviewMenu(ctx, parsed, runtime.mgr, runtime.registry, runtime.modelID, runtime.reasoningEffort, runtime.ledger, opts.timeout)
		}
	}

	return nil
}

// reviewMenuWanted reports whether to show the menu that fixes findings after
// the review. The menu reads its answers from standard input, and its choices
// let a model edit the working tree. Without a terminal there is nobody to
// answer: an open pipe made the command wait, and piped text could be read as
// a choice and start a fix. So the menu needs a terminal on both ends, and a
// script or an agent gets the review without passing --no-interactive.
func reviewMenuWanted(opts reviewCommandOptions) bool {
	return opts.interactive && opts.outputFile == "" && stdinIsTerminalFn() && reviewOutputIsTerminalFn()
}

// salvageIncompleteReview writes the artifact from a review run that failed
// validation, then returns the error to report.
//
// The artifact cannot be mistaken for a verdict. reviewResultFromAgent stamps
// it with markIncompleteReview, which states that it is not a merge verdict and
// must not be used as an approval, and it leaves parsed nil so no verdict is
// derived from it. Both the approval gate and the GitHub post sit on the
// reviewErr == nil path and stay unreachable here, and the command still exits
// non-zero.
//
// Discarding the text instead destroys completed work the caller has already
// paid for. A run that spends several hundred thousand tokens and then fails one
// schema check should still show how far it got.
func salvageIncompleteReview(outputFile string, reviewErr error, result *reviewCommandResult) error {
	if result == nil || !result.incomplete || strings.TrimSpace(result.reviewText) == "" {
		return reviewCommandFailure(reviewErr, result)
	}
	reason := strings.TrimSpace(result.incompleteWhy)
	if reason == "" && reviewErr != nil {
		reason = reviewErr.Error()
	}
	kind, code := classifyReviewStop(reason)
	writeErr := writeReviewOutput(outputFile, result.reviewText)
	if writeErr != nil {
		if _, stdoutErr := fmt.Fprintln(os.Stdout, result.reviewText); stdoutErr != nil {
			if outputFile != "" {
				return withExitCode(
					fmt.Errorf("%w; also failed to write salvaged review to %s: %w; also failed to write salvaged review to standard output: %w (stop reason: %s, exit %d)", reviewErr, outputFile, writeErr, stdoutErr, kind, code),
					code,
				)
			}
			return fmt.Errorf("%w; also failed to write salvaged review: %w; also failed to write salvaged review to standard output: %w", reviewErr, writeErr, stdoutErr)
		}
		if outputFile != "" {
			return withExitCode(
				fmt.Errorf("%w; also failed to write salvaged review to %s: %w; incomplete review salvaged to standard output (stop reason: %s, exit %d)", reviewErr, outputFile, writeErr, kind, code),
				code,
			)
		}
		return fmt.Errorf("%w; also failed to write salvaged review: %w; incomplete review salvaged to standard output (stop reason: %s, exit %d)", reviewErr, writeErr, kind, code)
	}
	return withExitCode(
		fmt.Errorf("%w; incomplete review salvaged%s (stop reason: %s, exit %d)", reviewErr, reviewSalvageDestination(outputFile), kind, code),
		code,
	)
}

// reviewCommandFailure keeps incomplete model output out of the review
// channel. A rejected pass may retain diagnostics for telemetry, but it is
// never written or printed as a caveated review artifact.
func reviewCommandFailure(reviewErr error, result *reviewCommandResult) error {
	if result != nil && result.incomplete {
		return fmt.Errorf("%w; incomplete review discarded; no review was emitted", reviewErr)
	}
	return reviewErr
}

func applyReviewCriticModelOverride(cfg *config.Config, modelID string) {
	if cfg == nil {
		return
	}

	explicitModel := strings.TrimSpace(modelID)
	if explicitModel != "" {
		cfg.Buckbot.CriticModel = explicitModel
		disableConfiguredModelFallbacks(cfg, explicitModel)
		modelID = explicitModel
	} else {
		modelID = strings.TrimSpace(cfg.Buckbot.CriticModel)
	}
	if modelID == "" {
		return
	}

	normalized, _ := config.SplitReasoningSuffix(modelID)
	switch {
	case strings.HasPrefix(normalized, "codex/"):
		cfg.Providers.Codex.Enabled = true
		if cfg.Providers.ModelRouting == nil {
			cfg.Providers.ModelRouting = make(map[string]string)
		}
		cfg.Providers.ModelRouting["codex/"] = "codex"
		for _, configured := range cfg.Providers.Codex.Models {
			if strings.TrimSpace(configured) == normalized {
				return
			}
		}
		cfg.Providers.Codex.Models = append(cfg.Providers.Codex.Models, normalized)
	case strings.HasPrefix(normalized, "agy/"):
		cfg.Providers.Agy.Enabled = true
		if strings.TrimSpace(cfg.Providers.Agy.Command) == "" {
			cfg.Providers.Agy.Command = cliCommandForBackend(oneshot.CLIBackendAntigravity)
		}
		if cfg.Providers.ModelRouting == nil {
			cfg.Providers.ModelRouting = make(map[string]string)
		}
		cfg.Providers.ModelRouting["agy/"] = "agy"
		for _, configured := range cfg.Providers.Agy.Models {
			if strings.TrimSpace(configured) == normalized {
				return
			}
		}
		cfg.Providers.Agy.Models = append(cfg.Providers.Agy.Models, normalized)
	}
}

func newReviewCommandRuntime(ctx context.Context, cfg *config.Config, mgr *model.Manager, store *storage.Store, effort string) (*reviewCommandRuntime, error) {
	modelID, cfg := resolveOneshotModelWithEffort(cfg, effort, resolveReviewModel)
	if modelID == "" {
		return nil, fmt.Errorf("no review model configured")
	}
	privacyFallback, err := model.ParseOpenRouterPrivacyFallback(cfg.Buckbot.OpenRouterPrivacyFallback)
	if err != nil {
		return nil, err
	}
	if err := mgr.SetOpenRouterPrivacyFallback(privacyFallback); err != nil {
		return nil, fmt.Errorf("configure OpenRouter privacy fallback: %w", err)
	}
	explicitReasoning := effort
	if explicitReasoning == "" {
		explicitReasoning = reviewReasoningOverride()
	}
	reasoningEffort := resolveReviewReasoningEffort(ctx, cfg, mgr, modelID, explicitReasoning)
	arbEngine, err := rules.NewDefaultEngine()
	if err != nil {
		return nil, fmt.Errorf("initialize rules engine: %w", err)
	}

	ledger := transparency.NewCostLedger()
	registry := tool.NewRegistry()
	if cwd, err := os.Getwd(); err == nil {
		registry.ConfigureContainers(cfg, cwd)
	}

	runnerConfig := oneshot.AgentRunnerConfig{
		Models:          mgr,
		Registry:        registry,
		Ledger:          ledger,
		ModelID:         modelID,
		ReasoningEffort: reasoningEffort,
	}
	var durableCleanup func()
	if execmode.DetectIsolation() == execmode.IsolationBwrap {
		stores, cleanup, openErr := openGoalStores()
		if openErr != nil {
			_ = registry.Close()
			return nil, fmt.Errorf("open review code-mode stores: %w", openErr)
		}
		durableCleanup = cleanup
		runnerConfig.ReviewRunLedger = stores.ledger
		runnerConfig.ReviewEvidence = stores.evidence
	}
	agentRunner := oneshot.NewAgentRunner(runnerConfig)
	framework := oneshot.NewFramework(nil, arbEngine).WithAgentRunner(agentRunner)
	policy := defaultAutomatedReviewOptions(cfg)
	policy.modelID = modelID
	policy.adaptiveCodexModel = isAdaptiveCodexReviewSelector(resolveReviewModelSelector(cfg))
	policy.reasoningEffort = reasoningEffort
	policy.adaptiveReasoning = reviewReasoningIsAdaptive(cfg, explicitReasoning)
	policy.engine = arbEngine
	if effort != "" {
		policy.decisionsGate.forceFullDepth = true
	}
	if behavior, found, err := reviewBehaviorProfile(cfg, mgr, store, modelID, policy.adaptiveCodexModel); err != nil {
		_ = registry.Close()
		if durableCleanup != nil {
			durableCleanup()
		}
		return nil, fmt.Errorf("resolve review behavior profile: %w", err)
	} else if found {
		policy.reviewBehavior = behavior
	}
	criticModel, criticReasoning, dedicatedCritic := resolveReviewCriticRuntime(ctx, cfg, mgr, modelID, reasoningEffort)
	if dedicatedCritic {
		criticRunner := oneshot.NewAgentRunner(oneshot.AgentRunnerConfig{
			Models:          mgr,
			Registry:        registry,
			Ledger:          ledger,
			ModelID:         criticModel,
			ReasoningEffort: criticReasoning,
			ReviewRunLedger: runnerConfig.ReviewRunLedger,
			ReviewEvidence:  runnerConfig.ReviewEvidence,
		})
		framework = framework.WithApprovalCriticRunner(criticRunner)
		policy.criticReserveUSD = policy.maxCostUSD * 0.12
	} else {
		policy.criticReserveUSD = 0
	}

	return &reviewCommandRuntime{
		mgr:             mgr,
		registry:        registry,
		ledger:          ledger,
		framework:       framework,
		modelID:         modelID,
		criticModel:     map[bool]string{true: criticModel, false: ""}[dedicatedCritic],
		reasoningEffort: reasoningEffort,
		policy:          policy,
		durableCleanup:  durableCleanup,
	}, nil
}

func reviewBehaviorProfile(cfg *config.Config, mgr *model.Manager, store *storage.Store, modelID string, adaptiveModel bool) (*modelprofile.ReviewBehavior, bool, error) {
	modelID = strings.TrimSpace(modelID)
	if adaptiveModel || cfg == nil || strings.ToLower(strings.TrimSpace(cfg.AdaptiveProtocol.Mode)) != protocol.ModeDynamic {
		return nil, false, nil
	}
	if source, ok := cfg.AdaptiveProtocol.Profiles[modelID]; ok {
		profile, err := protocolProfileFromConfig(modelID, mgr, source)
		if err != nil || profile.Review == nil {
			return nil, profile.Review != nil, err
		}
		return modelprofile.NormalizeReviewBehavior(profile.Review), true, nil
	}
	if store == nil {
		return nil, false, nil
	}
	profile, found, err := storage.NewBehaviorProfileStore(store).Promoted(context.Background(), modelID)
	if err != nil || !found || profile.Review == nil {
		return nil, found && profile.Review != nil, err
	}
	return modelprofile.NormalizeReviewBehavior(profile.Review), true, nil
}

func resolveReviewCriticRuntime(ctx context.Context, cfg *config.Config, checker model.ReasoningChecker, primaryModel, primaryReasoning string) (string, string, bool) {
	criticModel := ""
	if cfg != nil {
		criticModel = strings.TrimSpace(cfg.Buckbot.CriticModel)
	}
	criticModel, explicitReasoning := config.SplitReasoningSuffix(criticModel)
	if criticModel == "" {
		return "", "", false
	}
	criticReasoning := resolveReviewReasoningEffort(ctx, cfg, checker, criticModel, explicitReasoning)
	primaryModelAdaptive := isAdaptiveCodexReviewSelector(resolveReviewModelSelector(cfg))
	primaryReasoningAdaptive := reviewReasoningIsAdaptive(cfg, reviewReasoningOverride())
	dedicated := criticModel != primaryModel || primaryModelAdaptive ||
		(explicitReasoning != "" && (primaryReasoningAdaptive || criticReasoning != primaryReasoning))
	return criticModel, criticReasoning, dedicated
}

func (r *reviewCommandRuntime) preflightApprovalCritic(policy automatedReviewOptions) error {
	providerID := r.mgr.ProviderIDForModel(r.criticModel)
	if !policy.approvalCritic || policy.maxCostUSD <= 0 || r.criticModel == "" || providerID == "codex" || providerID == "agy" {
		return nil
	}
	if _, err := r.mgr.GetModelInfo(r.criticModel); err != nil {
		return fmt.Errorf("approval critic %q is unavailable for a cost-bounded review: %w; configure --critic-model with an available model before retrying; no model call was made", r.criticModel, err)
	}
	return nil
}

func (r *reviewCommandRuntime) Close() {
	if r == nil {
		return
	}
	if r.registry != nil {
		_ = r.registry.Close()
	}
	if r.durableCleanup != nil {
		r.durableCleanup()
	}
}

func reviewReasoningOverride() string {
	rawModelID := strings.TrimSpace(modelOverrideFlag)
	if rawModelID == "" {
		rawModelID = strings.TrimSpace(os.Getenv("BUCKLEY_MODEL_REVIEW"))
	}
	if rawModelID == "" {
		return ""
	}
	_, effort := config.SplitReasoningSuffix(rawModelID)
	return effort
}

func resolveReviewModelSelector(cfg *config.Config) string {
	modelID := strings.TrimSpace(modelOverrideFlag)
	if modelID == "" {
		modelID = strings.TrimSpace(os.Getenv("BUCKLEY_MODEL_REVIEW"))
	}
	if modelID == "" && cfg != nil {
		modelID = strings.TrimSpace(cfg.Buckbot.Model)
	}
	if modelID == "" && cfg != nil {
		modelID = strings.TrimSpace(cfg.Models.Review)
	}
	if modelID == "" && cfg != nil {
		modelID = strings.TrimSpace(cfg.Models.Execution)
	}
	return modelID
}

func resolveReviewModel(cfg *config.Config) string {
	modelID := resolveReviewModelSelector(cfg)
	if isAdaptiveCodexReviewSelector(modelID) {
		return codexReviewModelStandard
	}
	return normalizeModelIDWithReasoning(cfg, modelID)
}

func printReviewModelSelection(runtime *reviewCommandRuntime) {
	if runtime.policy.adaptiveCodexModel {
		termOut.Dim("Using model: Codex adaptive (Luna → Terra → Sol)")
		return
	}
	termOut.Dim("Using model: %s", runtime.modelID)
	for _, line := range reviewRouteLines(runtime.mgr, runtime.modelID, runtime.criticModel) {
		termOut.Dim("%s", line)
	}
}

// routeResolver is the part of model.Manager that names where a model's calls go.
type routeResolver interface {
	ResolveModelRoute(modelID string) (model.ModelRoute, error)
}

// reviewRouteLines names, once per run, the provider and model behind every
// kind of model call a review makes, so an operator can check that nothing
// reaches a provider they did not choose. The shards and the primary pass share
// one route; a critic with no model of its own runs on the primary route; the
// review makes no other model calls (the ledger archive and the diff
// classification use no model).
func reviewRouteLines(resolver routeResolver, primary, critic string) []string {
	describe := func(modelID string) string {
		route, err := resolver.ResolveModelRoute(modelID)
		if err != nil {
			return fmt.Sprintf("%s (unresolved: %v)", modelID, err)
		}
		return fmt.Sprintf("%s via %s", route.SelectedModel, route.ProviderID)
	}
	primaryRoute := describe(primary)
	criticRoute := primaryRoute + " (same as primary)"
	if critic != "" {
		criticRoute = describe(critic)
	}
	return []string{
		"Route: primary review: " + primaryRoute,
		"Route: PR shards: " + primaryRoute,
		"Route: approval critic: " + criticRoute,
		"Route: other model calls: none",
	}
}

func runReviewWithPolicy(ctx context.Context, opts reviewCommandOptions, framework *oneshot.Framework, policy automatedReviewOptions) (*reviewCommandResult, error) {
	if opts.projectMode {
		return runProjectReviewWithPolicy(ctx, framework, policy)
	}
	return runBranchReviewWithPolicy(ctx, opts, framework, policy)
}

func runProjectReviewWithPolicy(ctx context.Context, framework *oneshot.Framework, reviewPolicy automatedReviewOptions) (result *reviewCommandResult, reviewErr error) {
	spinner := newReviewProgress("Analyzing project...")
	spinner.Start()
	policy := model.ReviewSnapshotPolicy{
		Mode:             model.ReviewSnapshotWorktree,
		IncludeUntracked: true,
	}
	snapshot, err := model.CaptureReviewSnapshot(ctx, "", policy)
	if err != nil {
		spinner.StopWithError(err.Error())
		return nil, fmt.Errorf("capture project review snapshot: %w", err)
	}

	spinner.SetMessage("Building tracked inventory and Canopy structural TOC...")
	opts := commands.DefaultProjectContextOptions()
	opts.Context = ctx
	projectCtx, audit, err := commands.AssembleProjectContext(opts)
	if err != nil {
		spinner.StopWithError(err.Error())
		return nil, fmt.Errorf("assemble context: %w", err)
	}
	defer func() {
		if result != nil {
			result.snapshot = snapshot
			result.reviewRef = projectCtx.Branch
		}
	}()
	if snapshot == nil || snapshot.Commit() != projectCtx.HeadCommit {
		err := fmt.Errorf("project review context does not match the captured immutable HEAD")
		spinner.StopWithError(err.Error())
		return nil, err
	}
	projectCtx.IncludesUntracked = snapshot.IncludesUntracked()
	for _, file := range snapshot.UntrackedFiles() {
		projectCtx.UntrackedFiles = append(projectCtx.UntrackedFiles, file.Path)
	}
	projectCtx.ExcludedUntracked = snapshot.ExcludedUntrackedFiles()
	if err := verifyReviewSnapshotStable(ctx, snapshot, policy); err != nil {
		spinner.StopWithError(err.Error())
		return nil, err
	}

	files := make([]string, 0, len(projectCtx.TrackedFiles)+len(projectCtx.UntrackedFiles))
	files = append(files, projectCtx.TrackedFiles...)
	files = append(files, projectCtx.UntrackedFiles...)
	verification, verifyErr := reviewPolicy.resolveVerificationReport(ctx, verificationTarget{
		Files: files, HeadRev: projectCtx.HeadCommit, LocalChanges: snapshot.HasPatch(),
	})
	if verifyErr != nil {
		spinner.StopWithError("verification evidence check failed")
		return nil, verifyErr
	}
	reviewPolicy.verification = verification

	spinner.SetMessage("Canopy TOC ready; expanding exhaustive repository coverage...")
	plan := reviewExecutionPlan{
		sizeClass:          "project",
		reasoningEffort:    "high",
		reasoningMaxTokens: 4096,
		maxOutputTokens:    projectReviewOutputTokenBudget,
		// Project reviews are exhaustive by default. The caller's outer
		// timeout and the agent governor remain the safety boundaries.
		maxIterations:        0,
		maxToolCalls:         0,
		maxVerificationCalls: 1,
		verificationTimeout:  90 * time.Second,
		explorationTimeout:   0,
		synthesisLead:        90 * time.Second,
	}
	if reviewDepthNeedsVerification(string(reviewPolicy.depth)) {
		// Detailed modes own their verification loop. Leave it uncapped unless
		// the operator supplied an explicit tool-call ceiling.
		plan.maxVerificationCalls = 0
	}
	reviewPolicy = reviewPolicy.withExecutionPlan(plan)
	spinner.SetMessage(fmt.Sprintf("Running %s %s review with %s reasoning...", reviewDepthLabel(reviewPolicy.depth), reviewPolicy.sizeClass, reviewPolicy.reasoningEffort))
	userPrompt := withVerificationPrompt(appendReviewExecutionPlan(commands.BuildProjectPrompt(projectCtx), reviewPolicy), reviewPolicy.verification)
	fwResult, runErr := framework.RunAgent(ctx, commands.ReviewProjectDef{Depth: string(reviewPolicy.depth), SuppliedEvidenceOnly: !reviewPolicy.executeVerification}, oneshot.AgentRunOpts{
		UserPrompt:               userPrompt,
		Audit:                    audit,
		MaxRetries:               reviewPolicy.maxRetries,
		MaxIterations:            reviewPolicy.maxIterations,
		MaxToolCalls:             reviewPolicy.maxToolCalls,
		MaxVerificationCalls:     reviewPolicy.maxVerificationCalls,
		MaxCostUSD:               reviewPolicy.maxCostUSD,
		ApprovalCriticReserveUSD: reviewPolicy.criticReserveUSD,
		ExplorationTimeout:       reviewPolicy.explorationTimeout,
		SynthesisLead:            reviewPolicy.synthesisLead,
		VerificationTimeout:      reviewPolicy.verificationTimeout,
		HostEvidenceTimeout:      reviewPolicy.hostEvidenceTimeout,
		VerificationWrapper:      reviewPolicy.verificationWrapper,
		VerificationCleanup:      reviewPolicy.verificationCleanup,
		VerificationParallelism:  reviewPolicy.verificationParallelism,
		ModelID:                  reviewPolicy.modelID,
		ReasoningEffort:          reviewPolicy.reasoningEffort,
		ReasoningMaxTokens:       reviewPolicy.reasoningMaxTokens,
		MaxOutputTokens:          reviewPolicy.maxOutputTokens,
		RequestBudget:            reviewPolicy.requestBudget,
		TokenBudget:              reviewPolicy.tokenBudget,
		FixedOutputLimit:         reviewPolicy.outputTokenLimit > 0,
		SnapshotPolicy:           policy,
		ReviewSnapshot:           snapshot,
	})
	if runErr != nil {
		spinner.StopWithError(runErr.Error())
		partial := reviewResultFromAgent(fwResult, audit)
		if strings.TrimSpace(partial.reviewText) != "" {
			partial.reviewText = appendVerificationSection(partial.reviewText, reviewPolicy.verification)
			return partial, fmt.Errorf("review failed: %w", runErr)
		}
		return nil, fmt.Errorf("review failed: %w", runErr)
	}

	spinner.StopWithSuccess("Project review complete")
	complete := reviewResultFromAgent(fwResult, audit)
	complete.reviewText = appendVerificationSection(complete.reviewText, reviewPolicy.verification)
	return complete, nil
}

func runBranchReviewWithPolicy(ctx context.Context, opts reviewCommandOptions, framework *oneshot.Framework, reviewPolicy automatedReviewOptions) (result *reviewCommandResult, reviewErr error) {
	reviewScope := normalizeReviewCommandScope(opts.scope)
	spinner := newReviewProgress(fmt.Sprintf("Analyzing %s changes...", reviewScope))
	spinner.Start()
	policy := branchReviewSnapshotPolicy(reviewScope, opts.includeUnstaged, opts.untrackedPaths)
	snapshot, err := model.CaptureReviewSnapshot(ctx, "", policy)
	if err != nil {
		spinner.StopWithError(err.Error())
		return nil, fmt.Errorf("capture %s review snapshot: %w", reviewScope, err)
	}

	contextOpts := commands.DefaultBranchContextOptions()
	contextOpts.Context = ctx
	contextOpts.BaseBranch = opts.baseBranch
	contextOpts.IncludeUnstaged = opts.includeUnstaged
	contextOpts.UntrackedPaths = append([]string(nil), opts.untrackedPaths...)
	contextOpts.Scope = reviewScope
	if reviewPolicy.maxDiffBytes > 0 {
		contextOpts.MaxDiffBytes = reviewPolicy.maxDiffBytes
	}
	if snapshot != nil && policy.Mode == model.ReviewSnapshotWorktree {
		// Preserve the snapshot's non-nil empty slice as an authoritative
		// capture. This prevents context assembly from falling back to a live
		// filesystem read when no safe untracked files were found.
		contextOpts.CapturedUntracked = append([]model.ReviewUntrackedFile{}, snapshot.UntrackedFiles()...)
		contextOpts.CapturedExcludedUntracked = append([]string{}, snapshot.ExcludedUntrackedFiles()...)
	}

	branchCtx, audit, err := commands.AssembleBranchContext(contextOpts)
	if err != nil {
		spinner.StopWithError(err.Error())
		return nil, fmt.Errorf("assemble context: %w", err)
	}
	defer func() {
		if result != nil {
			result.snapshot = snapshot
			result.baseSHA = branchCtx.BaseCommit
			result.reviewRef = branchCtx.Branch
		}
	}()
	if len(reviewPolicy.annotations) > 0 {
		if err := reviewPolicy.annotations.Validate(branchCtx.Diff + "\n" + branchCtx.Unstaged); err != nil {
			spinner.StopWithError(err.Error())
			return nil, err
		}
	}
	if snapshot == nil || snapshot.Commit() != branchCtx.HeadCommit {
		err := fmt.Errorf("branch review context does not match the captured immutable HEAD")
		spinner.StopWithError(err.Error())
		return nil, err
	}
	if err := verifyReviewSnapshotStable(ctx, snapshot, policy); err != nil {
		spinner.StopWithError(err.Error())
		return nil, err
	}
	if err := commands.RevalidateBranchContext(branchCtx); err != nil {
		spinner.StopWithError(err.Error())
		return nil, fmt.Errorf("revalidate branch review context: %w", err)
	}

	verification, verifyErr := reviewPolicy.resolveVerificationReport(ctx, verificationTarget{
		Files:        reviewChangedFilePaths(branchCtx.Files),
		HeadRev:      branchCtx.HeadCommit,
		LocalChanges: snapshot.HasPatch(),
	})
	if verifyErr != nil {
		spinner.StopWithError("verification evidence check failed")
		return nil, verifyErr
	}
	reviewPolicy.verification = verification

	plan := resolveReviewExecutionPlan(reviewPolicy.engine, rules.ReviewPlanFacts{
		FileCount:         len(branchCtx.Files),
		DiffBytes:         len(branchCtx.Diff) + len(branchCtx.Unstaged),
		ContextIncomplete: branchCtx.DiffTruncated || branchCtx.UnstagedTruncated || branchCtx.ContextIncomplete,
	})
	reviewPolicy = reviewPolicy.withExecutionPlan(plan)
	reviewPolicy = reviewPolicy.withSizeScaledBudget(countChangedLines(branchCtx.Diff + "\n" + branchCtx.Unstaged))
	changedFiles := reviewChangedFilePaths(branchCtx.Files)
	reviewPolicy = reviewPolicy.withVerificationTargetBudget(changedFiles)
	spinner.SetMessage(fmt.Sprintf("Running %s %s review with %s reasoning...", reviewDepthLabel(reviewPolicy.depth), reviewPolicy.sizeClass, reviewPolicy.reasoningEffort))
	userPrompt := withVerificationPrompt(appendReviewExecutionPlan(commands.BuildBranchPrompt(branchCtx)+reviewPolicy.annotations.Prompt(nil), reviewPolicy), reviewPolicy.verification)
	reviewDef := commands.ReviewBranchDef{
		SuppliedEvidenceOnly: !reviewPolicy.executeVerification,
		Verification:         reviewPolicy.verification,
		ChangedFiles:         changedFiles,
		GeneratedFiles:       branchCtx.GeneratedFiles,
		ContextIncomplete:    branchCtx.DiffTruncated || branchCtx.UnstagedTruncated || branchCtx.ContextIncomplete,
		ApprovalCritic:       reviewPolicy.approvalCritic,
		Depth:                string(reviewPolicy.depth),
	}
	fwResult, runErr := framework.RunAgent(ctx, reviewDef, oneshot.AgentRunOpts{
		UserPrompt:               userPrompt,
		Audit:                    audit,
		MaxRetries:               reviewPolicy.maxRetries,
		MaxIterations:            reviewPolicy.maxIterations,
		MaxToolCalls:             reviewPolicy.maxToolCalls,
		MaxVerificationCalls:     reviewPolicy.maxVerificationCalls,
		MaxCostUSD:               reviewPolicy.maxCostUSD,
		ApprovalCriticReserveUSD: reviewPolicy.criticReserveUSD,
		ApprovalCriticReserve:    enabledReviewDuration(reviewPolicy.approvalCritic, reviewPolicy.criticReserve),
		CriticMaxIterations:      reviewPolicy.criticMaxIterations,
		CriticMaxToolCalls:       reviewPolicy.criticMaxToolCalls,
		CriticExplorationTimeout: reviewPolicy.criticExploration,
		CriticSynthesisLead:      reviewPolicy.criticSynthesisLead,
		ExplorationTimeout:       reviewPolicy.explorationTimeout,
		SynthesisLead:            reviewPolicy.synthesisLead,
		VerificationTimeout:      reviewPolicy.verificationTimeout,
		HostEvidenceTimeout:      reviewPolicy.hostEvidenceTimeout,
		VerificationWrapper:      reviewPolicy.verificationWrapper,
		VerificationCleanup:      reviewPolicy.verificationCleanup,
		VerificationParallelism:  reviewPolicy.verificationParallelism,
		ModelID:                  reviewPolicy.modelID,
		ReasoningEffort:          reviewPolicy.reasoningEffort,
		ReasoningMaxTokens:       reviewPolicy.reasoningMaxTokens,
		MaxOutputTokens:          reviewPolicy.maxOutputTokens,
		RequestBudget:            reviewPolicy.requestBudget,
		TokenBudget:              reviewPolicy.tokenBudget,
		FixedOutputLimit:         reviewPolicy.outputTokenLimit > 0,
		SnapshotPolicy:           policy,
		ReviewSnapshot:           snapshot,
	})
	if runErr != nil {
		spinner.StopWithError(runErr.Error())
		partial := reviewResultFromAgent(fwResult, audit)
		if strings.TrimSpace(partial.reviewText) != "" {
			partial.reviewText = appendVerificationSection(partial.reviewText, reviewPolicy.verification)
			partial.reviewText = commands.AppendGeneratedSummary(partial.reviewText, branchCtx.GeneratedGroups, reviewPolicy.verification)
			return partial, fmt.Errorf("review failed: %w", runErr)
		}
		return nil, fmt.Errorf("review failed: %w", runErr)
	}

	spinner.StopWithSuccess(fmt.Sprintf("%s review complete", titleReviewScope(reviewScope)))
	complete := reviewResultFromAgent(fwResult, audit)
	complete.reviewText = appendVerificationSection(complete.reviewText, reviewPolicy.verification)
	complete.reviewText = commands.AppendGeneratedSummary(complete.reviewText, branchCtx.GeneratedGroups, reviewPolicy.verification)
	return complete, nil
}

func branchReviewSnapshotPolicy(scope string, includeUnstaged bool, untrackedPaths []string) model.ReviewSnapshotPolicy {
	if scope == commands.ReviewScopeBranch {
		return model.ReviewSnapshotPolicy{Mode: model.ReviewSnapshotHead}
	}
	if includeUnstaged {
		if len(untrackedPaths) > 0 {
			return model.ReviewSnapshotPolicy{Mode: model.ReviewSnapshotWorktree, UntrackedPaths: append([]string(nil), untrackedPaths...)}
		}
		// The worktree boundary filters unsafe/secret-like files before they
		// enter the immutable snapshot. Changes and worktree reviews should
		// therefore see safe new files by default instead of falsely reporting
		// them as missing from the review.
		return model.ReviewSnapshotPolicy{Mode: model.ReviewSnapshotWorktree, IncludeUntracked: true}
	}
	return model.ReviewSnapshotPolicy{Mode: model.ReviewSnapshotIndex}
}

func verifyReviewSnapshotStable(ctx context.Context, captured *model.ReviewSnapshot, policy model.ReviewSnapshotPolicy) error {
	current, err := model.CaptureReviewSnapshot(ctx, "", policy)
	if err != nil {
		return fmt.Errorf("revalidate review snapshot: %w", err)
	}
	if captured == nil || current == nil || captured.ID() != current.ID() {
		return fmt.Errorf("review Git state changed while context was assembled; retry against one stable snapshot")
	}
	return nil
}

func reviewChangedFilePaths(files []commands.FileChange) []string {
	paths := make([]string, 0, len(files))
	for _, file := range files {
		if path := strings.TrimSpace(file.Path); path != "" {
			paths = append(paths, path)
		}
	}
	return paths
}

func reviewResultFromAgent(fwResult *oneshot.RunResult, audit *transparency.ContextAudit) *reviewCommandResult {
	result := &reviewCommandResult{contextAudit: audit}
	if fwResult == nil {
		return result
	}
	if agentResult, ok := fwResult.Value.(*commands.ReviewAgentResult); ok && agentResult != nil {
		result.reviewText = agentResult.Review
		result.parsed = agentResult.Parsed
	}
	result.trace = fwResult.Trace
	result.attempts = fwResult.Attempts
	result.primary = fwResult.PrimaryAttempts
	result.criticAttempts = fwResult.CriticAttempts
	result.hostEvidence = len(fwResult.HostEvidence)
	for _, call := range fwResult.HostEvidence {
		if status, _ := call.Data["status"].(string); !call.Success && strings.EqualFold(status, "FAIL") {
			result.hostFailures++
		}
		switch reviewEvidencePresentationStatus(call) {
		case "PASS":
			result.hostPasses++
		case "NOT_APPLICABLE":
			result.hostNotApplicable++
		}
	}
	result.toolEvidence = append([]oneshot.AgentToolCall(nil), fwResult.ToolEvidence...)
	result.commandEvidence = append([]model.CommandExecutionEvidence(nil), fwResult.CommandEvidence...)
	if fwResult.Incomplete {
		result.reviewText = mostCompleteIncompleteReview(result.reviewText, fwResult)
	}
	result.reviewText = appendReviewInfrastructureDiagnostics(result.reviewText, result.toolEvidence)
	result.incomplete = fwResult.Incomplete
	result.incompleteWhy = fwResult.IncompleteReason
	if result.incomplete {
		result.reviewText = appendReviewEvidenceDiagnostics(result.reviewText, result.toolEvidence, result.commandEvidence)
		result.reviewText = appendReviewAttemptDiagnostics(result.reviewText, result.trace)
		result.reviewText = markIncompleteReview(result.reviewText, result.incompleteWhy)
		result.parsed = nil
	}
	return result
}

func appendReviewInfrastructureDiagnostics(review string, calls []oneshot.AgentToolCall) string {
	for _, call := range calls {
		reason, _ := call.Data["error"].(string)
		if strings.Contains(call.Error+reason, "remote build host low on disk") {
			return strings.TrimSpace(review) + "\n\nInfrastructure failure: remote build host low on disk. Verification is inconclusive; this does not prove a product defect."
		}
	}
	return review
}

func appendReviewEvidenceDiagnostics(review string, toolCalls []oneshot.AgentToolCall, commands []model.CommandExecutionEvidence) string {
	if len(toolCalls) == 0 && len(commands) == 0 {
		return review
	}
	var b strings.Builder
	b.WriteString(strings.TrimSpace(review))
	b.WriteString("\n\n## Preserved execution evidence\n")
	for _, call := range toolCalls {
		status := reviewEvidencePresentationStatus(call)
		fmt.Fprintf(&b, "\n- `%s` `%s`: %s", strings.TrimSpace(call.ID), strings.TrimSpace(call.Name), status)
		if call.Duration > 0 {
			fmt.Fprintf(&b, " in %s", call.Duration.Round(time.Millisecond))
		}
		if arguments := reviewAttemptExcerpt(call.Arguments, 1000); arguments != "" {
			fmt.Fprintf(&b, "\n  - Arguments: `%s`", strings.ReplaceAll(arguments, "`", "'"))
		}
		if output := reviewAttemptExcerpt(call.Result, 3000); output != "" {
			fmt.Fprintf(&b, "\n  - Result: `%s`", strings.ReplaceAll(strings.ReplaceAll(output, "`", "'"), "\n", " "))
		}
		if call.Error != "" {
			fmt.Fprintf(&b, "\n  - Error: %s", reviewAttemptExcerpt(call.Error, 1000))
		}
		b.WriteString("\n")
	}
	for _, command := range commands {
		fmt.Fprintf(&b, "\n- Native command `%s`: %s", reviewAttemptExcerpt(command.Command, 1000), reviewAttemptExcerpt(command.Status, 100))
		if command.ExitCode != nil {
			fmt.Fprintf(&b, " (exit %d)", *command.ExitCode)
		}
		if output := reviewAttemptExcerpt(command.AggregatedOutput, 3000); output != "" {
			fmt.Fprintf(&b, "\n  - Output: `%s`", strings.ReplaceAll(strings.ReplaceAll(output, "`", "'"), "\n", " "))
		}
		b.WriteString("\n")
	}
	return strings.TrimSpace(b.String())
}

func reviewEvidencePresentationStatus(call oneshot.AgentToolCall) string {
	status, _ := call.Data["status"].(string)
	status = strings.ToUpper(strings.TrimSpace(status))
	if status == "NOT_APPLICABLE" {
		evidence, _ := call.Data["evidence"].(string)
		kind, _ := call.Data["kind"].(string)
		language, _ := call.Data["language"].(string)
		noTestScript, _ := call.Data["no_test_script"].(bool)
		if call.Success && strings.EqualFold(strings.TrimSpace(call.Name), "run_verification") &&
			strings.EqualFold(strings.TrimSpace(evidence), "NO_TEST_GATE") &&
			strings.EqualFold(strings.TrimSpace(kind), "test") &&
			strings.EqualFold(strings.TrimSpace(language), "node") && noTestScript {
			return "NOT_APPLICABLE"
		}
		return "FAILED_OR_UNAVAILABLE"
	}
	if call.Success {
		return "PASS"
	}
	if status == "UNAVAILABLE" {
		return "INCONCLUSIVE (infrastructure or verification unavailable)"
	}
	return "FAILED_OR_UNAVAILABLE"
}

func appendReviewAttemptDiagnostics(review string, trace *transparency.Trace) string {
	if trace == nil || len(trace.Attempts) == 0 {
		return review
	}
	var b strings.Builder
	b.WriteString(strings.TrimSpace(review))
	b.WriteString("\n\n## Review attempt diagnostics\n")
	for _, attempt := range trace.Attempts {
		if attempt.Trace == nil {
			continue
		}
		attemptTrace := attempt.Trace
		fmt.Fprintf(
			&b,
			"\n### %s attempt %d\n\n- Model: `%s` via `%s`\n- Finish reason: `%s`\n- Tokens: %d input and %d output\n- Duration: %s\n",
			reviewAttemptPhase(attempt.Phase),
			attempt.Attempt,
			attemptTrace.Model,
			attemptTrace.Provider,
			reviewAttemptFinishReason(attemptTrace),
			attemptTrace.Tokens.Input,
			attemptTrace.Tokens.Output,
			attemptTrace.Duration.Round(time.Millisecond),
		)
		if attemptTrace.ModelRequests > 0 {
			fmt.Fprintf(&b, "- Model requests: %d\n", attemptTrace.ModelRequests)
		}
		if request := attemptTrace.Request; request != nil {
			fmt.Fprintf(&b, "- Request limits: %d completion tokens", request.MaxTokens)
			if request.ReasoningMaxTokens > 0 {
				fmt.Fprintf(&b, " (%d reasoning tokens)", request.ReasoningMaxTokens)
			}
			b.WriteString("\n")
		}
		content := strings.TrimSpace(attemptTrace.Content)
		quoted := "> " + strings.ReplaceAll(content, "\n", "\n> ")
		if content != "" && (strings.Contains(review, content) || strings.Contains(review, quoted)) {
			b.WriteString("\nResponse is preserved above.\n")
		} else if content != "" {
			b.WriteString("\nPreserved response:\n\n")
			b.WriteString(quoted)
			b.WriteString("\n")
		}
	}
	return strings.TrimSpace(b.String())
}

func reviewAttemptPhase(phase string) string {
	switch strings.ToLower(strings.TrimSpace(phase)) {
	case "primary":
		return "Primary"
	case "approval critic":
		return "Approval critic"
	default:
		return "Review"
	}
}

func reviewAttemptFinishReason(trace *transparency.Trace) string {
	if trace == nil || trace.Response == nil || strings.TrimSpace(trace.Response.FinishReason) == "" {
		return "unavailable"
	}
	return strings.TrimSpace(trace.Response.FinishReason)
}

func reviewAttemptExcerpt(content string, limit int) string {
	content = strings.TrimSpace(content)
	runes := []rune(content)
	if limit > 0 && len(runes) > limit {
		return string(runes[:limit]) + "…"
	}
	return content
}

func markIncompleteReview(review, reason string) string {
	review = strings.TrimSpace(review)
	if strings.Contains(review, "**Incomplete review") {
		return review + "\n"
	}
	kind, _ := classifyReviewStop(reason)
	if strings.TrimSpace(reason) == "" {
		reason = "the review run ended before validation completed (no cause was reported)"
	}
	return fmt.Sprintf(
		"> [!WARNING]\n> **Incomplete review — salvaged from completed work.**\n> This artifact is not a merge verdict and must not be used as an approval.\n> Stop reason: %s\n> Cause: %s\n\n%s\n",
		kind,
		reason,
		review,
	)
}

func reviewSalvageDestination(outputFile string) string {
	if strings.TrimSpace(outputFile) == "" {
		return " to standard output"
	}
	return " to " + outputFile
}

func printReviewAttemptCounts(result *reviewCommandResult) {
	if result == nil {
		return
	}
	if result.hostEvidence > 0 {
		termOut.Dim("%s", reviewHostEvidenceSummary(result))
	}
	if result.attempts == 0 {
		return
	}
	termOut.Dim(
		"Review attempts: %d primary · %d approval critic · %d total",
		result.primary,
		result.criticAttempts,
		result.attempts,
	)
	if result.trace != nil && result.trace.ModelRequests > 0 {
		termOut.Dim("Model requests: %d", result.trace.ModelRequests)
	}
	for _, line := range reviewValidationRepairLines(result.trace) {
		termOut.Dim("Review repair: %s", line)
	}
}

func reviewHostEvidenceSummary(result *reviewCommandResult) string {
	if result == nil || result.hostEvidence <= 0 {
		return ""
	}
	unavailable := max(0, result.hostEvidence-result.hostPasses-result.hostNotApplicable-result.hostFailures)
	return fmt.Sprintf(
		"Harness verification: %d passed · %d not applicable · %d failed · %d unavailable · %d total",
		result.hostPasses,
		result.hostNotApplicable,
		result.hostFailures,
		unavailable,
		result.hostEvidence,
	)
}

func reviewValidationRepairLines(trace *transparency.Trace) []string {
	if trace == nil {
		return nil
	}
	var lines []string
	for _, attempt := range trace.Attempts {
		reason := strings.TrimSpace(attempt.ValidationError)
		if reason == "" {
			continue
		}
		const maxReasonRunes = 180
		runes := []rune(reason)
		if len(runes) > maxReasonRunes {
			reason = string(runes[:maxReasonRunes]) + "…"
		}
		lines = append(lines, fmt.Sprintf(
			"%s attempt %d: %s",
			reviewAttemptPhase(attempt.Phase),
			attempt.Attempt,
			reason,
		))
	}
	return lines
}

func writeReviewOutput(outputFile, reviewText string) error {
	if outputFile == "" {
		printReview(reviewText)
		return nil
	}
	if err := os.WriteFile(outputFile, []byte(reviewText), 0o644); err != nil {
		return fmt.Errorf("failed to write output file: %w", err)
	}
	termOut.Success("Review written to %s", outputFile)
	return nil
}

func normalizeReviewCommandScope(scope string) string {
	switch strings.ToLower(strings.TrimSpace(scope)) {
	case "", commands.ReviewScopeWorktree:
		return commands.ReviewScopeWorktree
	case commands.ReviewScopeBranch, "commits":
		return commands.ReviewScopeBranch
	case commands.ReviewScopeChanges, "change", "local", "working-tree":
		return commands.ReviewScopeChanges
	default:
		return commands.ReviewScopeWorktree
	}
}

func titleReviewScope(scope string) string {
	scope = strings.TrimSpace(scope)
	if scope == "" {
		return "Worktree"
	}
	return strings.ToUpper(scope[:1]) + scope[1:]
}

func printReviewContextAudit(audit *transparency.ContextAudit) {
	termOut.Newline()
	termOut.Header(fmt.Sprintf("CONTEXT (%d tokens)", audit.TotalTokens()))

	var items []string
	for _, source := range audit.Sources() {
		pct := source.Percentage(audit.TotalTokens())
		truncated := ""
		if source.Truncated {
			truncated = " (truncated)"
		}
		items = append(items, fmt.Sprintf("%-40s %4d tok (%2.0f%%)%s", source.Name, source.Tokens, pct, truncated))
	}
	termOut.List(items)
}

// routeDiagnosticsAwayFromRedirectedOutput sends the model line, attempt
// counts and cost to standard error when standard output is a file or a pipe,
// so that standard output holds the review and nothing else. It returns the
// function that puts the previous writer back.
func routeDiagnosticsAwayFromRedirectedOutput() (restore func()) {
	if reviewOutputIsTerminalFn() {
		return func() {}
	}
	previous := termOut
	termOut = terminal.NewWithOutput(os.Stderr)
	return func() { termOut = previous }
}

func printReview(review string) {
	if !reviewOutputIsTerminalFn() {
		// The review once, without the header: this is what a script reads.
		fmt.Println(review)
		return
	}
	termOut.Newline()
	termOut.Header("CODE REVIEW")
	termOut.Newline()
	fmt.Println(review)
}

func printReviewCost(trace *transparency.Trace, ledger *transparency.CostLedger) {
	termOut.Newline()

	summary := ledger.Summary()
	tokens := summary.SessionTokens
	tokensLine := formatTokenUsageLine(tokens)

	costLine := formatTraceCostLine(trace, summary)

	termOut.Dim("%s", tokensLine)
	termOut.Dim("%s", costLine)
}

// maxInvalidMenuChoices bounds consecutive unrecognized menu input so a closed
// or non-interactive stdin cannot keep the review menu prompting forever.
const maxInvalidMenuChoices = 5

// runReviewMenu displays an interactive menu to fix findings.
func runReviewMenu(ctx context.Context, parsed *commands.ParsedReview, mgr *model.Manager, registry *tool.Registry, modelID, reasoningEffort string, ledger *transparency.CostLedger, timeout time.Duration) {
	// Print grade summary
	printGradeSummary(parsed)

	invalidChoices := 0
	for {
		// Build menu items
		items := buildReviewMenuItems(parsed)
		if len(items) == 0 {
			termOut.Success("All findings resolved!")
			return
		}

		// Show menu
		choice := termOut.Menu("What would you like to do?", items)
		if choice == "" {
			termOut.Warn("Invalid choice")
			invalidChoices++
			if invalidChoices >= maxInvalidMenuChoices {
				termOut.Warn("Too many invalid choices; leaving the menu")
				return
			}
			continue
		}
		invalidChoices = 0

		switch choice {
		case "q":
			return
		case "a":
			// Fix all blockers
			blockers := parsed.BlockingFindings()
			if len(blockers) == 0 {
				termOut.Info("No blocking findings to fix")
				continue
			}
			for _, f := range blockers {
				if err := fixFinding(ctx, &f, mgr, registry, modelID, reasoningEffort, ledger, timeout); err != nil {
					termOut.Error("Failed to fix %s: %v", f.ID, err)
				}
			}
		case "m":
			// Fix all minor
			minor := parsed.MinorFindings()
			if len(minor) == 0 {
				termOut.Info("No minor findings to fix")
				continue
			}
			for _, f := range minor {
				if err := fixFinding(ctx, &f, mgr, registry, modelID, reasoningEffort, ledger, timeout); err != nil {
					termOut.Error("Failed to fix %s: %v", f.ID, err)
				}
			}
		default:
			// Fix specific finding by number
			if idx, err := strconv.Atoi(choice); err == nil && idx > 0 && idx <= len(parsed.Findings) {
				finding := &parsed.Findings[idx-1]
				if err := fixFinding(ctx, finding, mgr, registry, modelID, reasoningEffort, ledger, timeout); err != nil {
					termOut.Error("Failed to fix %s: %v", finding.ID, err)
				}
			}
		}
	}
}

// printGradeSummary shows the grade and finding counts.
func printGradeSummary(parsed *commands.ParsedReview) {
	termOut.Newline()
	termOut.Divider()

	// Grade with color
	gradeColor := ""
	switch parsed.Grade {
	case commands.GradeA:
		gradeColor = "✓"
	case commands.GradeB:
		gradeColor = "●"
	case commands.GradeC, commands.GradeD:
		gradeColor = "!"
	case commands.GradeF:
		gradeColor = "✗"
	}

	termOut.Bold("Review Grade: %s %s", gradeColor, parsed.Grade)
	termOut.Newline()

	critical := len(parsed.CriticalFindings())
	major := len(parsed.MajorFindings())
	minor := len(parsed.MinorFindings())

	if critical > 0 {
		termOut.Error("Critical: %d", critical)
	}
	if major > 0 {
		termOut.Warn("Major: %d", major)
	}
	if minor > 0 {
		termOut.Dim("Minor: %d", minor)
	}

	if critical == 0 && major == 0 && minor == 0 {
		termOut.Success("No findings!")
	}
}

// buildReviewMenuItems creates menu items from findings.
func buildReviewMenuItems(parsed *commands.ParsedReview) []terminal.MenuItem {
	var items []terminal.MenuItem

	// Add individual findings
	for i, f := range parsed.Findings {
		severity := string(f.Severity)
		desc := f.Title
		if f.File != "" {
			desc = fmt.Sprintf("%s (%s)", f.Title, f.File)
		}
		items = append(items, terminal.MenuItem{
			Key:         strconv.Itoa(i + 1),
			Label:       fmt.Sprintf("[%s] %s", severity, f.ID),
			Description: desc,
		})
	}

	// Add bulk actions
	blockers := parsed.BlockingFindings()
	if len(blockers) > 0 {
		items = append(items, terminal.MenuItem{
			Key:         "a",
			Label:       "Fix all blockers",
			Description: fmt.Sprintf("%d critical/major findings", len(blockers)),
		})
	}

	minor := parsed.MinorFindings()
	if len(minor) > 0 {
		items = append(items, terminal.MenuItem{
			Key:         "m",
			Label:       "Fix all minor",
			Description: fmt.Sprintf("%d minor findings", len(minor)),
		})
	}

	items = append(items, terminal.MenuItem{
		Key:   "q",
		Label: "Done",
	})

	return items
}

// fixFinding uses the framework's tool agent execution to apply a fix.
func fixFinding(ctx context.Context, finding *commands.Finding, mgr *model.Manager, registry *tool.Registry, modelID, reasoningEffort string, ledger *transparency.CostLedger, timeout time.Duration) error {
	termOut.Newline()
	termOut.Header(fmt.Sprintf("Fixing %s: %s", finding.ID, finding.Title))

	spinner := terminal.NewSpinner("Applying fix...")
	spinner.Start()

	// Create context with timeout
	fixCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	// Build fix prompt
	prompt := buildFixPrompt(finding)

	// Create the tool agent runner for the fix.
	agentRunner := oneshot.NewAgentRunner(oneshot.AgentRunnerConfig{
		Models:          mgr,
		Registry:        registry,
		ModelID:         modelID,
		ReasoningEffort: reasoningEffort,
		Ledger:          ledger,
	})
	framework := oneshot.NewFramework(nil, nil).WithAgentRunner(agentRunner)

	// Execute the fix using the framework's agent path.
	fwResult, err := framework.RunAgent(fixCtx, commands.FixFindingDef{}, oneshot.AgentRunOpts{
		UserPrompt: prompt,
	})
	if err != nil {
		spinner.StopWithError(err.Error())
		return err
	}

	spinner.StopWithSuccess("Fix applied")

	// Show what was done
	if fixResult, ok := fwResult.Value.(*commands.FixResult); ok && fixResult.Summary != "" {
		termOut.Newline()
		termOut.Info("Changes made:")
		termOut.Println("%s", fixResult.Summary)
	}

	return nil
}

// buildFixPrompt creates the prompt for fixing a finding.
func buildFixPrompt(finding *commands.Finding) string {
	var sb strings.Builder

	sb.WriteString("Fix the following code review finding:\n\n")
	sb.WriteString(fmt.Sprintf("## %s: [%s] %s\n\n", finding.ID, finding.Severity, finding.Title))

	if finding.File != "" {
		sb.WriteString(fmt.Sprintf("**File**: %s", finding.File))
		if finding.Line > 0 {
			sb.WriteString(fmt.Sprintf(":%d", finding.Line))
		}
		sb.WriteString("\n\n")
	}

	if finding.Evidence != "" {
		sb.WriteString(fmt.Sprintf("**Evidence**: %s\n\n", finding.Evidence))
	}

	if finding.Impact != "" {
		sb.WriteString(fmt.Sprintf("**Impact**: %s\n\n", finding.Impact))
	}

	if finding.Fix != "" {
		sb.WriteString(fmt.Sprintf("**Required Fix**: %s\n\n", finding.Fix))
	}

	if finding.SuggestedFix != "" {
		sb.WriteString("**Suggested Code**:\n```\n")
		sb.WriteString(finding.SuggestedFix)
		sb.WriteString("\n```\n\n")
	}

	sb.WriteString("Instructions:\n")
	sb.WriteString("1. Read the file to understand the context\n")
	sb.WriteString("2. Apply the fix as described\n")
	sb.WriteString("3. Verify the fix compiles (run 'go build ./...')\n")
	sb.WriteString("4. Summarize what you changed\n")

	return sb.String()
}
