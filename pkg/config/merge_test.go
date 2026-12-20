package config

import (
	"testing"
	"time"
)

// TestMergeConfigsFixesZeroOverrideBug proves the reflection-driven walker
// closes the zero-override gap PR #105's review flagged: several
// pre-reflection mergers gated non-bool scalars on
// `override.Field != zeroValue`, so an explicit zero/empty value in an
// override layer silently kept the base default instead of landing.
// mergeConfigs gates every field on raw presence instead, so an explicit
// zero always lands.
func TestMergeConfigsFixesZeroOverrideBug(t *testing.T) {
	base := DefaultConfig()
	if base.CostManagement.SessionBudget == 0 {
		t.Fatalf("expected a non-zero default session budget to exercise the fix")
	}
	if base.RetryPolicy.MaxRetries == 0 {
		t.Fatalf("expected a non-zero default max_retries to exercise the fix")
	}
	if base.Compaction.TaskInterval == 0 {
		t.Fatalf("expected a non-zero default compaction task_interval to exercise the fix")
	}
	if base.Artifacts.PlanningDir == "" {
		t.Fatalf("expected a non-empty default artifacts.planning_dir to exercise the fix")
	}

	override := &Config{}
	override.CostManagement.SessionBudget = 0
	override.RetryPolicy.MaxRetries = 0
	override.Compaction.TaskInterval = 0
	override.Artifacts.PlanningDir = ""
	raw := map[string]any{
		"cost_management": map[string]any{"session_budget": 0},
		"retry_policy":    map[string]any{"max_retries": 0},
		"compaction":      map[string]any{"task_interval": 0},
		"artifacts":       map[string]any{"planning_dir": ""},
	}

	mergeConfigs(base, override, raw, false)

	if base.CostManagement.SessionBudget != 0 {
		t.Errorf("expected explicit cost_management.session_budget=0 to override the default, got %v", base.CostManagement.SessionBudget)
	}
	if base.RetryPolicy.MaxRetries != 0 {
		t.Errorf("expected explicit retry_policy.max_retries=0 to override the default, got %v", base.RetryPolicy.MaxRetries)
	}
	if base.Compaction.TaskInterval != 0 {
		t.Errorf("expected explicit compaction.task_interval=0 to override the default, got %v", base.Compaction.TaskInterval)
	}
	if base.Artifacts.PlanningDir != "" {
		t.Errorf("expected explicit artifacts.planning_dir=\"\" to override the default, got %q", base.Artifacts.PlanningDir)
	}
}

// TestMergeConfigsPreservesZeroFieldsWhenAbsent is the control case for
// TestMergeConfigsFixesZeroOverrideBug: when an override layer doesn't
// mention a field at all, the base default must still survive.
func TestMergeConfigsPreservesZeroFieldsWhenAbsent(t *testing.T) {
	base := DefaultConfig()
	wantBudget := base.CostManagement.SessionBudget
	wantRetries := base.RetryPolicy.MaxRetries

	override := &Config{}
	raw := map[string]any{}

	mergeConfigs(base, override, raw, false)

	if base.CostManagement.SessionBudget != wantBudget {
		t.Errorf("expected cost_management.session_budget default to survive an absent override, got %v", base.CostManagement.SessionBudget)
	}
	if base.RetryPolicy.MaxRetries != wantRetries {
		t.Errorf("expected retry_policy.max_retries default to survive an absent override, got %v", base.RetryPolicy.MaxRetries)
	}
}

// TestMergeConfigsClosesLegacyCoverageGaps proves the reflective walker
// covers sections the hand-written mergers never wired up at all:
// sandbox.docker.*, notify.*, and prompt_cache.* had no merge logic in
// any loader_merge_*.go file, so setting them in a project or user
// config.yaml silently had no effect. Walking the whole Config struct by
// its yaml tags, instead of a hand-maintained per-field list, closes this
// class of gap by construction.
func TestMergeConfigsClosesLegacyCoverageGaps(t *testing.T) {
	base := DefaultConfig()
	if base.Sandbox.DockerSandbox.Enabled {
		t.Fatalf("expected docker sandbox disabled by default")
	}
	if base.Notify.Enabled {
		t.Fatalf("expected notify disabled by default")
	}
	if !base.PromptCache.Enabled {
		t.Fatalf("expected prompt cache enabled by default")
	}

	override := &Config{}
	override.Sandbox.DockerSandbox.Enabled = true
	override.Sandbox.DockerSandbox.Image = "custom:image"
	override.Notify.Enabled = true
	override.Notify.Slack.WebhookURL = "https://hooks.example/webhook"
	override.PromptCache.Enabled = true
	override.PromptCache.SystemMessages = 3
	raw := map[string]any{
		"sandbox": map[string]any{
			"docker": map[string]any{
				"enabled": true,
				"image":   "custom:image",
			},
		},
		"notify": map[string]any{
			"enabled": true,
			"slack": map[string]any{
				"webhook_url": "https://hooks.example/webhook",
			},
		},
		"prompt_cache": map[string]any{
			"enabled":         true,
			"system_messages": 3,
		},
	}

	mergeConfigs(base, override, raw, false)

	if !base.Sandbox.DockerSandbox.Enabled || base.Sandbox.DockerSandbox.Image != "custom:image" {
		t.Errorf("expected sandbox.docker.* to merge from YAML, got %+v", base.Sandbox.DockerSandbox)
	}
	if !base.Notify.Enabled || base.Notify.Slack.WebhookURL != "https://hooks.example/webhook" {
		t.Errorf("expected notify.* to merge from YAML, got %+v", base.Notify)
	}
	if !base.PromptCache.Enabled || base.PromptCache.SystemMessages != 3 {
		t.Errorf("expected prompt_cache.* to merge from YAML, got %+v", base.PromptCache)
	}
}

// TestMergeConfigsProjectScopeCannotLoosenSecurityBoundary asserts
// approval.mode, sandbox.mode, and sandbox.allow_unsafe stay
// user-config-only: a project config layer (./.buckley/config.yaml)
// setting any of them must be ignored, matching mergeApprovalConfig and
// mergeSandboxConfig's `if !projectScope` guard.
func TestMergeConfigsProjectScopeCannotLoosenSecurityBoundary(t *testing.T) {
	base := DefaultConfig()
	wantMode := base.Approval.Mode
	wantSandboxMode := base.Sandbox.Mode

	override := &Config{}
	override.Approval.Mode = "yolo"
	override.Sandbox.Mode = "disabled"
	override.Sandbox.AllowUnsafe = true
	raw := map[string]any{
		"approval": map[string]any{"mode": "yolo"},
		"sandbox": map[string]any{
			"mode":         "disabled",
			"allow_unsafe": true,
		},
	}

	mergeConfigs(base, override, raw, true)

	if base.Approval.Mode != wantMode {
		t.Errorf("expected project-scoped approval.mode override to be ignored, got %q", base.Approval.Mode)
	}
	if base.Sandbox.Mode != wantSandboxMode {
		t.Errorf("expected project-scoped sandbox.mode override to be ignored, got %q", base.Sandbox.Mode)
	}
	if base.Sandbox.AllowUnsafe {
		t.Errorf("expected project-scoped sandbox.allow_unsafe override to be ignored")
	}

	// The same override, applied at user scope, must take effect.
	base2 := DefaultConfig()
	mergeConfigs(base2, override, raw, false)
	if base2.Approval.Mode != "yolo" {
		t.Errorf("expected user-scoped approval.mode override to apply, got %q", base2.Approval.Mode)
	}
	if base2.Sandbox.Mode != "disabled" || !base2.Sandbox.AllowUnsafe {
		t.Errorf("expected user-scoped sandbox overrides to apply, got %+v", base2.Sandbox)
	}
}

// TestMergeConfigsModelRoutingMergesPerKey asserts providers.model_routing
// merges by key, retaining the built-in prefixes a project or user config
// doesn't mention, matching mergeProviderConfig's per-key ModelRouting
// merge.
func TestMergeConfigsModelRoutingMergesPerKey(t *testing.T) {
	base := DefaultConfig()
	if _, ok := base.Providers.ModelRouting["openai/"]; !ok {
		t.Fatalf("expected a built-in openai/ routing entry")
	}

	override := &Config{Providers: ProviderConfig{ModelRouting: map[string]string{
		"custom/": "customprovider",
	}}}
	raw := map[string]any{
		"providers": map[string]any{
			"model_routing": map[string]any{"custom/": "customprovider"},
		},
	}

	mergeConfigs(base, override, raw, false)

	if base.Providers.ModelRouting["custom/"] != "customprovider" {
		t.Errorf("expected custom/ routing entry to merge in")
	}
	if base.Providers.ModelRouting["openai/"] != "openai" {
		t.Errorf("expected built-in openai/ routing entry to survive the per-key merge")
	}
}

func TestMergeConfigsOpenAICompatibleSupportedParameters(t *testing.T) {
	base := DefaultConfig()
	override := &Config{Providers: ProviderConfig{OpenAICompatible: OpenAICompatibleConfig{
		SupportedParameters: map[string][]string{"glm-5.3-flash": {"tools"}},
		ContextLengths:      map[string]int{"glm-5.3-flash": 204800},
	}}}
	raw := map[string]any{
		"providers": map[string]any{
			"openai_compatible": map[string]any{
				"supported_parameters": map[string]any{"glm-5.3-flash": []any{"tools"}},
				"context_lengths":      map[string]any{"glm-5.3-flash": 204800},
			},
		},
	}

	mergeConfigs(base, override, raw, false)

	parameters := base.Providers.OpenAICompatible.SupportedParameters["glm-5.3-flash"]
	if len(parameters) != 1 || parameters[0] != "tools" {
		t.Fatalf("supported parameters = %v, want [tools]", parameters)
	}
	if !base.Providers.OpenAICompatible.Enabled {
		t.Fatal("an explicit OpenAI-compatible supported_parameters map should enable the provider")
	}
	if got := base.Providers.OpenAICompatible.ContextLengths["glm-5.3-flash"]; got != 204800 {
		t.Fatalf("context length = %d, want 204800", got)
	}
	override.Providers.OpenAICompatible.ContextLengths["glm-5.3-flash"] = 1
	if base.Providers.OpenAICompatible.ContextLengths["glm-5.3-flash"] != 204800 {
		t.Fatal("merged context lengths alias the override")
	}
	override.Providers.OpenAICompatible.SupportedParameters["glm-5.3-flash"][0] = "reasoning"
	if parameters[0] != "tools" {
		t.Fatal("merged supported parameters alias the override")
	}
}

// TestMergeConfigsOpenAICompatiblePricing covers the same silent-drop bug
// class as SupportedParameters/ContextLengths above: mergeOpenAICompatibleProvider
// copies OpenAICompatibleConfig field by field, so a field added to the
// struct without a matching merge case here never reaches the effective
// config, even though config.Load() reports no error (observed live: a
// providers.openai_compatible.pricing override was silently dropped,
// leaving CalculateBoundedCost rejecting the model exactly as before).
func TestMergeConfigsOpenAICompatiblePricing(t *testing.T) {
	base := DefaultConfig()
	override := &Config{Providers: ProviderConfig{OpenAICompatible: OpenAICompatibleConfig{
		Pricing: map[string]ModelPricingOverride{
			"deepseek-v4.1-flash": {InputPerMillion: 0, OutputPerMillion: 0},
		},
	}}}
	raw := map[string]any{
		"providers": map[string]any{
			"openai_compatible": map[string]any{
				"pricing": map[string]any{
					"deepseek-v4.1-flash": map[string]any{
						"input_per_million":  0,
						"output_per_million": 0,
					},
				},
			},
		},
	}

	mergeConfigs(base, override, raw, false)

	got, ok := base.Providers.OpenAICompatible.Pricing["deepseek-v4.1-flash"]
	if !ok {
		t.Fatal("pricing override was dropped by merge")
	}
	if got.InputPerMillion != 0 || got.OutputPerMillion != 0 {
		t.Fatalf("pricing override = %+v, want zero", got)
	}
	if !base.Providers.OpenAICompatible.Enabled {
		t.Fatal("an explicit OpenAI-compatible pricing map should enable the provider")
	}
	override.Providers.OpenAICompatible.Pricing["deepseek-v4.1-flash"] = ModelPricingOverride{InputPerMillion: 9}
	if base.Providers.OpenAICompatible.Pricing["deepseek-v4.1-flash"].InputPerMillion != 0 {
		t.Fatal("merged pricing aliases the override")
	}
}

func TestMergeConfigsOpenAICompatibleStreamTimeouts(t *testing.T) {
	for _, tt := range []struct {
		name          string
		rawProvider   map[string]any
		overrideIdle  time.Duration
		overrideFirst time.Duration
		wantIdle      time.Duration
		wantFirst     time.Duration
	}{
		{
			name: "both timeouts",
			rawProvider: map[string]any{
				"stream_idle_timeout":          "45s",
				"stream_first_content_timeout": "60s",
			},
			overrideIdle:  45 * time.Second,
			overrideFirst: time.Minute,
			wantIdle:      45 * time.Second,
			wantFirst:     time.Minute,
		},
		{
			name: "idle timeout only",
			rawProvider: map[string]any{
				"stream_idle_timeout": "45s",
			},
			overrideIdle: 45 * time.Second,
			wantIdle:     45 * time.Second,
			wantFirst:    17 * time.Second,
		},
		{
			name: "first content timeout only",
			rawProvider: map[string]any{
				"stream_first_content_timeout": "60s",
			},
			overrideFirst: time.Minute,
			wantIdle:      11 * time.Second,
			wantFirst:     time.Minute,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			base := DefaultConfig()
			base.Providers.OpenAICompatible.BaseURL = "https://existing.example/v1"
			base.Providers.OpenAICompatible.Models = []string{"existing-model"}
			base.Providers.OpenAICompatible.StreamIdleTimeout = 11 * time.Second
			base.Providers.OpenAICompatible.StreamFirstContentTimeout = 17 * time.Second

			override := &Config{Providers: ProviderConfig{OpenAICompatible: OpenAICompatibleConfig{
				Models:                    []string{"unmentioned-model"},
				StreamIdleTimeout:         tt.overrideIdle,
				StreamFirstContentTimeout: tt.overrideFirst,
			}}}
			raw := map[string]any{
				"providers": map[string]any{
					"openai_compatible": tt.rawProvider,
				},
			}

			mergeConfigs(base, override, raw, false)

			if got := base.Providers.OpenAICompatible.StreamIdleTimeout; got != tt.wantIdle {
				t.Fatalf("stream idle timeout = %s, want %s", got, tt.wantIdle)
			}
			if got := base.Providers.OpenAICompatible.StreamFirstContentTimeout; got != tt.wantFirst {
				t.Fatalf("stream first content timeout = %s, want %s", got, tt.wantFirst)
			}
			if base.Providers.OpenAICompatible.Enabled {
				t.Fatal("timeout-only override should preserve the existing implicit-enable behavior")
			}
			if got := base.Providers.OpenAICompatible.BaseURL; got != "https://existing.example/v1" {
				t.Fatalf("base URL = %q, want existing value", got)
			}
			if got := base.Providers.OpenAICompatible.Models; len(got) != 1 || got[0] != "existing-model" {
				t.Fatalf("models = %v, want existing model", got)
			}
		})
	}
}

func TestMergeConfigsOpenAICompatibleFirstContentReasoningChunkLimit(t *testing.T) {
	base := DefaultConfig()
	base.Providers.OpenAICompatible.StreamFirstContentMaxReasoningChunks = 128
	override := &Config{Providers: ProviderConfig{OpenAICompatible: OpenAICompatibleConfig{
		StreamFirstContentMaxReasoningChunks: 256,
	}}}
	raw := map[string]any{
		"providers": map[string]any{
			"openai_compatible": map[string]any{
				"stream_first_content_max_reasoning_chunks": 256,
			},
		},
	}

	mergeConfigs(base, override, raw, false)

	if got := base.Providers.OpenAICompatible.StreamFirstContentMaxReasoningChunks; got != 256 {
		t.Fatalf("stream first content reasoning chunk limit = %d, want 256", got)
	}
	if base.Providers.OpenAICompatible.Enabled {
		t.Fatal("reasoning chunk limit-only override should preserve the existing implicit-enable behavior")
	}
}

func TestMergeConfigsOpenAICompatibleSamplingDefaults(t *testing.T) {
	temp := 0.2
	rep := 1.05
	base := DefaultConfig()
	override := &Config{Providers: ProviderConfig{OpenAICompatible: OpenAICompatibleConfig{
		SamplingDefaults: map[string]ModelSamplingDefaults{
			"qwen4-35b-a3b": {Temperature: &temp, RepetitionPenalty: &rep},
		},
	}}}
	raw := map[string]any{
		"providers": map[string]any{
			"openai_compatible": map[string]any{
				"sampling_defaults": map[string]any{
					"qwen4-35b-a3b": map[string]any{"temperature": 0.2, "repetition_penalty": 1.05},
				},
			},
		},
	}

	mergeConfigs(base, override, raw, false)

	if !base.Providers.OpenAICompatible.Enabled {
		t.Fatal("sampling_defaults should implicitly enable openai_compatible provider")
	}
	got, ok := base.Providers.OpenAICompatible.SamplingDefaults["qwen4-35b-a3b"]
	if !ok || got.Temperature == nil || *got.Temperature != 0.2 || got.RepetitionPenalty == nil || *got.RepetitionPenalty != 1.05 {
		t.Fatalf("unexpected merged sampling_defaults: %+v", got)
	}
	// Mutating override pointers must not mutate merged config.
	temp = 1.9
	rep = 2.0
	if *got.Temperature != 0.2 || *got.RepetitionPenalty != 1.05 {
		t.Fatalf("sampling_defaults pointers were aliased: temp=%v rep=%v", *got.Temperature, *got.RepetitionPenalty)
	}
}
