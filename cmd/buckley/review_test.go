package main

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"m31labs.dev/buckley/pkg/config"
	"m31labs.dev/buckley/pkg/model"
	"m31labs.dev/buckley/pkg/oneshot"
	"m31labs.dev/buckley/pkg/oneshot/commands"
	"m31labs.dev/buckley/pkg/storage"
	"m31labs.dev/buckley/pkg/terminal"
	"m31labs.dev/buckley/pkg/transparency"
)

func TestNewReviewCommandContextConsumesElapsedSetupTime(t *testing.T) {
	ctx, cancel := newReviewCommandContext(time.Now().Add(-2*time.Second), time.Second)
	defer cancel()
	<-ctx.Done()
	if !errors.Is(ctx.Err(), context.DeadlineExceeded) {
		t.Fatalf("context error = %v, want deadline exceeded", ctx.Err())
	}
}

func expectExactCriticDependencyInitialization(t *testing.T, expected string) error {
	t.Helper()

	previousInit := initReviewDependenciesFn
	previousModelOverride := modelOverrideFlag
	modelOverrideFlag = ""
	t.Cleanup(func() {
		initReviewDependenciesFn = previousInit
		modelOverrideFlag = previousModelOverride
	})

	sentinel := errors.New("stop after critic dependency assertion")
	initReviewDependenciesFn = func(criticModel string) (*config.Config, *model.Manager, *storage.Store, error) {
		if criticModel != expected {
			t.Fatalf("critic dependency override = %q, want %q", criticModel, expected)
		}

		cfg := config.DefaultConfig()
		cfg.Providers.OpenRouter.Enabled = false
		cfg.Providers.OpenRouter.APIKey = ""
		normalized, _ := config.SplitReasoningSuffix(expected)
		cfg.Models.FallbackChains[normalized] = []string{"openrouter/fallback"}

		applyReviewCriticModelOverride(cfg, criticModel)
		if cfg.Buckbot.CriticModel != expected {
			t.Fatalf("configured critic = %q, want %q", cfg.Buckbot.CriticModel, expected)
		}
		if !cfg.Providers.Codex.Enabled {
			t.Fatal("explicit Codex critic did not enable the native provider")
		}
		if _, ok := cfg.Models.FallbackChains[normalized]; ok {
			t.Fatalf("explicit critic %q retained a fallback chain", normalized)
		}

		mgr, err := model.NewManager(cfg)
		if err != nil {
			t.Fatalf("model.NewManager() error = %v", err)
		}
		if got := mgr.ProviderIDForModel(normalized); got != "codex" {
			t.Fatalf("critic provider = %q, want native codex", got)
		}
		info, err := mgr.GetModelInfo(normalized)
		if err != nil {
			t.Fatalf("exact critic model was not registered: %v", err)
		}
		if info.ID != normalized {
			t.Fatalf("registered critic = %q, want %q", info.ID, normalized)
		}
		return nil, nil, nil, sentinel
	}
	return sentinel
}

func TestParseReviewCommandOptions(t *testing.T) {
	opts, err := parseReviewCommandOptions([]string{
		"-project",
		"-scope", "branch",
		"-base", "main",
		"-unstaged=false",
		"-verbose",
		"-cost=false",
		"-model", "test/reviewer",
		"-critic-model", "test/critic",
		"-timeout", "12s",
		"-output", "review.md",
		"-no-interactive",
		"-budget", "0.20",
		"-max-turns", "4",
		"-max-tool-calls", "17",
		"-max-diff-bytes", "64000",
		"-max-validation-attempts", "1",
		"-depth", "balanced",
	})
	if err != nil {
		t.Fatalf("parseReviewCommandOptions() error = %v", err)
	}

	if !opts.projectMode {
		t.Fatal("projectMode = false, want true")
	}
	if opts.scope != "branch" {
		t.Fatalf("scope = %q, want branch", opts.scope)
	}
	if opts.baseBranch != "main" {
		t.Fatalf("baseBranch = %q, want main", opts.baseBranch)
	}
	if opts.includeUnstaged {
		t.Fatal("includeUnstaged = true, want false")
	}
	if len(opts.untrackedPaths) != 0 {
		t.Fatalf("untrackedPaths = %v, want none by default", opts.untrackedPaths)
	}
	if !opts.verbose {
		t.Fatal("verbose = false, want true")
	}
	if opts.showCost {
		t.Fatal("showCost = true, want false")
	}
	if opts.model != "test/reviewer" {
		t.Fatalf("model = %q, want test/reviewer", opts.model)
	}
	if opts.criticModel != "test/critic" {
		t.Fatalf("criticModel = %q, want test/critic", opts.criticModel)
	}
	if opts.timeout != 12*time.Second {
		t.Fatalf("timeout = %v, want 12s", opts.timeout)
	}
	if opts.outputFile != "review.md" {
		t.Fatalf("outputFile = %q, want review.md", opts.outputFile)
	}
	if opts.interactive {
		t.Fatal("interactive = true, want false when -no-interactive is set")
	}
	if opts.budgetUSD != 0.20 || opts.maxTurns != 4 || opts.maxToolCalls != 17 || opts.maxDiff != 64_000 || opts.maxRetries != 1 {
		t.Fatalf("budget controls = $%.2f/%d/%d/%d/%d, want $0.20/4/17/64000/1",
			opts.budgetUSD, opts.maxTurns, opts.maxToolCalls, opts.maxDiff, opts.maxRetries)
	}
	if opts.depth != reviewDepthBalanced {
		t.Fatalf("depth = %q, want balanced", opts.depth)
	}
}

func TestParseReviewCommandOptionsDepthModes(t *testing.T) {
	for _, test := range []struct {
		name string
		args []string
		want reviewDepth
	}{
		{name: "default spot", want: reviewDepthSpot},
		{name: "standard alias", args: []string{"--depth", "standard"}, want: reviewDepthBalanced},
		{name: "in depth alias", args: []string{"--in-depth"}, want: reviewDepthInDepth},
	} {
		t.Run(test.name, func(t *testing.T) {
			opts, err := parseReviewCommandOptions(test.args)
			if err != nil {
				t.Fatalf("parseReviewCommandOptions() error = %v", err)
			}
			if opts.depth != test.want {
				t.Fatalf("depth = %q, want %q", opts.depth, test.want)
			}
		})
	}
	if _, err := parseReviewCommandOptions([]string{"--depth", "unknown"}); err == nil {
		t.Fatal("unknown review depth unexpectedly accepted")
	}
	if _, err := parseReviewCommandOptions([]string{"--depth", "balanced", "--in-depth"}); err == nil {
		t.Fatal("conflicting depth flags unexpectedly accepted")
	}
}

func TestRunReviewCommandInitializesExactNativeCriticBeforeProviders(t *testing.T) {
	const critic = "codex/gpt-5.6-sol-xhigh"
	sentinel := expectExactCriticDependencyInitialization(t, critic)

	err := runReviewCommand([]string{"--critic-model", critic, "--no-interactive"})
	if !errors.Is(err, sentinel) {
		t.Fatalf("runReviewCommand() error = %v, want %v", err, sentinel)
	}
}

func TestApplyReviewCriticModelOverrideActivatesConfiguredNativeProvider(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Buckbot.CriticModel = "codex/gpt-5.6-sol-xhigh"
	cfg.Providers.Codex.Enabled = false
	cfg.Models.DefaultProvider = "openrouter"
	cfg.Models.Reasoning = "low"
	primaryReview := cfg.Models.Review
	primaryExecution := cfg.Models.Execution

	applyReviewCriticModelOverride(cfg, "")

	if !cfg.Providers.Codex.Enabled {
		t.Fatal("configured Codex critic did not enable the native provider")
	}
	if cfg.Models.DefaultProvider != "openrouter" || cfg.Models.Review != primaryReview || cfg.Models.Execution != primaryExecution {
		t.Fatalf("critic changed primary routing: provider=%q review=%q execution=%q", cfg.Models.DefaultProvider, cfg.Models.Review, cfg.Models.Execution)
	}
	if cfg.Models.Reasoning != "low" {
		t.Fatalf("critic reasoning suffix changed primary reasoning to %q", cfg.Models.Reasoning)
	}
	if cfg.Buckbot.CriticModel != "codex/gpt-5.6-sol-xhigh" {
		t.Fatalf("critic model = %q, want suffix preserved", cfg.Buckbot.CriticModel)
	}

	mgr, err := model.NewManager(cfg)
	if err != nil {
		t.Fatalf("model.NewManager() error = %v", err)
	}
	if got := mgr.ProviderIDForModel("codex/gpt-5.6-sol"); got != "codex" {
		t.Fatalf("configured critic provider = %q, want native codex", got)
	}
	if _, err := mgr.GetModelInfo("codex/gpt-5.6-sol"); err != nil {
		t.Fatalf("configured critic model was not registered: %v", err)
	}
}

func TestResolveReviewCriticRuntimeSeparatesExplicitReasoningFromEnvPrimary(t *testing.T) {
	previous := modelOverrideFlag
	modelOverrideFlag = ""
	t.Cleanup(func() { modelOverrideFlag = previous })
	t.Setenv("BUCKLEY_MODEL_REVIEW", "qwen/qwen3.7-plus-medium")

	tests := []struct {
		name         string
		critic       string
		wantModel    string
		wantEffort   string
		wantSeparate bool
	}{
		{
			name:         "same model distinct explicit effort",
			critic:       "qwen/qwen3.7-plus-xhigh",
			wantModel:    "qwen/qwen3.7-plus",
			wantEffort:   "xhigh",
			wantSeparate: true,
		},
		{
			name:         "different model explicit effort",
			critic:       "openai/gpt-5.6-luna-pro-xhigh",
			wantModel:    "openai/gpt-5.6-luna-pro",
			wantEffort:   "xhigh",
			wantSeparate: true,
		},
		{
			name:         "same model same explicit effort",
			critic:       "qwen/qwen3.7-plus-medium",
			wantModel:    "qwen/qwen3.7-plus",
			wantEffort:   "medium",
			wantSeparate: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := config.DefaultConfig()
			cfg.Buckbot.CriticModel = tt.critic
			primaryModel := resolveReviewModel(cfg)
			primaryReasoning := resolveReviewReasoningEffort(context.Background(), cfg, reviewReasoningChecker{supported: true}, primaryModel, reviewReasoningOverride())

			criticModel, criticReasoning, dedicated := resolveReviewCriticRuntime(
				context.Background(),
				cfg,
				reviewReasoningChecker{supported: true},
				primaryModel,
				primaryReasoning,
			)
			if primaryModel != "qwen/qwen3.7-plus" || primaryReasoning != "medium" {
				t.Fatalf("primary selection = %q/%q, want qwen/qwen3.7-plus/medium", primaryModel, primaryReasoning)
			}
			if criticModel != tt.wantModel || criticReasoning != tt.wantEffort || dedicated != tt.wantSeparate {
				t.Fatalf("critic selection = %q/%q separate=%t, want %q/%q separate=%t",
					criticModel, criticReasoning, dedicated, tt.wantModel, tt.wantEffort, tt.wantSeparate)
			}
		})
	}
}

func TestResolveReviewCriticRuntimeSeparatesPinnedCriticFromAdaptivePrimary(t *testing.T) {
	previous := modelOverrideFlag
	t.Cleanup(func() { modelOverrideFlag = previous })
	t.Setenv("BUCKLEY_MODEL_REVIEW", "")

	t.Run("adaptive model may move away from baseline", func(t *testing.T) {
		modelOverrideFlag = "codex/auto"
		cfg := config.DefaultConfig()
		cfg.Buckbot.CriticModel = codexReviewModelStandard
		primaryModel := resolveReviewModel(cfg)
		primaryReasoning := resolveReviewReasoningEffort(context.Background(), cfg, reviewReasoningChecker{supported: true}, primaryModel, reviewReasoningOverride())

		criticModel, _, dedicated := resolveReviewCriticRuntime(context.Background(), cfg, reviewReasoningChecker{supported: true}, primaryModel, primaryReasoning)
		if primaryModel != codexReviewModelStandard || criticModel != codexReviewModelStandard || !dedicated {
			t.Fatalf("adaptive model selection = primary:%q critic:%q separate:%t, want pinned Terra critic",
				primaryModel, criticModel, dedicated)
		}
	})

	t.Run("adaptive reasoning may move away from initial effort", func(t *testing.T) {
		modelOverrideFlag = ""
		cfg := config.DefaultConfig()
		cfg.Buckbot.Model = "qwen/qwen3.7-plus"
		cfg.Buckbot.CriticModel = "qwen/qwen3.7-plus-xhigh"
		cfg.Buckbot.Reasoning = "auto"
		primaryModel := resolveReviewModel(cfg)
		primaryReasoning := resolveReviewReasoningEffort(context.Background(), cfg, reviewReasoningChecker{supported: true}, primaryModel, reviewReasoningOverride())

		criticModel, criticReasoning, dedicated := resolveReviewCriticRuntime(context.Background(), cfg, reviewReasoningChecker{supported: true}, primaryModel, primaryReasoning)
		if criticModel != primaryModel || criticReasoning != "xhigh" || !dedicated {
			t.Fatalf("adaptive reasoning selection = primary:%q/%q critic:%q/%q separate:%t, want dedicated xhigh critic",
				primaryModel, primaryReasoning, criticModel, criticReasoning, dedicated)
		}
	})
}

// The 4m25s default fits a hosted caller that cuts runs off near five minutes.
// A local run has no such caller, and a balanced review that needs about 200s
// loses 90s to the approval-critic reserve under it, so local runs default to
// longer.
func TestReviewTimeoutDefaultDependsOnWhereItRuns(t *testing.T) {
	t.Setenv("GITHUB_ACTIONS", "")
	t.Setenv("BUCKLEY_POSTED_REVIEW_CEILING", "")
	local, err := parseReviewCommandOptions(nil)
	if err != nil || local.timeout != defaultLocalReviewTimeout {
		t.Fatalf("local default = %s (err %v), want %s", local.timeout, err, defaultLocalReviewTimeout)
	}
	localPR, err := parseReviewPRCommandOptions([]string{"123"})
	if err != nil || localPR.timeout != defaultLocalReviewTimeout {
		t.Fatalf("local PR default = %s (err %v), want %s", localPR.timeout, err, defaultLocalReviewTimeout)
	}
	t.Setenv("GITHUB_ACTIONS", "true")
	hosted, err := parseReviewCommandOptions(nil)
	if err != nil || hosted.timeout != defaultReviewTimeout {
		t.Fatalf("hosted default = %s (err %v), want %s", hosted.timeout, err, defaultReviewTimeout)
	}
}

func TestReviewCommandsReserveEnoughTimeByDefault(t *testing.T) {
	t.Setenv("GITHUB_ACTIONS", "true")
	branch, err := parseReviewCommandOptions(nil)
	if err != nil {
		t.Fatalf("parseReviewCommandOptions() error = %v", err)
	}
	if branch.timeout != defaultReviewTimeout {
		t.Fatalf("branch timeout = %s, want %s", branch.timeout, defaultReviewTimeout)
	}

	project, err := parseReviewCommandOptions([]string{"--project"})
	if err != nil {
		t.Fatalf("parseReviewCommandOptions(--project) error = %v", err)
	}
	if project.timeout != defaultProjectReviewTimeout {
		t.Fatalf("project timeout = %s, want %s", project.timeout, defaultProjectReviewTimeout)
	}
	explicitProject, err := parseReviewCommandOptions([]string{"--project", "--timeout", "45s"})
	if err != nil {
		t.Fatalf("parseReviewCommandOptions(--project --timeout) error = %v", err)
	}
	if explicitProject.timeout != 45*time.Second {
		t.Fatalf("explicit project timeout = %s, want 45s", explicitProject.timeout)
	}

	pr, err := parseReviewPRCommandOptions([]string{"123"})
	if err != nil {
		t.Fatalf("parseReviewPRCommandOptions() error = %v", err)
	}
	if pr.timeout != defaultReviewTimeout {
		t.Fatalf("PR timeout = %s, want %s", pr.timeout, defaultReviewTimeout)
	}
}

func TestParseReviewCommandOptionsRejectsConflictingBudgetModes(t *testing.T) {
	_, err := parseReviewCommandOptions([]string{"--budget", "0.25", "--no-budget"})
	if err == nil || !strings.Contains(err.Error(), "cannot be combined") {
		t.Fatalf("error = %v, want conflicting budget modes", err)
	}

	_, err = parseReviewCommandOptions([]string{"--budget", "-0.25"})
	if err == nil || !strings.Contains(err.Error(), "must be zero or greater") {
		t.Fatalf("error = %v, want non-negative budget validation", err)
	}

	_, err = parseReviewCommandOptions([]string{"--max-tool-calls", "-1"})
	if err == nil || !strings.Contains(err.Error(), "--max-tool-calls must be zero or greater") {
		t.Fatalf("error = %v, want non-negative tool-call validation", err)
	}

	opts, err := parseReviewCommandOptions([]string{"--no-budget"})
	if err != nil {
		t.Fatalf("parseReviewCommandOptions(--no-budget) error = %v", err)
	}
	if !opts.noBudget {
		t.Fatal("noBudget = false, want true")
	}
}

func TestNewReviewProgressOnlyAnimatesOnInteractiveOutput(t *testing.T) {
	previousQuiet := quietMode
	previousTerminal := reviewOutputIsTerminalFn
	t.Cleanup(func() {
		quietMode = previousQuiet
		reviewOutputIsTerminalFn = previousTerminal
	})

	for _, test := range []struct {
		name        string
		quiet       bool
		terminal    bool
		wantSpinner bool
	}{
		{name: "quiet terminal", quiet: true, terminal: true},
		{name: "redirected output", terminal: false},
		{name: "interactive output", terminal: true, wantSpinner: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			quietMode = test.quiet
			reviewOutputIsTerminalFn = func() bool { return test.terminal }
			_, spinner := newReviewProgress("Reviewing").(*terminal.Spinner)
			if spinner != test.wantSpinner {
				t.Fatalf("spinner = %t, want %t", spinner, test.wantSpinner)
			}
		})
	}
}

func TestResolveReviewModelPrecedence(t *testing.T) {
	previous := modelOverrideFlag
	modelOverrideFlag = ""
	t.Cleanup(func() {
		modelOverrideFlag = previous
	})

	t.Setenv("BUCKLEY_MODEL_REVIEW", "env/reviewer")
	cfg := config.DefaultConfig()
	cfg.Models.Review = "config/reviewer"
	cfg.Models.Execution = "config/executor"

	if got := resolveReviewModel(cfg); got != "env/reviewer" {
		t.Fatalf("resolveReviewModel() = %q, want env/reviewer", got)
	}

	modelOverrideFlag = "override/reviewer"
	if got := resolveReviewModel(cfg); got != "override/reviewer" {
		t.Fatalf("resolveReviewModel() with override = %q, want override/reviewer", got)
	}
}

func TestResolveReviewModelDefaultsToBuckbot(t *testing.T) {
	previous := modelOverrideFlag
	modelOverrideFlag = ""
	t.Cleanup(func() { modelOverrideFlag = previous })
	t.Setenv("BUCKLEY_MODEL_REVIEW", "")
	t.Setenv("BUCKLEY_REVIEW_BACKEND", "")
	t.Setenv("BUCKLEY_ONESHOT_BACKEND", "")

	cfg := config.DefaultConfig()
	cfg.Buckbot.Model = "buckbot/reviewer"
	cfg.Models.Review = "config/reviewer"
	cfg.Models.Execution = "config/executor"

	if got := resolveReviewModel(cfg); got != "buckbot/reviewer" {
		t.Fatalf("resolveReviewModel() = %q, want buckbot/reviewer", got)
	}
}

func TestResolveReviewModelAppliesCommandReasoningSuffix(t *testing.T) {
	t.Setenv("BUCKLEY_REVIEW_BACKEND", "")
	t.Setenv("BUCKLEY_ONESHOT_BACKEND", "")
	previous := modelOverrideFlag
	modelOverrideFlag = "codex/gpt-5.6-terra-high"
	t.Cleanup(func() { modelOverrideFlag = previous })

	cfg := config.DefaultConfig()
	cfg.Models.Reasoning = ""
	if got := resolveReviewModel(cfg); got != "codex/gpt-5.6-terra" {
		t.Fatalf("resolveReviewModel() = %q, want codex/gpt-5.6-terra", got)
	}
	if cfg.Models.Reasoning != "high" {
		t.Fatalf("reasoning = %q, want high", cfg.Models.Reasoning)
	}
	if got := reviewReasoningOverride(); got != "high" {
		t.Fatalf("review reasoning override = %q, want high", got)
	}
}

func TestResolveReviewModelUsesCodexAdaptiveBaseline(t *testing.T) {
	t.Setenv("BUCKLEY_REVIEW_BACKEND", "")
	t.Setenv("BUCKLEY_ONESHOT_BACKEND", "")
	previous := modelOverrideFlag
	modelOverrideFlag = "codex/auto"
	t.Cleanup(func() { modelOverrideFlag = previous })

	if got := resolveReviewModel(config.DefaultConfig()); got != codexReviewModelStandard {
		t.Fatalf("resolveReviewModel() = %q, want Terra baseline", got)
	}
	if !isAdaptiveCodexReviewSelector(resolveReviewModelSelector(config.DefaultConfig())) {
		t.Fatal("codex/auto did not enable adaptive model selection")
	}
}

func TestResolveReviewBackendModelOverride_AgyAndCodex(t *testing.T) {
	t.Setenv("BUCKLEY_REVIEW_BACKEND", "")
	t.Setenv("BUCKLEY_ONESHOT_BACKEND", "")

	tests := []struct {
		name         string
		backend      string
		override     string
		want         string
		wantNonEmpty bool
	}{
		{name: "agy default", backend: "antigravity", override: "", wantNonEmpty: true},
		{name: "codex default", backend: "codex", override: "", wantNonEmpty: true},
		{name: "agy preserves explicit", backend: "antigravity", override: "agy/custom-model", want: "agy/custom-model"},
		{name: "codex preserves explicit", backend: "codex", override: "codex/custom-model", want: "codex/custom-model"},
		{name: "api default empty", backend: "api", override: "", want: ""},
		{name: "api preserves explicit", backend: "api", override: "custom/model", want: "custom/model"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := resolveReviewBackendModelOverride(tt.backend, tt.override)
			if tt.wantNonEmpty {
				if got == "" {
					t.Fatalf("resolveReviewBackendModelOverride(%q, %q) = %q, want non-empty", tt.backend, tt.override, got)
				}
				return
			}
			if got != tt.want {
				t.Fatalf("resolveReviewBackendModelOverride(%q, %q) = %q, want %q", tt.backend, tt.override, got, tt.want)
			}
		})
	}
}

func TestParseReviewCommandOptions_BackendFlag(t *testing.T) {
	tests := []struct {
		name           string
		args           []string
		reviewBackend  string
		oneshotBackend string
		want           string
		wantErr        bool
	}{
		{name: "flag agy", args: []string{"--backend", "agy", "123"}, want: "antigravity"},
		{name: "flag antigravity", args: []string{"--backend", "antigravity", "123"}, want: "antigravity"},
		{name: "review env agy", args: []string{"123"}, reviewBackend: "agy", want: "antigravity"},
		{name: "oneshot env agy", args: []string{"123"}, oneshotBackend: "agy", want: "antigravity"},
		{name: "flag claude rejected", args: []string{"--backend", "claude", "123"}, wantErr: true},
		{name: "default api", args: []string{"123"}, want: "api"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("BUCKLEY_REVIEW_BACKEND", tt.reviewBackend)
			t.Setenv("BUCKLEY_ONESHOT_BACKEND", tt.oneshotBackend)
			opts, err := parseReviewPRCommandOptions(tt.args)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("parseReviewPRCommandOptions(%v) backend = %q, want error", tt.args, opts.backend)
				}
				return
			}
			if err != nil {
				t.Fatalf("parseReviewPRCommandOptions(%v) error = %v, want backend %q", tt.args, err, tt.want)
			}
			if opts.backend != tt.want {
				t.Fatalf("parseReviewPRCommandOptions(%v) backend = %q, want %q", tt.args, opts.backend, tt.want)
			}
		})
	}
}

func TestNormalizeReviewCommandScope(t *testing.T) {
	tests := []struct {
		name  string
		scope string
		want  string
	}{
		{name: "empty", scope: "", want: commands.ReviewScopeWorktree},
		{name: "worktree", scope: "worktree", want: commands.ReviewScopeWorktree},
		{name: "commits alias", scope: "commits", want: commands.ReviewScopeBranch},
		{name: "local alias", scope: "local", want: commands.ReviewScopeChanges},
		{name: "unknown", scope: "surprise", want: commands.ReviewScopeWorktree},
	}

	for _, tt := range tests {
		if got := normalizeReviewCommandScope(tt.scope); got != tt.want {
			t.Fatalf("%s: normalizeReviewCommandScope(%q) = %q, want %q", tt.name, tt.scope, got, tt.want)
		}
	}
}

func TestBranchReviewSnapshotPolicyMatchesReviewScope(t *testing.T) {
	tests := []struct {
		name            string
		scope           string
		includeUnstaged bool
		untrackedPaths  []string
		want            model.ReviewSnapshotMode
	}{
		{name: "branch ignores local state", scope: commands.ReviewScopeBranch, includeUnstaged: true, want: model.ReviewSnapshotHead},
		{name: "worktree staged only", scope: commands.ReviewScopeWorktree, includeUnstaged: false, want: model.ReviewSnapshotIndex},
		{name: "worktree auto-captures safe untracked state", scope: commands.ReviewScopeWorktree, includeUnstaged: true, want: model.ReviewSnapshotWorktree},
		{name: "worktree explicitly includes reviewable untracked state", scope: commands.ReviewScopeWorktree, includeUnstaged: true, untrackedPaths: []string{"new.go"}, want: model.ReviewSnapshotWorktree},
		{name: "local changes staged only", scope: commands.ReviewScopeChanges, includeUnstaged: false, want: model.ReviewSnapshotIndex},
		{name: "local changes auto-capture safe untracked state", scope: commands.ReviewScopeChanges, includeUnstaged: true, want: model.ReviewSnapshotWorktree},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			policy := branchReviewSnapshotPolicy(tt.scope, tt.includeUnstaged, tt.untrackedPaths)
			if got := policy.Mode; got != tt.want {
				t.Fatalf("snapshot mode = %q, want %q", got, tt.want)
			}
			if tt.want == model.ReviewSnapshotWorktree {
				if len(tt.untrackedPaths) > 0 && len(policy.UntrackedPaths) != 1 {
					t.Fatalf("snapshot untracked allowlist = %v, want one path", policy.UntrackedPaths)
				}
				if len(tt.untrackedPaths) == 0 && !policy.IncludeUntracked {
					t.Fatalf("snapshot policy IncludeUntracked = false, want automatic safe capture")
				}
			}
		})
	}
}

func TestParseReviewCommandOptionsRequiresExplicitSafeUntrackedMode(t *testing.T) {
	opts, err := parseReviewCommandOptions([]string{"--scope", "worktree", "--include-untracked", "helper.go", "--include-untracked", "pkg/new.go", "--no-interactive"})
	if err != nil {
		t.Fatalf("parseReviewCommandOptions() error = %v", err)
	}
	if len(opts.untrackedPaths) != 2 || opts.untrackedPaths[0] != "helper.go" || opts.untrackedPaths[1] != "pkg/new.go" {
		t.Fatalf("untrackedPaths = %v, want explicit path allowlist", opts.untrackedPaths)
	}

	for _, args := range [][]string{
		{"--scope", "branch", "--include-untracked", "helper.go"},
		{"--scope", "changes", "--include-untracked", "helper.go"},
		{"--scope", "worktree", "--unstaged=false", "--include-untracked", "helper.go"},
		{"--project", "--include-untracked", "helper.go"},
	} {
		if _, err := parseReviewCommandOptions(args); err == nil {
			t.Fatalf("parseReviewCommandOptions(%v) succeeded, want unsafe-mode error", args)
		}
	}
}

func TestReviewResultFromAgentExposesPrimaryAndCriticAttempts(t *testing.T) {
	got := reviewResultFromAgent(&oneshot.RunResult{
		Attempts:        3,
		PrimaryAttempts: 1,
		CriticAttempts:  2,
		HostEvidence: []oneshot.AgentToolCall{
			{Name: "run_verification", Success: true, Data: map[string]any{"status": "PASS"}},
			{Name: "run_verification", Success: false},
			{
				Name: "run_verification", Success: true,
				Data: map[string]any{
					"kind": "test", "language": "node", "status": "NOT_APPLICABLE",
					"evidence": "NO_TEST_GATE", "no_test_script": true,
				},
			},
		},
	}, nil)

	if got.attempts != 3 || got.primary != 1 || got.criticAttempts != 2 {
		t.Fatalf("attempt counts = total:%d primary:%d critic:%d, want 3/1/2",
			got.attempts, got.primary, got.criticAttempts)
	}
	if got.hostEvidence != 3 || got.hostPasses != 1 || got.hostNotApplicable != 1 {
		t.Fatalf("host evidence = %d total/%d passed/%d not applicable, want 3/1/1",
			got.hostEvidence, got.hostPasses, got.hostNotApplicable)
	}
	if summary := reviewHostEvidenceSummary(got); summary != "Harness verification: 1 passed · 1 not applicable · 0 failed · 1 unavailable · 3 total" {
		t.Fatalf("host evidence summary = %q", summary)
	}
}

func TestReviewEvidencePresentationStatusKeepsNoTestGateDistinctFromPass(t *testing.T) {
	typed := oneshot.AgentToolCall{
		Name: "run_verification", Success: true,
		Data: map[string]any{
			"kind": "test", "language": "node", "status": "NOT_APPLICABLE",
			"evidence": "NO_TEST_GATE", "no_test_script": true,
		},
	}
	if got := reviewEvidencePresentationStatus(typed); got != "NOT_APPLICABLE" {
		t.Fatalf("typed no-test gate status = %q", got)
	}
	if got := reviewEvidencePresentationStatus(oneshot.AgentToolCall{
		Name: "read_file", Success: true, Data: map[string]any{"status": "completed"},
	}); got != "PASS" {
		t.Fatalf("ordinary successful tool status = %q", got)
	}

	for name, mutate := range map[string]func(*oneshot.AgentToolCall){
		"missing policy evidence": func(call *oneshot.AgentToolCall) { call.Data["evidence"] = "CONFIRMED_PASS" },
		"wrong language":          func(call *oneshot.AgentToolCall) { call.Data["language"] = "go" },
		"unsuccessful":            func(call *oneshot.AgentToolCall) { call.Success = false },
	} {
		t.Run(name, func(t *testing.T) {
			candidate := typed
			candidate.Data = make(map[string]any, len(typed.Data))
			for key, value := range typed.Data {
				candidate.Data[key] = value
			}
			mutate(&candidate)
			if got := reviewEvidencePresentationStatus(candidate); got != "FAILED_OR_UNAVAILABLE" {
				t.Fatalf("malformed no-test gate status = %q", got)
			}
		})
	}
}

func TestReviewResultFromAgentIgnoresTypedNilReview(t *testing.T) {
	var typedNil *commands.ReviewAgentResult
	got := reviewResultFromAgent(&oneshot.RunResult{Value: typedNil}, nil)

	if got == nil {
		t.Fatal("reviewResultFromAgent() = nil, want an empty result")
	}
	if got.reviewText != "" || got.parsed != nil {
		t.Fatalf("review result = %#v, want no review content", got)
	}
}

func TestReviewValidationRepairLinesExplainBoundedRetries(t *testing.T) {
	longReason := strings.Repeat("x", 220)
	trace := &transparency.Trace{Attempts: []transparency.TraceAttempt{
		{Phase: "primary", Attempt: 1, ValidationError: "missing coverage evidence"},
		{Phase: "primary", Attempt: 2},
		{Phase: "approval critic", Attempt: 1, ValidationError: longReason},
	}}

	got := reviewValidationRepairLines(trace)
	if len(got) != 2 {
		t.Fatalf("repair lines = %v, want two", got)
	}
	if got[0] != "Primary attempt 1: missing coverage evidence" {
		t.Fatalf("first repair line = %q", got[0])
	}
	if !strings.HasPrefix(got[1], "Approval critic attempt 1: ") || !strings.HasSuffix(got[1], "…") {
		t.Fatalf("second repair line = %q", got[1])
	}
}

func TestReviewResultFromAgentPreservesIncompleteState(t *testing.T) {
	exitCode := 0
	got := reviewResultFromAgent(&oneshot.RunResult{
		Value: &commands.ReviewAgentResult{Review: "partial review"},
		ToolEvidence: []oneshot.AgentToolCall{
			{
				ID: "host-evidence-1", Name: "run_verification", Arguments: `{"kind":"test","language":"go"}`, Result: "status PASS", Success: true,
				Data: map[string]any{"status": "PASS"},
			},
			{
				ID: "host-evidence-2", Name: "run_verification", Arguments: `{"kind":"test","language":"node","path":"docs"}`,
				Result: "status NOT_APPLICABLE evidence NO_TEST_GATE", Success: true,
				Data: map[string]any{
					"kind": "test", "language": "node", "status": "NOT_APPLICABLE",
					"evidence": "NO_TEST_GATE", "no_test_script": true,
				},
			},
		},
		CommandEvidence: []model.CommandExecutionEvidence{{
			Command: "go test ./pkg/oneshot", Status: "completed", ExitCode: &exitCode, AggregatedOutput: "ok pkg/oneshot",
		}},
		Trace: &transparency.Trace{Attempts: []transparency.TraceAttempt{{
			Phase:   "primary",
			Attempt: 1,
			Trace: &transparency.Trace{
				Content:  "raw rejected response",
				Duration: 2 * time.Second,
				Tokens:   transparency.TokenUsage{Input: 120, Output: 30},
				ModelExecutions: []transparency.ExecutionIdentityTrace{{
					RequestedModel: "review-alias",
					SelectedModel:  "review-provider/model",
					ProviderID:     "review-provider",
					ResponseModel:  "actual-review-model",
					ResponseID:     "raw-response-id-not-for-public-comments",
				}},
				Request:  &transparency.RequestTrace{MaxTokens: 32768, ReasoningMaxTokens: 4096},
				Response: &transparency.ResponseTrace{FinishReason: "stop"},
			},
		}}},
		Incomplete:       true,
		IncompleteReason: "context deadline exceeded",
	}, nil)
	for _, want := range []string{
		"Incomplete review",
		"partial review",
		"Preserved execution evidence",
		"host-evidence-1",
		"`host-evidence-2` `run_verification`: NOT_APPLICABLE",
		"go test ./pkg/oneshot",
		"Review attempt diagnostics",
		"Finish reason: `stop`",
		"120 input and 30 output",
		"Request limits: 32768 completion tokens (4096 reasoning tokens)",
		"raw rejected response",
	} {
		if !strings.Contains(got.reviewText, want) {
			t.Fatalf("incomplete review missing %q: %#v", want, got)
		}
	}
	if !got.incomplete || !strings.Contains(got.incompleteWhy, "deadline") {
		t.Fatalf("incomplete review result = %#v", got)
	}
	if got.parsed != nil {
		t.Fatal("incomplete review must not retain a parsed merge verdict")
	}
	if strings.Contains(got.reviewText, "`host-evidence-2` `run_verification`: PASS") {
		t.Fatal("incomplete salvage rendered typed NO_TEST_GATE as PASS")
	}
	if got.trace == nil || len(got.trace.Attempts) != 1 || len(got.trace.Attempts[0].Trace.ModelExecutions) != 1 {
		t.Fatalf("trace identities = %#v, want preserved model execution identity", got.trace)
	}
	if strings.Contains(got.reviewText, "raw-response-id-not-for-public-comments") || strings.Contains(got.reviewText, "actual-review-model") {
		t.Fatalf("review text exposed raw execution identity: %s", got.reviewText)
	}
}

func TestReviewCommandFailureDiscardsIncompleteReview(t *testing.T) {
	sentinel := errors.New("schema validation failed")
	err := reviewCommandFailure(sentinel, &reviewCommandResult{
		reviewText: "## Grade: A\n\n## Summary\npartial",
		incomplete: true,
	})
	if !errors.Is(err, sentinel) {
		t.Fatalf("error = %v, want wrapped validation error", err)
	}
	if !strings.Contains(err.Error(), "incomplete review discarded") || !strings.Contains(err.Error(), "no review was emitted") {
		t.Fatalf("error = %v, want fail-closed output message", err)
	}
	if err := reviewCommandFailure(sentinel, &reviewCommandResult{}); !errors.Is(err, sentinel) || err.Error() != sentinel.Error() {
		t.Fatalf("complete failure = %v, want original error", err)
	}
}

func TestReviewResultFromAgent_LowDiskInfrastructureText(t *testing.T) {
	call := oneshot.AgentToolCall{Name: "run_verification", Error: "remote build host low on disk (wrapper exit 91); infrastructure failure, verification unavailable", Data: map[string]any{"status": "UNAVAILABLE", "evidence": "INCONCLUSIVE"}}
	for _, incomplete := range []bool{false, true} {
		result := reviewResultFromAgent(&oneshot.RunResult{ToolEvidence: []oneshot.AgentToolCall{call}, Incomplete: incomplete}, nil)
		if !strings.Contains(result.reviewText, "remote build host low on disk") || !strings.Contains(result.reviewText, "Infrastructure failure") {
			t.Fatalf("review omits infrastructure failure: %s", result.reviewText)
		}
		if got := reviewEvidencePresentationStatus(call); !strings.HasPrefix(got, "INCONCLUSIVE") {
			t.Fatalf("status: %s", got)
		}
	}
}
