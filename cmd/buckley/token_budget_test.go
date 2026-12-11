package main

import (
	"bytes"
	"errors"
	"math"
	"strings"
	"testing"

	"m31labs.dev/buckley/pkg/config"
	"m31labs.dev/buckley/pkg/model"
)

type fakePricer map[string]model.ModelPricing

func (f fakePricer) GetPricing(modelID string) (*model.ModelPricing, error) {
	p, ok := f[modelID]
	if !ok {
		return nil, errors.New("model pricing unavailable for " + modelID)
	}
	return &p, nil
}

var tokenBudgetPrices = fakePricer{
	"google/gemini-4-carbon": {Prompt: 4, Completion: 20},
	"free/model":             {Prompt: 0, Completion: 0},
}

func near(a, b float64) bool { return math.Abs(a-b) < 1e-9 }

func TestTokenBudgetUSD_Conversion(t *testing.T) {
	budget := config.TokenBudget{Input: 2_000_000, Output: 200_000}
	usd, pricing, err := tokenBudgetUSD(tokenBudgetPrices, "google/gemini-4-carbon", budget, "hint")
	if err != nil {
		t.Fatal(err)
	}
	if !near(usd, 12) || pricing.Prompt != 4 || pricing.Completion != 20 {
		t.Fatalf("usd = %v, pricing = %+v; want 12 at 4/20", usd, pricing)
	}

	var line bytes.Buffer
	reportTokenBudget(&line, "google/gemini-4-carbon", budget, pricing, usd)
	const want = "budget: 2,000,000 input + 200,000 output tokens at $4.00/$20.00 per M = $12.00 (google/gemini-4-carbon)\n"
	if line.String() != want {
		t.Fatalf("report = %q, want %q", line.String(), want)
	}
}

func TestTokenBudgetUSD_FailsClosed(t *testing.T) {
	budget := config.TokenBudget{Input: 1000, Output: 1000}
	tests := []struct {
		name   string
		pricer modelPricer
		model  string
	}{
		{name: "unknown model", pricer: tokenBudgetPrices, model: "vendor/unpriced"},
		{name: "free model", pricer: tokenBudgetPrices, model: "free/model"},
		{name: "no manager", pricer: nil, model: "vendor/unpriced"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, _, err := tokenBudgetUSD(tt.pricer, tt.model, budget, "use --budget or --no-budget")
			if err == nil || !strings.Contains(err.Error(), tt.model) || !strings.Contains(err.Error(), "--budget") {
				t.Fatalf("error = %v, want it to name %q and suggest --budget", err, tt.model)
			}
		})
	}
}

func TestParseStartupOptions_BudgetTokens(t *testing.T) {
	for _, args := range [][]string{{"--budget-tokens", "2M:200k"}, {"--budget-tokens=2M:200k"}} {
		opts, err := parseStartupOptions(append(args, "-p", "hi"))
		if err != nil {
			t.Fatalf("%v: %v", args, err)
		}
		if want := (config.TokenBudget{Input: 2_000_000, Output: 200_000}); opts.budgetTokens != want || !opts.capFlags["--budget-tokens"] {
			t.Fatalf("%v: budgetTokens = %+v, set = %v", args, opts.budgetTokens, opts.capFlags)
		}
	}
	for _, bad := range [][]string{{"--budget-tokens", "2M"}, {"--budget-tokens", "0:1"}, {"--budget-tokens"}} {
		if _, err := parseStartupOptions(append(bad, "-p", "hi")); err == nil {
			t.Errorf("%v was accepted", bad)
		}
	}
}

func TestApplyOneShotTokenBudget_Caps(t *testing.T) {
	const modelID = "google/gemini-4-carbon" // 2M:200k is $12.00
	flagTokens := config.TokenBudget{Input: 2_000_000, Output: 200_000}
	cfgTokens := config.TokenBudget{Input: 1_000_000, Output: 100_000} // $6.00
	tests := []struct {
		name    string
		caps    oneShotCaps
		cfg     func(*config.Config)
		limits  acpLoopLimits
		want    float64
		wantOut bool
	}{
		{name: "no token cap leaves dollars alone", caps: oneShotCaps{BudgetUSD: 3}, limits: acpLoopLimits{MaxCostUSD: 3}, want: 3},
		{name: "token cap alone", caps: oneShotCaps{BudgetTokens: flagTokens}, want: 12, wantOut: true},
		{name: "smaller dollar cap wins", caps: oneShotCaps{BudgetUSD: 5, BudgetTokens: flagTokens}, limits: acpLoopLimits{MaxCostUSD: 5}, want: 5, wantOut: true},
		{name: "smaller token cap wins", caps: oneShotCaps{BudgetUSD: 50, BudgetTokens: flagTokens}, limits: acpLoopLimits{MaxCostUSD: 50}, want: 12, wantOut: true},
		{name: "config key", cfg: func(c *config.Config) { c.Oneshot.BudgetTokens = cfgTokens }, want: 6, wantOut: true},
		{name: "flag overrides config key", caps: oneShotCaps{BudgetTokens: flagTokens}, cfg: func(c *config.Config) { c.Oneshot.BudgetTokens = cfgTokens }, want: 12, wantOut: true},
		{name: "config key and config dollars", cfg: func(c *config.Config) { c.Oneshot.BudgetTokens = cfgTokens; c.Oneshot.BudgetUSD = 4 }, limits: acpLoopLimits{MaxCostUSD: 4}, want: 4, wantOut: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := config.DefaultConfig()
			if tt.cfg != nil {
				tt.cfg(cfg)
			}
			if tt.caps.BudgetTokens.IsZero() {
				tt.caps.Set = nil
			} else {
				tt.caps.Set = map[string]bool{"--budget-tokens": true}
			}
			var out bytes.Buffer
			got, err := applyOneShotTokenBudget(tt.limits, cfg, tt.caps, tokenBudgetPrices, modelID, &out)
			if err != nil {
				t.Fatal(err)
			}
			if !near(got.MaxCostUSD, tt.want) {
				t.Fatalf("MaxCostUSD = %v, want %v", got.MaxCostUSD, tt.want)
			}
			if (out.Len() > 0) != tt.wantOut {
				t.Fatalf("report output = %q, want output %v", out.String(), tt.wantOut)
			}
		})
	}
}

func TestApplyOneShotTokenBudget_UnknownPricingFailsClosed(t *testing.T) {
	cfg := config.DefaultConfig()
	caps := oneShotCaps{BudgetTokens: config.TokenBudget{Input: 1000, Output: 1000}, Set: map[string]bool{"--budget-tokens": true}}
	got, err := applyOneShotTokenBudget(acpLoopLimits{}, cfg, caps, tokenBudgetPrices, "vendor/unpriced", &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "vendor/unpriced") || !strings.Contains(err.Error(), "--budget") {
		t.Fatalf("error = %v, want it to name the model and suggest --budget", err)
	}
	if got.MaxCostUSD != 0 {
		t.Fatalf("MaxCostUSD = %v on error", got.MaxCostUSD)
	}
}

func TestParseReviewPRCommandOptions_BudgetTokens(t *testing.T) {
	opts, err := parseReviewPRCommandOptions([]string{"123", "-budget-tokens", "2M:200k"})
	if err != nil {
		t.Fatal(err)
	}
	if want := (config.TokenBudget{Input: 2_000_000, Output: 200_000}); opts.budgetTokens != want {
		t.Fatalf("budgetTokens = %+v, want %+v", opts.budgetTokens, want)
	}
	_, err = parseReviewPRCommandOptions([]string{"123", "-budget-tokens", "2M:200k", "--no-budget"})
	if err == nil || !strings.Contains(err.Error(), "--no-budget cannot be combined with --budget-tokens") {
		t.Fatalf("error = %v, want conflict", err)
	}
	if _, err := parseReviewPRCommandOptions([]string{"123", "-budget-tokens", "oops"}); err == nil {
		t.Fatal("malformed -budget-tokens was accepted")
	}
}

func TestWithReviewTokenBudgets_Policies(t *testing.T) {
	const modelID = "google/gemini-4-carbon"
	flagTokens := config.TokenBudget{Input: 2_000_000, Output: 200_000} // $12.00
	cfgTokens := config.TokenBudget{Input: 1_000_000, Output: 100_000}  // $6.00
	policyFor := func(usd float64, tokens config.TokenBudget) (automatedReviewOptions, config.TokenBudget) {
		cfg := config.DefaultConfig()
		cfg.Buckbot.PerReviewBudgetUSD = usd
		cfg.Buckbot.PerReviewBudgetTokens = tokens
		cfg.Buckbot.BudgetPerKlocUSD = 1
		return defaultAutomatedReviewOptions(cfg), cfg.Buckbot.PerReviewBudgetTokens
	}

	t.Run("config token base and config dollar base take the smaller", func(t *testing.T) {
		policy, tokens := policyFor(4, cfgTokens)
		got, explicit, err := withReviewTokenBudgets(policy, tokenBudgetPrices, modelID, tokens, config.TokenBudget{}, 0, false, &bytes.Buffer{})
		if err != nil || explicit != 0 || !near(got.maxCostUSD, 4) {
			t.Fatalf("maxCostUSD = %v, explicit = %v, err = %v; want 4", got.maxCostUSD, explicit, err)
		}
		policy, tokens = policyFor(50, cfgTokens)
		got, _, err = withReviewTokenBudgets(policy, tokenBudgetPrices, modelID, tokens, config.TokenBudget{}, 0, false, &bytes.Buffer{})
		if err != nil || !near(got.maxCostUSD, 6) {
			t.Fatalf("maxCostUSD = %v, err = %v; want 6", got.maxCostUSD, err)
		}
	})

	t.Run("config token base is size scaled and sets the critic reserve", func(t *testing.T) {
		policy, tokens := policyFor(0, cfgTokens)
		policy.approvalCritic = true
		base, explicit, err := withReviewTokenBudgets(policy, tokenBudgetPrices, modelID, tokens, config.TokenBudget{}, 0, false, &bytes.Buffer{})
		if err != nil {
			t.Fatal(err)
		}
		got := base.withOverrides(automatedReviewOptions{maxCostUSD: explicit}).withSizeScaledBudget(2000)
		if !near(got.maxCostUSD, 8) || !near(got.criticReserveUSD, 8*0.12) {
			t.Fatalf("maxCostUSD = %v, criticReserveUSD = %v; want 8 and %v", got.maxCostUSD, got.criticReserveUSD, 8*0.12)
		}
	})

	t.Run("explicit flag allowance is not size scaled", func(t *testing.T) {
		policy, tokens := policyFor(0, cfgTokens)
		base, explicit, err := withReviewTokenBudgets(policy, tokenBudgetPrices, modelID, tokens, flagTokens, 0, false, &bytes.Buffer{})
		if err != nil || !near(explicit, 12) {
			t.Fatalf("explicit = %v, err = %v; want 12", explicit, err)
		}
		got := base.withOverrides(automatedReviewOptions{maxCostUSD: explicit}).withSizeScaledBudget(5000)
		if !near(got.maxCostUSD, 12) || !got.costOverridden {
			t.Fatalf("maxCostUSD = %v, costOverridden = %v; want 12 and true", got.maxCostUSD, got.costOverridden)
		}
	})

	t.Run("flag dollars and flag tokens take the smaller", func(t *testing.T) {
		policy, tokens := policyFor(0, config.TokenBudget{})
		_, explicit, err := withReviewTokenBudgets(policy, tokenBudgetPrices, modelID, tokens, flagTokens, 5, false, &bytes.Buffer{})
		if err != nil || !near(explicit, 5) {
			t.Fatalf("explicit = %v, err = %v; want 5", explicit, err)
		}
	})

	t.Run("unknown pricing fails closed", func(t *testing.T) {
		policy, tokens := policyFor(0, cfgTokens)
		_, _, err := withReviewTokenBudgets(policy, tokenBudgetPrices, "vendor/unpriced", tokens, config.TokenBudget{}, 0, false, &bytes.Buffer{})
		if err == nil || !strings.Contains(err.Error(), "vendor/unpriced") || !strings.Contains(err.Error(), "--no-budget") {
			t.Fatalf("error = %v, want model name and --no-budget hint", err)
		}
	})

	t.Run("no-budget skips pricing the config allowance", func(t *testing.T) {
		policy, tokens := policyFor(0, cfgTokens)
		_, _, err := withReviewTokenBudgets(policy, tokenBudgetPrices, "vendor/unpriced", tokens, config.TokenBudget{}, 0, true, &bytes.Buffer{})
		if err != nil {
			t.Fatalf("error = %v, want none", err)
		}
	})
}

type fakeProviderPricer struct {
	pricing  map[string]model.ModelPricing
	provider string
	calls    int
}

func (f *fakeProviderPricer) GetPricing(modelID string) (*model.ModelPricing, error) {
	p, _, err := f.GetPricingWithProvider(modelID)
	return p, err
}

func (f *fakeProviderPricer) GetPricingWithProvider(modelID string) (*model.ModelPricing, string, error) {
	f.calls++
	p, ok := f.pricing[modelID]
	if !ok {
		return nil, f.provider, errors.New("model pricing unavailable for " + modelID)
	}
	return &p, f.provider, nil
}

func TestWithReviewTokenBudgets_ProviderRoutes(t *testing.T) {
	tokens := config.TokenBudget{Input: 40_000, Output: 8_000}
	paid := config.TokenBudget{Input: 2_000_000, Output: 200_000}
	tests := []struct {
		name       string
		provider   string
		model      string
		pricing    map[string]model.ModelPricing
		budget     config.TokenBudget
		flagUSD    float64
		wantDirect bool
		wantUSD    float64
		wantErr    bool
	}{
		{name: "local zero-priced route is metered directly", provider: "ollama", model: "llama3.1", pricing: map[string]model.ModelPricing{"llama3.1": {}}, budget: tokens, wantDirect: true},
		{name: "compatible zero-priced route is metered directly", provider: "openai_compatible", model: "local/model", pricing: map[string]model.ModelPricing{"local/model": {}}, budget: tokens, wantDirect: true},
		{name: "aliased zero-priced route is metered directly", provider: "litellm", model: "vendor/model:free", pricing: map[string]model.ModelPricing{"vendor/model:free": {}}, budget: tokens, flagUSD: 3, wantDirect: true, wantUSD: 3},
		{name: "paid route converts to dollars", provider: "openrouter", model: "google/gemini-4-carbon", pricing: map[string]model.ModelPricing{"google/gemini-4-carbon": {Prompt: 4, Completion: 20}}, budget: paid, wantUSD: 12},
		{name: "unsupported zero-priced provider fails closed", provider: "codex", model: "vendor/model:free", pricing: map[string]model.ModelPricing{"vendor/model:free": {}}, budget: tokens, wantErr: true},
		{name: "unknown price fails closed", provider: "ollama", model: "vendor/unpriced", pricing: map[string]model.ModelPricing{}, budget: tokens, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			pricer := &fakeProviderPricer{pricing: tt.pricing, provider: tt.provider}
			var out bytes.Buffer
			policy, usd, err := withReviewTokenBudgets(automatedReviewOptions{}, pricer, tt.model, config.TokenBudget{}, tt.budget, tt.flagUSD, false, &out)
			if pricer.calls != 1 {
				t.Fatalf("pricing lookups = %d, want exactly 1", pricer.calls)
			}
			if tt.wantErr {
				if err == nil || !strings.Contains(err.Error(), tt.model) || !strings.Contains(err.Error(), "--budget") {
					t.Fatalf("error = %v, want it to name %q and suggest --budget", err, tt.model)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if tt.wantDirect {
				if policy.tokenBudget == nil || !strings.Contains(out.String(), "40,000 input + 8,000 output tokens") {
					t.Fatalf("tokenBudget = %v, output = %q; want direct 40,000/8,000 cap", policy.tokenBudget, out.String())
				}
			} else if policy.tokenBudget != nil {
				t.Fatalf("tokenBudget = %v, want nil for paid conversion", policy.tokenBudget)
			}
			if !near(usd, tt.wantUSD) {
				t.Fatalf("explicit USD = %v, want %v", usd, tt.wantUSD)
			}
		})
	}
}

func TestWithReviewTokenBudgets_FreeOpenRouterRoute(t *testing.T) {
	const modelID = "openrouter/meta/muse-ember-1.1:free"
	tokens := config.TokenBudget{Input: 40_000, Output: 8_000}
	var output bytes.Buffer
	policy, usd, err := withReviewTokenBudgets(automatedReviewOptions{}, fakePricer{modelID: {}}, modelID, config.TokenBudget{}, tokens, 0, false, &output)
	if err != nil || policy.tokenBudget == nil || usd != 0 || !strings.Contains(output.String(), "40,000 input + 8,000 output tokens") {
		t.Fatalf("budget = %v, dollars = %v, output = %s, error = %v", policy.tokenBudget, usd, output.String(), err)
	}
}
