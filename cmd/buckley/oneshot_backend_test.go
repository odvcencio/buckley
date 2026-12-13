package main

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"m31labs.dev/buckley/pkg/config"
	"m31labs.dev/buckley/pkg/model"
	"m31labs.dev/buckley/pkg/oneshot"
)

type oneshotProfileReasoningChecker map[string]bool

func (c oneshotProfileReasoningChecker) SupportsReasoning(modelID string) bool {
	return c[modelID]
}

func TestResolveOneshotBackendPrecedence(t *testing.T) {
	t.Setenv(envOneshotBackend, "claude")
	t.Setenv(envCommitBackend, "codex")

	got, err := resolveOneshotBackend("commit", "")
	if err != nil {
		t.Fatalf("resolveOneshotBackend: %v", err)
	}
	if got != oneshot.CLIBackendCodex {
		t.Fatalf("backend = %q, want codex", got)
	}

	got, err = resolveOneshotBackend("pr", "")
	if err != nil {
		t.Fatalf("resolveOneshotBackend: %v", err)
	}
	if got != oneshot.CLIBackendClaude {
		t.Fatalf("backend = %q, want claude", got)
	}

	got, err = resolveOneshotBackend("commit", "api")
	if err != nil {
		t.Fatalf("resolveOneshotBackend: %v", err)
	}
	if got != oneshotBackendAPI {
		t.Fatalf("backend = %q, want api", got)
	}
}

func TestResolveOneshotBackendRejectsInvalid(t *testing.T) {
	if _, err := resolveOneshotBackend("commit", "wat"); err == nil {
		t.Fatal("expected invalid backend error")
	}
}

func TestResolveOneshotBackendReviewEnvAgy(t *testing.T) {
	t.Setenv(envOneshotBackend, "codex")
	t.Setenv(envReviewBackend, "agy")

	for _, command := range []string{"review", "review-pr", "buckbot"} {
		got, err := resolveOneshotBackend(command, "")
		if err != nil {
			t.Fatalf("resolveOneshotBackend(%q): %v", command, err)
		}
		if got != oneshot.CLIBackendAntigravity {
			t.Fatalf("resolveOneshotBackend(%q) = %q, want %q", command, got, oneshot.CLIBackendAntigravity)
		}
	}

	got, err := resolveReviewBackend("")
	if err != nil {
		t.Fatalf("resolveReviewBackend: %v", err)
	}
	if got != oneshot.CLIBackendAntigravity {
		t.Fatalf("resolveReviewBackend = %q, want %q", got, oneshot.CLIBackendAntigravity)
	}
}

func TestResolveOneshotReviewBackendAllowlist(t *testing.T) {
	t.Setenv(envReviewBackend, "")
	t.Setenv(envOneshotBackend, "")

	for _, tc := range []struct{ in, want string }{
		{in: "api", want: oneshotBackendAPI},
		{in: "codex", want: oneshot.CLIBackendCodex},
		{in: "agy", want: oneshot.CLIBackendAntigravity},
		{in: "antigravity", want: oneshot.CLIBackendAntigravity},
	} {
		got, err := resolveReviewBackend(tc.in)
		if err != nil {
			t.Fatalf("resolveReviewBackend(%q): %v", tc.in, err)
		}
		if got != tc.want {
			t.Fatalf("resolveReviewBackend(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}

	if _, err := resolveReviewBackend("claude"); err == nil {
		t.Fatal("resolveReviewBackend(claude): expected error")
	}
}

func TestResolveOneshotToolPricingAgyRoute(t *testing.T) {
	pricing, pricingUnknown := resolveOneshotToolPricing(model.ModelRoute{ProviderID: "agy", SelectedModel: "agy/gemini-test"}, nil)
	if pricingUnknown {
		t.Fatal("agy route pricingUnknown = true, want false")
	}
	if pricing.InputPerMillion != 0 || pricing.OutputPerMillion != 0 || pricing.CachedInputPerMillion != 0 || pricing.CacheWritePerMillion != 0 {
		t.Fatalf("agy route pricing = %+v, want zero", pricing)
	}
}

func TestNewAgyRouteToolInvoker(t *testing.T) {
	t.Setenv(envAgyCommand, "")
	t.Setenv(envAntigravityCommand, "")

	cfg := config.DefaultConfig()
	inv, err := newAgyRouteToolInvoker(model.ModelRoute{ProviderID: "agy", SelectedModel: "agy/gemini-4-hydrogen-medium"}, "gemini-fallback", cfg)
	if err != nil {
		t.Fatalf("newAgyRouteToolInvoker: %v", err)
	}
	if _, ok := inv.(*oneshot.CLIInvoker); !ok {
		t.Fatalf("newAgyRouteToolInvoker = %T, want *oneshot.CLIInvoker", inv)
	}

	inv, err = newAgyRouteToolInvoker(model.ModelRoute{ProviderID: "agy"}, "agy/gemini-4-hydrogen-medium", nil)
	if err != nil {
		t.Fatalf("newAgyRouteToolInvoker fallback: %v", err)
	}
	if _, ok := inv.(*oneshot.CLIInvoker); !ok {
		t.Fatalf("newAgyRouteToolInvoker fallback = %T, want *oneshot.CLIInvoker", inv)
	}

	inv, err = newAgyRouteToolInvoker(model.ModelRoute{ProviderID: "agy", SelectedModel: "default"}, "", nil)
	if err != nil {
		t.Fatalf("newAgyRouteToolInvoker default model: %v", err)
	}
	if _, ok := inv.(*oneshot.CLIInvoker); !ok {
		t.Fatalf("newAgyRouteToolInvoker default model = %T, want *oneshot.CLIInvoker", inv)
	}
}

func TestResolveCommitModelIDUsesUtilityOnlyForAPI(t *testing.T) {
	t.Setenv("BUCKLEY_MODEL_COMMIT", "")
	cfg := config.DefaultConfig()
	cfg.Models.Utility.Commit = "openai/gpt-test"

	if got := resolveCommitModelID("", cfg, oneshotBackendAPI); got != "openai/gpt-test" {
		t.Fatalf("API model = %q, want utility commit model", got)
	}
	if got := resolveCommitModelID("", cfg, oneshot.CLIBackendCodex); got != "" {
		t.Fatalf("CLI model = %q, want Codex CLI default", got)
	}
	if got := resolveCommitModelID("openai/gpt-explicit", cfg, oneshot.CLIBackendCodex); got != "gpt-explicit" {
		t.Fatalf("explicit CLI model = %q, want stripped provider prefix", got)
	}
}

func TestCLICommandForBackendUsesEnvOverride(t *testing.T) {
	t.Setenv(envCodexCommand, "/opt/bin/codex")
	t.Setenv(envClaudeCommand, "/opt/bin/claude")

	if got := cliCommandForBackend(oneshot.CLIBackendCodex); got != "/opt/bin/codex" {
		t.Fatalf("codex command = %q", got)
	}
	if got := cliCommandForBackend(oneshot.CLIBackendClaude); got != "/opt/bin/claude" {
		t.Fatalf("claude command = %q", got)
	}
}

func TestResolveOneshotBackendAntigravityAndAgyAlias(t *testing.T) {
	t.Setenv(envOneshotBackend, "")
	t.Setenv(envCommitBackend, "")
	t.Setenv(envPRBackend, "")

	for _, raw := range []string{"antigravity", "agy", " AGY ", "Antigravity"} {
		got, err := resolveOneshotBackend("commit", raw)
		if err != nil {
			t.Fatalf("resolveOneshotBackend(commit, %q): %v", raw, err)
		}
		if got != oneshot.CLIBackendAntigravity {
			t.Fatalf("resolveOneshotBackend(commit, %q) = %q, want %q", raw, got, oneshot.CLIBackendAntigravity)
		}
	}

	t.Setenv(envOneshotBackend, "agy")
	got, err := resolveOneshotBackend("pr", "")
	if err != nil || got != oneshot.CLIBackendAntigravity {
		t.Fatalf("BUCKLEY_ONESHOT_BACKEND=agy -> %q, %v", got, err)
	}

	t.Setenv(envCommitBackend, "antigravity")
	got, err = resolveOneshotBackend("commit", "")
	if err != nil || got != oneshot.CLIBackendAntigravity {
		t.Fatalf("BUCKLEY_COMMIT_BACKEND=antigravity -> %q, %v", got, err)
	}

	t.Setenv(envPRBackend, "agy")
	got, err = resolveOneshotBackend("pr", "")
	if err != nil || got != oneshot.CLIBackendAntigravity {
		t.Fatalf("BUCKLEY_PR_BACKEND=agy -> %q, %v", got, err)
	}
}

func TestAntigravityCommandAndModelResolution(t *testing.T) {
	t.Setenv(envAgyCommand, "")
	t.Setenv(envAntigravityCommand, "")
	if got := cliCommandForBackend(oneshot.CLIBackendAntigravity); got != "agy" {
		t.Fatalf("default antigravity command = %q, want agy", got)
	}
	if got := cliCommandForBackend(oneshot.CLIBackendAgy); got != "agy" {
		t.Fatalf("default agy alias command = %q, want agy", got)
	}

	t.Setenv(envAntigravityCommand, "/opt/bin/antigravity-cli")
	if got := cliCommandForBackend(oneshot.CLIBackendAntigravity); got != "/opt/bin/antigravity-cli" {
		t.Fatalf("BUCKLEY_ANTIGRAVITY_COMMAND = %q, want /opt/bin/antigravity-cli", got)
	}

	t.Setenv(envAgyCommand, "/opt/bin/agy")
	if got := cliCommandForBackend(oneshot.CLIBackendAntigravity); got != "/opt/bin/agy" {
		t.Fatalf("BUCKLEY_AGY_COMMAND precedence = %q, want /opt/bin/agy", got)
	}

	t.Setenv("BUCKLEY_MODEL_COMMIT", "")
	t.Setenv("BUCKLEY_MODEL_PR", "")
	cfg := config.DefaultConfig()
	cfg.Models.Utility.Commit = "openai/gpt-test"
	cfg.Models.Utility.PR = "openai/gpt-pr"

	if got := resolveCommitModelID("", cfg, oneshot.CLIBackendAntigravity); got != "" {
		t.Fatalf("default antigravity commit model = %q, want empty (agy default)", got)
	}
	if got := resolvePRModelID("", cfg, oneshot.CLIBackendAntigravity); got != "" {
		t.Fatalf("default antigravity PR model = %q, want empty (agy default)", got)
	}
	for _, tc := range []struct {
		in   string
		want string
	}{
		{in: "antigravity/gemini-4-neon-high", want: "gemini-4-neon-high"},
		{in: "agy/gemini-4-hydrogen-medium", want: "gemini-4-hydrogen-medium"},
		{in: "google/gemini-3.8-flash-medium", want: "gemini-3.8-flash-medium"},
		{in: "gemini-4-carbon-high", want: "gemini-4-carbon-high"},
	} {
		if got := resolveCommitModelID(tc.in, cfg, oneshot.CLIBackendAntigravity); got != tc.want {
			t.Fatalf("resolveCommitModelID(%q, antigravity) = %q, want %q", tc.in, got, tc.want)
		}
		if got := resolvePRModelID(tc.in, cfg, oneshot.CLIBackendAntigravity); got != tc.want {
			t.Fatalf("resolvePRModelID(%q, antigravity) = %q, want %q", tc.in, got, tc.want)
		}
	}

	cfg.Models.Reasoning = "auto"
	if got := cliReasoningEffort(cfg, oneshot.CLIBackendAntigravity); got != "" {
		t.Fatalf("auto effort for antigravity = %q, want empty", got)
	}
	cfg.Models.Reasoning = "high"
	if got := cliReasoningEffort(cfg, oneshot.CLIBackendAntigravity); got != "high" {
		t.Fatalf("explicit effort for antigravity = %q, want high", got)
	}

	for _, backend := range []string{oneshot.CLIBackendAntigravity, oneshot.CLIBackendAgy} {
		inv, err := newOneshotToolInvoker(backend, "commit", "gemini-4-hydrogen-medium", cfg, nil, nil)
		if err != nil {
			t.Fatalf("newOneshotToolInvoker(%q): %v", backend, err)
		}
		if _, ok := inv.(*oneshot.CLIInvoker); !ok {
			t.Fatalf("newOneshotToolInvoker(%q) = %T, want *oneshot.CLIInvoker", backend, inv)
		}
	}
}

func TestResolveOneshotRequestProfileCommit(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Models.Reasoning = "auto"

	profile := resolveOneshotRequestProfile("commit", cfg, oneshotProfileReasoningChecker{"reasoning-model": true}, "reasoning-model")
	assertOneshotProfile(t, profile, 4096, true, 0.2, &model.ReasoningConfig{Effort: "low"})
}

func TestResolveOneshotRequestProfilePR(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Models.Reasoning = "auto"

	profile := resolveOneshotRequestProfile("pr", cfg, oneshotProfileReasoningChecker{"reasoning-model": true}, "reasoning-model")
	assertOneshotProfile(t, profile, 8192, true, 0.2, &model.ReasoningConfig{Effort: "medium"})
}

func TestResolveOneshotRequestProfileDisablesReasoningWhenConfiguredOff(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Models.Reasoning = "off"

	profile := resolveOneshotRequestProfile("commit", cfg, oneshotProfileReasoningChecker{"reasoning-model": true}, "reasoning-model")
	if profile.Reasoning == nil || profile.Reasoning.Enabled == nil || *profile.Reasoning.Enabled {
		t.Fatalf("Reasoning = %+v, want explicit enabled=false", profile.Reasoning)
	}
	if profile.Reasoning.Effort != "" {
		t.Fatalf("Reasoning.Effort = %q, want empty when disabled", profile.Reasoning.Effort)
	}
}

func TestResolveOneshotRequestProfileOmitsReasoningWhenUnsupported(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Models.Reasoning = "auto"

	profile := resolveOneshotRequestProfile("commit", cfg, oneshotProfileReasoningChecker{}, "reasoning-model")
	if profile.Reasoning != nil {
		t.Fatalf("Reasoning = %+v, want nil for unsupported model", profile.Reasoning)
	}
	if profile.MaxOutputTokens != 4096 || !profile.RequireTool {
		t.Fatalf("commit transport profile was not preserved without reasoning: %+v", profile)
	}
}

func TestNewOneshotToolInvokerWarnsOnceForUnknownReasoningMetadata(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Models.DefaultProvider = "openai_compatible"
	cfg.Models.Reasoning = "auto"
	cfg.Providers.OpenAICompatible.Enabled = true
	cfg.Providers.OpenAICompatible.BaseURL = "https://example.invalid/v1"
	mgr, err := model.NewManager(cfg)
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}

	stderr := captureOneshotStderr(t, func() {
		invoker, err := newOneshotToolInvoker(oneshotBackendAPI, "commit", "future\nmodel", cfg, mgr, nil)
		if err != nil {
			t.Fatalf("newOneshotToolInvoker: %v", err)
		}
		if invoker == nil {
			t.Fatal("newOneshotToolInvoker returned nil invoker")
		}
	})
	if !strings.Contains(stderr, "buckley: reasoning disabled") || !strings.Contains(stderr, "capability metadata is unavailable") {
		t.Fatalf("stderr = %q, want unknown metadata diagnostic", stderr)
	}
	if strings.Contains(stderr, "\nmodel") {
		t.Fatalf("stderr contains unsanitized model label: %q", stderr)
	}
	if strings.Count(stderr, "reasoning disabled") != 1 {
		t.Fatalf("stderr = %q, want one diagnostic", stderr)
	}
}

func TestNewOneshotToolInvokerDoesNotWarnWhenReasoningExplicitlyOff(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Models.DefaultProvider = "openai_compatible"
	cfg.Models.Reasoning = "off"
	cfg.Providers.OpenAICompatible.Enabled = true
	cfg.Providers.OpenAICompatible.BaseURL = "https://example.invalid/v1"
	mgr, err := model.NewManager(cfg)
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}

	stderr := captureOneshotStderr(t, func() {
		invoker, err := newOneshotToolInvoker(oneshotBackendAPI, "commit", "future-model", cfg, mgr, nil)
		if err != nil {
			t.Fatalf("newOneshotToolInvoker: %v", err)
		}
		if invoker == nil {
			t.Fatal("newOneshotToolInvoker returned nil invoker")
		}
	})
	if stderr != "" {
		t.Fatalf("stderr = %q, want no diagnostic", stderr)
	}
}

func captureOneshotStderr(t *testing.T, fn func()) string {
	t.Helper()
	old := os.Stderr
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe: %v", err)
	}
	os.Stderr = w
	restored := false
	restore := func() {
		if restored {
			return
		}
		os.Stderr = old
		_ = w.Close()
		_ = r.Close()
		restored = true
	}
	defer restore()
	t.Cleanup(restore)
	fn()
	if err := w.Close(); err != nil {
		t.Fatalf("close stderr pipe writer: %v", err)
	}
	os.Stderr = old
	out, err := io.ReadAll(r)
	if err != nil {
		t.Fatalf("read stderr pipe: %v", err)
	}
	if err := r.Close(); err != nil {
		t.Fatalf("close stderr pipe reader: %v", err)
	}
	restored = true
	return string(out)
}

func assertOneshotProfile(t *testing.T, profile oneshot.RequestProfile, wantMaxOutput int, wantRequireTool bool, wantTemperature float64, wantReasoning *model.ReasoningConfig) {
	t.Helper()
	if profile.MaxOutputTokens != wantMaxOutput {
		t.Fatalf("MaxOutputTokens = %d, want %d", profile.MaxOutputTokens, wantMaxOutput)
	}
	if profile.RequireTool != wantRequireTool {
		t.Fatalf("RequireTool = %v, want %v", profile.RequireTool, wantRequireTool)
	}
	if profile.Temperature == nil || *profile.Temperature != wantTemperature {
		t.Fatalf("Temperature = %v, want %g", profile.Temperature, wantTemperature)
	}
	if wantReasoning == nil {
		if profile.Reasoning != nil {
			t.Fatalf("Reasoning = %+v, want nil", profile.Reasoning)
		}
		return
	}
	if profile.Reasoning == nil {
		t.Fatalf("Reasoning = nil, want %+v", wantReasoning)
	}
	if profile.Reasoning.Effort != wantReasoning.Effort || profile.Reasoning.MaxTokens != wantReasoning.MaxTokens {
		t.Fatalf("Reasoning = %+v, want %+v", profile.Reasoning, wantReasoning)
	}
}

func TestInitOneshotDependenciesAppliesProjectTrustForCLIBackend(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv(envBuckleyDataDir, "")
	t.Setenv("BUCKLEY_APPROVAL_MODE", "yolo")
	t.Setenv("BUCKLEY_TRUST_LEVEL", "autonomous")
	t.Setenv("BUCKLEY_TOOL_SANDBOX_ALLOW_NETWORK", "true")

	repoRoot := t.TempDir()
	if err := os.Mkdir(filepath.Join(repoRoot, ".git"), 0o755); err != nil {
		t.Fatalf("mkdir .git: %v", err)
	}
	oldWD, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	if err := os.Chdir(repoRoot); err != nil {
		t.Fatalf("chdir repo: %v", err)
	}
	t.Cleanup(func() {
		if err := os.Chdir(oldWD); err != nil {
			t.Fatalf("restore cwd: %v", err)
		}
	})

	storePath, err := resolveProjectTrustPath()
	if err != nil {
		t.Fatalf("resolveProjectTrustPath: %v", err)
	}
	store, err := loadProjectTrustStore(storePath)
	if err != nil {
		t.Fatalf("loadProjectTrustStore: %v", err)
	}
	if err := store.Set(repoRoot, projectTrustRestricted); err != nil {
		t.Fatalf("store.Set: %v", err)
	}

	cfg, mgr, storeHandle, err := initOneshotDependencies(oneshot.CLIBackendCodex)
	if err != nil {
		t.Fatalf("initOneshotDependencies: %v", err)
	}
	if mgr != nil {
		t.Fatal("CLI backend should not initialize model manager")
	}
	if storeHandle != nil {
		t.Fatal("CLI backend should not initialize storage")
	}
	if cfg.Approval.Mode != "safe" {
		t.Fatalf("approval mode=%q want safe", cfg.Approval.Mode)
	}
	if cfg.Orchestrator.TrustLevel != "conservative" {
		t.Fatalf("trust level=%q want conservative", cfg.Orchestrator.TrustLevel)
	}
	if cfg.Sandbox.AllowNetwork {
		t.Fatal("sandbox network should be disabled for restricted project")
	}
}
