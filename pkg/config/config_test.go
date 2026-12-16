package config_test

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"m31labs.dev/buckley/pkg/config"
)

func TestDefaultConfig(t *testing.T) {
	cfg := config.DefaultConfig()

	if cfg.Models.Planning == "" || cfg.Models.Execution == "" || cfg.Models.Review == "" {
		t.Fatalf("default models should be populated: %+v", cfg.Models)
	}
	if cfg.Models.Execution != "z-ai/glm-5.4" {
		t.Fatalf("expected default execution/chat model to be z-ai/glm-5.4, got %s", cfg.Models.Execution)
	}
	if cfg.Models.Review != "z-ai/glm-5.4" {
		t.Fatalf("expected default review model to be z-ai/glm-5.4, got %s", cfg.Models.Review)
	}
	if cfg.Providers.ModelRouting["deepseek/"] != "openrouter" {
		t.Fatalf("expected DeepSeek models to route through OpenRouter, got %q", cfg.Providers.ModelRouting["deepseek/"])
	}
	if cfg.Buckbot.Model != "deepseek/deepseek-v4-pro-0813" ||
		cfg.Buckbot.CriticModel != "qwen/qwen4-max" ||
		cfg.Buckbot.Reasoning != "auto" ||
		cfg.Buckbot.PerReviewBudgetUSD != 0 ||
		cfg.Buckbot.MonthlyBudgetUSD != 0 ||
		cfg.Buckbot.MaxReviewIterations != 0 ||
		cfg.Buckbot.MaxToolCalls != 0 ||
		cfg.Buckbot.MaxValidationAttempts != 2 ||
		cfg.Buckbot.MaxDiffBytes != 240_000 ||
		cfg.Buckbot.MaxSupportingContextTokens != 12_000 {
		t.Fatalf("unexpected Buckbot efficiency defaults: %+v", cfg.Buckbot)
	}
	wantCurated := []string{"z-ai/glm-5.4", "moonshotai/kimi-k3.1-pro", "qwen/qwen4-max"}
	if len(cfg.Models.Curated) != len(wantCurated) {
		t.Fatalf("expected curated defaults %v, got %v", wantCurated, cfg.Models.Curated)
	}
	for i, want := range wantCurated {
		if cfg.Models.Curated[i] != want {
			t.Fatalf("expected curated[%d] to be %s, got %s", i, want, cfg.Models.Curated[i])
		}
	}
	wantFallback := []string{"moonshotai/kimi-k3.1-pro", "qwen/qwen4-max", "qwen/qwen3.8-flash"}
	gotFallback := cfg.Models.FallbackChains["z-ai/glm-5.4"]
	if len(gotFallback) != len(wantFallback) {
		t.Fatalf("expected GLM fallback chain %v, got %v", wantFallback, gotFallback)
	}
	for i, want := range wantFallback {
		if gotFallback[i] != want {
			t.Fatalf("expected GLM fallback[%d] to be %s, got %s", i, want, gotFallback[i])
		}
	}
	if cfg.Models.Utility.Commit != "qwen/qwen3.8-flash" {
		t.Fatalf("expected default commit model to be qwen/qwen3.8-flash, got %s", cfg.Models.Utility.Commit)
	}
	if cfg.Personality.QuirkProbability <= 0 || cfg.Personality.QuirkProbability >= 1 {
		t.Fatalf("unexpected quirk probability: %f", cfg.Personality.QuirkProbability)
	}
	if cfg.Memory.AutoCompactThreshold <= 0 || cfg.Memory.AutoCompactThreshold > 1 {
		t.Fatalf("unexpected compaction threshold: %f", cfg.Memory.AutoCompactThreshold)
	}
}

func TestSplitReasoningSuffixSupportsQwenReviewModel(t *testing.T) {
	modelID, effort := config.SplitReasoningSuffix("qwen/qwen3.7-plus-medium")
	if modelID != "qwen/qwen3.7-plus" || effort != "medium" {
		t.Fatalf("SplitReasoningSuffix() = %q, %q", modelID, effort)
	}
}

func TestLoadRLMConfiguredTiers(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	path := filepath.Join(t.TempDir(), "config.yaml")
	data := []byte(`
rlm:
  tiers:
    light:
      model: public/light
      provider: openrouter
      models:
        - public/light
        - public/fallback
      max_cost_per_million: 1.5
      min_context_window: 12000
      prefer:
        - cost
        - quality
      requires:
        - extended_thinking
`)
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatalf("write config: %v", err)
	}

	cfg, err := config.LoadFromPath(path)
	if err != nil {
		t.Fatalf("LoadFromPath returned error: %v", err)
	}
	tier := cfg.RLM.Tiers["light"]
	if tier.Model != "public/light" || tier.Provider != "openrouter" || tier.MaxCostPerMillion != 1.5 || tier.MinContextWindow != 12000 {
		t.Fatalf("loaded light tier scalars = %+v", tier)
	}
	if !reflect.DeepEqual(tier.Models, []string{"public/light", "public/fallback"}) ||
		!reflect.DeepEqual(tier.Prefer, []string{"cost", "quality"}) ||
		!reflect.DeepEqual(tier.Requires, []string{"extended_thinking"}) {
		t.Fatalf("loaded light tier slices = %+v", tier)
	}
}

func TestLoadHierarchy(t *testing.T) {
	home := t.TempDir()
	project := t.TempDir()

	t.Setenv("HOME", home)

	userCfgDir := filepath.Join(home, ".buckley")
	if err := os.MkdirAll(userCfgDir, 0o755); err != nil {
		t.Fatalf("mkdir user config: %v", err)
	}
	userCfg := `
models:
  planning: user/planning
  execution: user/execution
`
	if err := os.WriteFile(filepath.Join(userCfgDir, "config.yaml"), []byte(userCfg), 0o644); err != nil {
		t.Fatalf("write user config: %v", err)
	}

	projectCfgDir := filepath.Join(project, ".buckley")
	if err := os.MkdirAll(projectCfgDir, 0o755); err != nil {
		t.Fatalf("mkdir project config: %v", err)
	}
	projectCfg := `
models:
  planning: project/planning
personality:
  quirk_probability: 0.2
`
	if err := os.WriteFile(filepath.Join(projectCfgDir, "config.yaml"), []byte(projectCfg), 0o644); err != nil {
		t.Fatalf("write project config: %v", err)
	}

	t.Chdir(project)

	t.Setenv("BUCKLEY_MODEL_REVIEW", "env/review")

	cfg, err := config.Load()
	if err != nil {
		t.Fatalf("config.Load returned error: %v", err)
	}

	if cfg.Models.Planning != "project/planning" {
		t.Fatalf("expected project planning override, got %s", cfg.Models.Planning)
	}
	if cfg.Models.Execution != "user/execution" {
		t.Fatalf("expected user execution override, got %s", cfg.Models.Execution)
	}
	if cfg.Models.Review != "env/review" {
		t.Fatalf("expected env review override, got %s", cfg.Models.Review)
	}
	if cfg.Personality.QuirkProbability != 0.2 {
		t.Fatalf("expected project quirk probability, got %f", cfg.Personality.QuirkProbability)
	}
}

func TestInvalidTrustLevelFailsValidation(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)

	project := t.TempDir()
	t.Chdir(project)

	t.Setenv("BUCKLEY_TRUST_LEVEL", "chaotic")

	if _, err := config.Load(); err == nil {
		t.Fatalf("expected config.Load to fail for invalid trust level")
	}
}

func TestInvalidExecutionModeFailsValidation(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Execution.Mode = "bad-mode"
	if err := cfg.Validate(); err == nil {
		t.Fatalf("expected validation to fail for invalid execution mode")
	}

	cfg = config.DefaultConfig()
	cfg.Oneshot.Mode = "bad-mode"
	if err := cfg.Validate(); err == nil {
		t.Fatalf("expected validation to fail for invalid oneshot mode")
	}

	cfg = config.DefaultConfig()
	cfg.Oneshot.Mode = config.ExecutionModeRLM
	if err := cfg.Validate(); err == nil {
		t.Fatalf("expected validation to reject RLM as a oneshot mode")
	}
}

func TestLegacyRLMExecutionModeRemainsAccepted(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Execution.Mode = config.ExecutionModeRLM

	if err := cfg.Validate(); err != nil {
		t.Fatalf("Validate() rejected legacy rlm execution mode: %v", err)
	}
	if got := cfg.ExecutionMode(); got != config.ExecutionModeRLM {
		t.Fatalf("ExecutionMode() = %q, want legacy rlm literal", got)
	}
}

func TestDefaultToolPoolModeIsFull(t *testing.T) {
	cfg := config.DefaultConfig()
	if cfg.Tools.DefaultPoolMode != "full" {
		t.Fatalf("expected default tools.default_pool_mode to be full, got %q", cfg.Tools.DefaultPoolMode)
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("expected default config to validate, got %v", err)
	}
}

func TestInvalidToolPoolModeFailsValidation(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Tools.DefaultPoolMode = "bogus"
	if err := cfg.Validate(); err == nil {
		t.Fatalf("expected validation to fail for invalid tools.default_pool_mode")
	}

	for _, mode := range []string{"full", "standard", "read_only", "simple"} {
		cfg = config.DefaultConfig()
		cfg.Tools.DefaultPoolMode = mode
		if err := cfg.Validate(); err != nil {
			t.Fatalf("expected tools.default_pool_mode=%s to validate, got %v", mode, err)
		}
	}
}

func TestEnvOverrideBatchEnabled(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Batch.Enabled = true

	t.Setenv("BUCKLEY_BATCH_ENABLED", "0")
	config.ApplyEnvOverridesForTest(cfg)
	if cfg.Batch.Enabled {
		t.Fatalf("expected BUCKLEY_BATCH_ENABLED=0 to disable batch execution")
	}

	t.Setenv("BUCKLEY_BATCH_ENABLED", "1")
	config.ApplyEnvOverridesForTest(cfg)
	if !cfg.Batch.Enabled {
		t.Fatalf("expected BUCKLEY_BATCH_ENABLED=1 to enable batch execution")
	}
}

func TestIPCRemoteBindRequiresAuthentication(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.IPC.Enabled = true
	cfg.IPC.Bind = "0.0.0.0:4488"
	cfg.IPC.RequireToken = false
	cfg.IPC.BasicAuthEnabled = false
	if err := cfg.Validate(); err == nil {
		t.Fatalf("expected validation error for remote ipc without auth")
	}

	cfg.IPC.RequireToken = true
	if err := cfg.Validate(); err != nil {
		t.Fatalf("expected remote ipc with require_token to validate, got %v", err)
	}

	cfg = config.DefaultConfig()
	cfg.IPC.Enabled = true
	cfg.IPC.Bind = "0.0.0.0:4488"
	cfg.IPC.BasicAuthEnabled = true
	cfg.IPC.BasicAuthUsername = "user"
	cfg.IPC.BasicAuthPassword = "pass"
	if err := cfg.Validate(); err != nil {
		t.Fatalf("expected remote ipc with basic auth to validate, got %v", err)
	}

	cfg = config.DefaultConfig()
	cfg.IPC.Enabled = true
	cfg.IPC.Bind = "127.0.0.1:4488"
	cfg.IPC.RequireToken = false
	if err := cfg.Validate(); err != nil {
		t.Fatalf("expected loopback ipc without auth to validate, got %v", err)
	}
}

func TestWorktreesRootPathAllowsHomeExpansionWhenContainersEnabled(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)

	cfg := config.DefaultConfig()
	cfg.Worktrees.UseContainers = true
	cfg.Worktrees.RootPath = "~/.buckley/worktrees"
	if err := cfg.Validate(); err != nil {
		t.Fatalf("expected ~ expansion to validate, got %v", err)
	}
}

func TestLoadAlignsModelsToOpenAIWhenOpenRouterDisabled(t *testing.T) {
	home := t.TempDir()
	project := t.TempDir()

	t.Setenv("HOME", home)

	t.Chdir(project)

	t.Setenv("OPENROUTER_API_KEY", "")
	t.Setenv("OPENAI_API_KEY", "test-openai")
	t.Setenv("ANTHROPIC_API_KEY", "")
	t.Setenv("GOOGLE_API_KEY", "")
	t.Setenv("GEMINI_API_KEY", "")

	cfg, err := config.Load()
	if err != nil {
		t.Fatalf("config.Load returned error: %v", err)
	}

	if cfg.Models.Planning != "openai/gpt-6.2-astra" {
		t.Fatalf("expected planning model to fall back to openai/gpt-6.2-astra, got %s", cfg.Models.Planning)
	}
	if cfg.Models.Execution != "openai/gpt-6.2-sol" {
		t.Fatalf("expected execution model to fall back to openai/gpt-6.2-sol, got %s", cfg.Models.Execution)
	}
	if cfg.Models.Review != "openai/gpt-6.2-astra" {
		t.Fatalf("expected review model to fall back to openai/gpt-6.2-astra, got %s", cfg.Models.Review)
	}
	if cfg.Models.Utility.Commit != "openai/gpt-6-luna" {
		t.Fatalf("expected commit utility model to fall back to openai/gpt-6-luna, got %s", cfg.Models.Utility.Commit)
	}
	if cfg.Models.Reasoning != "xhigh" {
		t.Fatalf("expected openai reasoning to default to xhigh, got %s", cfg.Models.Reasoning)
	}
	if cfg.Models.DefaultProvider != "openai" {
		t.Fatalf("expected default provider to switch to openai, got %s", cfg.Models.DefaultProvider)
	}
}

func TestLoadPrefersOpenRouterWhenAvailable(t *testing.T) {
	home := t.TempDir()
	project := t.TempDir()

	t.Setenv("HOME", home)

	t.Chdir(project)

	t.Setenv("OPENROUTER_API_KEY", "test-openrouter")
	t.Setenv("OPENAI_API_KEY", "test-openai")
	t.Setenv("ANTHROPIC_API_KEY", "")
	t.Setenv("GOOGLE_API_KEY", "")
	t.Setenv("GEMINI_API_KEY", "")

	cfg, err := config.Load()
	if err != nil {
		t.Fatalf("config.Load returned error: %v", err)
	}

	defaultModel := config.DefaultConfig().Models.Planning
	if cfg.Models.Planning != defaultModel {
		t.Fatalf("expected planning model to remain %s, got %s", defaultModel, cfg.Models.Planning)
	}
	if cfg.Models.DefaultProvider != "openrouter" {
		t.Fatalf("expected default provider to remain openrouter, got %s", cfg.Models.DefaultProvider)
	}
}

func TestLoadReadsConfigEnvForOpenRouterKey(t *testing.T) {
	home := t.TempDir()
	project := t.TempDir()

	t.Setenv("HOME", home)
	t.Setenv("OPENROUTER_API_KEY", "")

	configDir := filepath.Join(home, ".buckley")
	if err := os.MkdirAll(configDir, 0o755); err != nil {
		t.Fatalf("mkdir config dir: %v", err)
	}
	configEnv := "export OPENROUTER_API_KEY=\"env-file-key\"\n"
	if err := os.WriteFile(filepath.Join(configDir, "config.env"), []byte(configEnv), 0o600); err != nil {
		t.Fatalf("write config.env: %v", err)
	}

	t.Chdir(project)

	cfg, err := config.Load()
	if err != nil {
		t.Fatalf("config.Load returned error: %v", err)
	}

	if cfg.Providers.OpenRouter.APIKey != "env-file-key" {
		t.Fatalf("expected openrouter key from config.env, got %q", cfg.Providers.OpenRouter.APIKey)
	}
}

func TestLoad_OpenAICredentialPrecedence(t *testing.T) {
	for _, tt := range []struct{ name, yaml, env, want string }{
		{"config.env", "", "", "file-key"},
		{"yaml", "yaml-key", "", "yaml-key"},
		{"process", "yaml-key", "process-key", "process-key"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			t.Setenv("OPENAI_API_KEY", tt.env)
			t.Setenv("OPENROUTER_API_KEY", "router-key")
			t.Chdir(t.TempDir())
			dir := filepath.Join(home, ".buckley")
			if err := os.MkdirAll(dir, 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "config.env"), []byte("export OPENAI_API_KEY='file-key'\n"), 0600); err != nil {
				t.Fatal(err)
			}
			if tt.yaml != "" {
				yaml := "providers:\n  openai:\n    enabled: true\n    api_key: " + tt.yaml + "\n"
				if err := os.WriteFile(filepath.Join(dir, "config.yaml"), []byte(yaml), 0600); err != nil {
					t.Fatal(err)
				}
			}
			cfg, err := config.Load()
			if err != nil {
				t.Fatal(err)
			}
			if !cfg.Providers.OpenAI.Enabled || cfg.Providers.OpenAI.APIKey != tt.want || os.Getenv("OPENAI_API_KEY") != tt.env {
				t.Fatal("incorrect OpenAI credential precedence or environment mutation")
			}
		})
	}
}

func TestEnvOverridesEnableProviders(t *testing.T) {
	t.Setenv("OPENAI_API_KEY", "openai-key")
	t.Setenv("ANTHROPIC_API_KEY", "anthropic-key")
	t.Setenv("GOOGLE_API_KEY", "google-key")

	cfg := config.DefaultConfig()
	config.ApplyEnvOverridesForTest(cfg) // helper to expose env override path

	if !cfg.Providers.OpenAI.Enabled || cfg.Providers.OpenAI.APIKey != "openai-key" {
		t.Fatalf("openai env not applied: %+v", cfg.Providers.OpenAI)
	}
	if !cfg.Providers.Anthropic.Enabled || cfg.Providers.Anthropic.APIKey != "anthropic-key" {
		t.Fatalf("anthropic env not applied: %+v", cfg.Providers.Anthropic)
	}
	if !cfg.Providers.Google.Enabled || cfg.Providers.Google.APIKey != "google-key" {
		t.Fatalf("google env not applied: %+v", cfg.Providers.Google)
	}
}

func TestEnvOverridesConfigureCodexProvider(t *testing.T) {
	t.Setenv("OPENROUTER_API_KEY", "")
	t.Setenv("OPENAI_API_KEY", "")
	t.Setenv("ANTHROPIC_API_KEY", "")
	t.Setenv("GOOGLE_API_KEY", "")
	t.Setenv("GEMINI_API_KEY", "")
	t.Setenv("BUCKLEY_CODEX_ENABLED", "1")
	t.Setenv("BUCKLEY_CODEX_MODEL", "gpt-5.4-mini")
	t.Setenv("BUCKLEY_CODEX_COMMAND", "/opt/bin/codex")

	cfg := config.DefaultConfig()
	config.ApplyEnvOverridesForTest(cfg)

	if !cfg.Providers.Codex.Enabled {
		t.Fatalf("codex provider should be enabled: %+v", cfg.Providers.Codex)
	}
	if cfg.Providers.Codex.Command != "/opt/bin/codex" {
		t.Fatalf("codex command=%q want /opt/bin/codex", cfg.Providers.Codex.Command)
	}
	if len(cfg.Providers.Codex.Models) != 1 || cfg.Providers.Codex.Models[0] != "codex/gpt-5.4-mini" {
		t.Fatalf("codex models=%v want codex/gpt-5.4-mini", cfg.Providers.Codex.Models)
	}
	if cfg.Models.DefaultProvider != "codex" {
		t.Fatalf("default provider=%q want codex", cfg.Models.DefaultProvider)
	}
	if cfg.Models.Execution != "codex/gpt-5.4-mini" {
		t.Fatalf("execution model=%q want codex/gpt-5.4-mini", cfg.Models.Execution)
	}
	if cfg.Models.Reasoning != "xhigh" {
		t.Fatalf("reasoning=%q want xhigh", cfg.Models.Reasoning)
	}
}

func TestEnvOverridesSplitLegacyReasoningModelSuffix(t *testing.T) {
	t.Setenv("OPENROUTER_API_KEY", "")
	t.Setenv("OPENAI_API_KEY", "")
	t.Setenv("ANTHROPIC_API_KEY", "")
	t.Setenv("GOOGLE_API_KEY", "")
	t.Setenv("GEMINI_API_KEY", "")
	t.Setenv("BUCKLEY_CODEX_ENABLED", "1")
	t.Setenv("BUCKLEY_CODEX_MODEL", "gpt-5.4-mini-xhigh")

	cfg := config.DefaultConfig()
	config.ApplyEnvOverridesForTest(cfg)

	if len(cfg.Providers.Codex.Models) != 1 || cfg.Providers.Codex.Models[0] != "codex/gpt-5.4-mini" {
		t.Fatalf("codex models=%v want codex/gpt-5.4-mini", cfg.Providers.Codex.Models)
	}
	if cfg.Models.Reasoning != "xhigh" {
		t.Fatalf("reasoning=%q want xhigh", cfg.Models.Reasoning)
	}
}

func TestLoadEnablesCodexFromDefaultProviderConfig(t *testing.T) {
	home := t.TempDir()
	project := t.TempDir()

	t.Setenv("HOME", home)
	t.Setenv("OPENROUTER_API_KEY", "test-openrouter")
	t.Setenv("OPENAI_API_KEY", "")
	t.Setenv("ANTHROPIC_API_KEY", "")
	t.Setenv("GOOGLE_API_KEY", "")
	t.Setenv("GEMINI_API_KEY", "")

	projectCfgDir := filepath.Join(project, ".buckley")
	if err := os.MkdirAll(projectCfgDir, 0o755); err != nil {
		t.Fatalf("mkdir project config: %v", err)
	}
	projectCfg := `
models:
  default_provider: codex
`
	if err := os.WriteFile(filepath.Join(projectCfgDir, "config.yaml"), []byte(projectCfg), 0o644); err != nil {
		t.Fatalf("write project config: %v", err)
	}

	t.Chdir(project)

	cfg, err := config.Load()
	if err != nil {
		t.Fatalf("config.Load returned error: %v", err)
	}

	if !cfg.Providers.Codex.Enabled {
		t.Fatalf("codex provider should be enabled from models.default_provider")
	}
	if cfg.Models.DefaultProvider != "codex" {
		t.Fatalf("default provider=%q want codex", cfg.Models.DefaultProvider)
	}
	if cfg.Models.Planning != "codex/gpt-6.2-astra" {
		t.Fatalf("planning model=%q want codex/gpt-6.2-astra", cfg.Models.Planning)
	}
	if cfg.Models.Execution != "codex/gpt-6.2-sol" {
		t.Fatalf("execution model=%q want codex/gpt-6.2-sol", cfg.Models.Execution)
	}
	if cfg.Models.Review != "codex/gpt-6.2-astra" {
		t.Fatalf("review model=%q want codex/gpt-6.2-astra", cfg.Models.Review)
	}
}

func TestLoadEnablesCodexFromExecutionModelConfig(t *testing.T) {
	home := t.TempDir()
	project := t.TempDir()

	t.Setenv("HOME", home)
	t.Setenv("OPENROUTER_API_KEY", "")
	t.Setenv("OPENAI_API_KEY", "")
	t.Setenv("ANTHROPIC_API_KEY", "")
	t.Setenv("GOOGLE_API_KEY", "")
	t.Setenv("GEMINI_API_KEY", "")

	projectCfgDir := filepath.Join(project, ".buckley")
	if err := os.MkdirAll(projectCfgDir, 0o755); err != nil {
		t.Fatalf("mkdir project config: %v", err)
	}
	projectCfg := `
models:
  execution: codex/gpt-5.4-mini
`
	if err := os.WriteFile(filepath.Join(projectCfgDir, "config.yaml"), []byte(projectCfg), 0o644); err != nil {
		t.Fatalf("write project config: %v", err)
	}

	t.Chdir(project)

	cfg, err := config.Load()
	if err != nil {
		t.Fatalf("config.Load returned error: %v", err)
	}

	if !cfg.Providers.Codex.Enabled {
		t.Fatalf("codex provider should be enabled from models.execution")
	}
	if cfg.Models.DefaultProvider != "codex" {
		t.Fatalf("default provider=%q want codex", cfg.Models.DefaultProvider)
	}
	if cfg.Models.Execution != "codex/gpt-5.4-mini" {
		t.Fatalf("execution model=%q want codex/gpt-5.4-mini", cfg.Models.Execution)
	}
	if cfg.Models.Planning != "codex/gpt-6.2-astra" || cfg.Models.Review != "codex/gpt-6.2-astra" {
		t.Fatalf("planning/review should fall back to codex/gpt-6.2-astra, got %q/%q", cfg.Models.Planning, cfg.Models.Review)
	}
	if cfg.Models.Reasoning != "xhigh" {
		t.Fatalf("reasoning=%q want xhigh", cfg.Models.Reasoning)
	}
}

func TestReadyProvidersOrdering(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Providers.OpenRouter.Enabled = false
	cfg.Providers.OpenRouter.APIKey = ""
	cfg.Providers.OpenAI.Enabled = true
	cfg.Providers.OpenAI.APIKey = "k1"
	cfg.Providers.Anthropic.Enabled = true
	cfg.Providers.Anthropic.APIKey = "k2"
	cfg.Providers.Codex.Enabled = true
	cfg.Providers.Agy.Enabled = true

	providers := cfg.Providers.ReadyProviders()
	if len(providers) != 4 || providers[0] != "openai" || providers[1] != "anthropic" || providers[2] != "codex" || providers[3] != "agy" {
		t.Fatalf("unexpected ready providers: %v", providers)
	}
	if !cfg.Providers.HasReadyProvider() {
		t.Fatalf("expected HasReadyProvider to be true")
	}
}

func TestEnvOverridesConfigureAgyProvider(t *testing.T) {
	t.Setenv("OPENROUTER_API_KEY", "")
	t.Setenv("OPENAI_API_KEY", "")
	t.Setenv("ANTHROPIC_API_KEY", "")
	t.Setenv("GOOGLE_API_KEY", "")
	t.Setenv("GEMINI_API_KEY", "")
	t.Setenv("BUCKLEY_AGY_ENABLED", "1")
	t.Setenv("BUCKLEY_AGY_MODEL", "gemini-4-neon-xhigh")
	t.Setenv("BUCKLEY_AGY_COMMAND", "/opt/bin/agy")
	t.Setenv("BUCKLEY_AGY_MODE", "accept-edits")
	t.Setenv("BUCKLEY_AGY_SANDBOX", "true")

	cfg := config.DefaultConfig()
	config.ApplyEnvOverridesForTest(cfg)

	if !cfg.Providers.Agy.Enabled {
		t.Fatalf("agy provider should be enabled: %+v", cfg.Providers.Agy)
	}
	if cfg.Providers.Agy.Command != "/opt/bin/agy" {
		t.Fatalf("agy command=%q want /opt/bin/agy", cfg.Providers.Agy.Command)
	}
	if cfg.Providers.Agy.Mode != "accept-edits" {
		t.Fatalf("agy mode=%q want accept-edits", cfg.Providers.Agy.Mode)
	}
	if !cfg.Providers.Agy.Sandbox {
		t.Fatalf("agy sandbox should be true")
	}
	if len(cfg.Providers.Agy.Models) != 1 || cfg.Providers.Agy.Models[0] != "agy/gemini-4-neon-xhigh" {
		t.Fatalf("agy models=%v want agy/gemini-4-neon-xhigh", cfg.Providers.Agy.Models)
	}
	if cfg.Models.DefaultProvider != "agy" {
		t.Fatalf("default provider=%q want agy", cfg.Models.DefaultProvider)
	}
	if cfg.Models.Execution != "agy/gemini-4-neon-xhigh" || cfg.Models.Planning != "agy/gemini-4-neon-xhigh" || cfg.Models.Review != "agy/gemini-4-neon-xhigh" {
		t.Fatalf("models=%q/%q/%q want agy/gemini-4-neon-xhigh", cfg.Models.Planning, cfg.Models.Execution, cfg.Models.Review)
	}
	if cfg.Models.Reasoning != "high" {
		t.Fatalf("reasoning=%q want high", cfg.Models.Reasoning)
	}
}

func TestLoadEnablesAgyFromDefaultProviderConfig(t *testing.T) {
	home := t.TempDir()
	project := t.TempDir()

	t.Setenv("HOME", home)
	t.Setenv("OPENROUTER_API_KEY", "test-openrouter")
	t.Setenv("OPENAI_API_KEY", "")
	t.Setenv("ANTHROPIC_API_KEY", "")
	t.Setenv("GOOGLE_API_KEY", "")
	t.Setenv("GEMINI_API_KEY", "")

	projectCfgDir := filepath.Join(project, ".buckley")
	if err := os.MkdirAll(projectCfgDir, 0o755); err != nil {
		t.Fatalf("mkdir project config: %v", err)
	}
	projectCfg := `
models:
  default_provider: agy
`
	if err := os.WriteFile(filepath.Join(projectCfgDir, "config.yaml"), []byte(projectCfg), 0o644); err != nil {
		t.Fatalf("write project config: %v", err)
	}

	t.Chdir(project)

	cfg, err := config.Load()
	if err != nil {
		t.Fatalf("config.Load returned error: %v", err)
	}

	if !cfg.Providers.Agy.Enabled {
		t.Fatalf("agy provider should be enabled from models.default_provider")
	}
	if cfg.Models.DefaultProvider != "agy" {
		t.Fatalf("default provider=%q want agy", cfg.Models.DefaultProvider)
	}
	if cfg.Models.Planning != "agy/gemini-4-neon-high" || cfg.Models.Execution != "agy/gemini-4-neon-high" || cfg.Models.Review != "agy/gemini-4-neon-high" {
		t.Fatalf("agy defaults=%q/%q/%q want agy/gemini-4-neon-high", cfg.Models.Planning, cfg.Models.Execution, cfg.Models.Review)
	}
	if cfg.Models.Reasoning != "high" {
		t.Fatalf("reasoning=%q want high", cfg.Models.Reasoning)
	}
	if cfg.Providers.ModelRouting["agy/"] != "agy" {
		t.Fatalf("model routing for agy/ = %q want agy", cfg.Providers.ModelRouting["agy/"])
	}
}

func TestLoadEnablesAgyFromExecutionModelConfig(t *testing.T) {
	home := t.TempDir()
	project := t.TempDir()

	t.Setenv("HOME", home)
	t.Setenv("OPENROUTER_API_KEY", "")
	t.Setenv("OPENAI_API_KEY", "")
	t.Setenv("ANTHROPIC_API_KEY", "")
	t.Setenv("GOOGLE_API_KEY", "")
	t.Setenv("GEMINI_API_KEY", "")

	projectCfgDir := filepath.Join(project, ".buckley")
	if err := os.MkdirAll(projectCfgDir, 0o755); err != nil {
		t.Fatalf("mkdir project config: %v", err)
	}
	projectCfg := `
models:
  execution: agy/claude-opus-5-5-high
`
	if err := os.WriteFile(filepath.Join(projectCfgDir, "config.yaml"), []byte(projectCfg), 0o644); err != nil {
		t.Fatalf("write project config: %v", err)
	}

	t.Chdir(project)

	cfg, err := config.Load()
	if err != nil {
		t.Fatalf("config.Load returned error: %v", err)
	}

	if !cfg.Providers.Agy.Enabled {
		t.Fatalf("agy provider should be enabled from models.execution")
	}
	if cfg.Models.DefaultProvider != "agy" {
		t.Fatalf("default provider=%q want agy", cfg.Models.DefaultProvider)
	}
	if cfg.Models.Execution != "agy/claude-opus-5-5-high" {
		t.Fatalf("execution model=%q want agy/claude-opus-5-5-high", cfg.Models.Execution)
	}
	if cfg.Models.Planning != "agy/gemini-4-neon-high" || cfg.Models.Review != "agy/gemini-4-neon-high" {
		t.Fatalf("planning/review=%q/%q want agy/gemini-4-neon-high", cfg.Models.Planning, cfg.Models.Review)
	}
	if cfg.Models.Reasoning != "high" {
		t.Fatalf("reasoning=%q want high", cfg.Models.Reasoning)
	}
}

func TestLoadEnablesAgyFromBuckbotConfig(t *testing.T) {
	cases := []struct {
		name             string
		projectCfg       string
		wantAgyEnabled   bool
		wantCodexEnabled bool
		wantAgyRouting   bool
	}{
		{
			name: "buckbot model enables agy",
			projectCfg: `
buckbot:
  model: agy/gemini-4-neon-high
`,
			wantAgyEnabled: true,
			wantAgyRouting: true,
		},
		{
			name: "buckbot critic model enables agy",
			projectCfg: `
buckbot:
  critic_model: agy/claude-opus-5-5-high
`,
			wantAgyEnabled: true,
		},
		{
			name: "buckbot model enables codex",
			projectCfg: `
buckbot:
  model: codex/gpt-5.6-sol
`,
			wantCodexEnabled: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			project := t.TempDir()

			t.Setenv("HOME", home)
			t.Setenv("OPENROUTER_API_KEY", "")
			t.Setenv("OPENAI_API_KEY", "")
			t.Setenv("ANTHROPIC_API_KEY", "")
			t.Setenv("GOOGLE_API_KEY", "")
			t.Setenv("GEMINI_API_KEY", "")

			projectCfgDir := filepath.Join(project, ".buckley")
			if err := os.MkdirAll(projectCfgDir, 0o755); err != nil {
				t.Fatalf("mkdir project config: %v", err)
			}
			if err := os.WriteFile(filepath.Join(projectCfgDir, "config.yaml"), []byte(tc.projectCfg), 0o644); err != nil {
				t.Fatalf("write project config: %v", err)
			}

			t.Chdir(project)

			cfg, err := config.Load()
			if err != nil {
				t.Fatalf("config.Load returned error: %v", err)
			}

			if tc.wantAgyEnabled && !cfg.Providers.Agy.Enabled {
				t.Fatalf("agy provider should be enabled from buckbot config")
			}
			if tc.wantCodexEnabled && !cfg.Providers.Codex.Enabled {
				t.Fatalf("codex provider should be enabled from buckbot config")
			}
			if tc.wantAgyRouting && cfg.Providers.ModelRouting["agy/"] != "agy" {
				t.Fatalf("model routing for agy/ = %q want agy", cfg.Providers.ModelRouting["agy/"])
			}
		})
	}
}

func TestLoadProjectConfigCanDisableNetworkLogs(t *testing.T) {
	home := t.TempDir()
	project := t.TempDir()

	t.Setenv("HOME", home)

	projectCfgDir := filepath.Join(project, ".buckley")
	if err := os.MkdirAll(projectCfgDir, 0o755); err != nil {
		t.Fatalf("mkdir project config: %v", err)
	}
	projectCfg := `
diagnostics:
  network_logs_enabled: false
`
	if err := os.WriteFile(filepath.Join(projectCfgDir, "config.yaml"), []byte(projectCfg), 0o644); err != nil {
		t.Fatalf("write project config: %v", err)
	}

	t.Chdir(project)

	cfg, err := config.Load()
	if err != nil {
		t.Fatalf("config.Load returned error: %v", err)
	}
	if cfg.Diagnostics.NetworkLogsEnabled {
		t.Fatalf("expected network logs disabled from project config")
	}
}

func TestDefaultConfigDisablesTelemetryPayloadsOverNetwork(t *testing.T) {
	cfg := config.DefaultConfig()
	if cfg.Diagnostics.TelemetryPayloadsOverNetwork {
		t.Fatalf("expected telemetry payloads over network to default to false")
	}
}

func TestLoadProjectConfigCanEnableTelemetryPayloadsOverNetwork(t *testing.T) {
	home := t.TempDir()
	project := t.TempDir()

	t.Setenv("HOME", home)

	projectCfgDir := filepath.Join(project, ".buckley")
	if err := os.MkdirAll(projectCfgDir, 0o755); err != nil {
		t.Fatalf("mkdir project config: %v", err)
	}
	projectCfg := `
diagnostics:
  telemetry_payloads_over_network: true
`
	if err := os.WriteFile(filepath.Join(projectCfgDir, "config.yaml"), []byte(projectCfg), 0o644); err != nil {
		t.Fatalf("write project config: %v", err)
	}

	t.Chdir(project)

	cfg, err := config.Load()
	if err != nil {
		t.Fatalf("config.Load returned error: %v", err)
	}
	if !cfg.Diagnostics.TelemetryPayloadsOverNetwork {
		t.Fatalf("expected telemetry payloads over network enabled from project config")
	}
}
