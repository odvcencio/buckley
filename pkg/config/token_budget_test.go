package config

import (
	"math"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestParseTokenBudget_Forms(t *testing.T) {
	tests := []struct {
		name    string
		raw     string
		want    TokenBudget
		wantErr string
	}{
		{name: "suffixes", raw: "2M:200k", want: TokenBudget{Input: 2_000_000, Output: 200_000}},
		{name: "lowercase m", raw: "2m:200K", want: TokenBudget{Input: 2_000_000, Output: 200_000}},
		{name: "decimals", raw: "1.5m:250k", want: TokenBudget{Input: 1_500_000, Output: 250_000}},
		{name: "plain numbers", raw: "2000000:200000", want: TokenBudget{Input: 2_000_000, Output: 200_000}},
		{name: "spaces", raw: " 1k : 500 ", want: TokenBudget{Input: 1000, Output: 500}},
		{name: "missing colon", raw: "2M", wantErr: "<input>:<output>"},
		{name: "empty", raw: "", wantErr: "<input>:<output>"},
		{name: "empty input", raw: ":200k", wantErr: "input part"},
		{name: "empty output", raw: "2M:", wantErr: "output part"},
		{name: "zero input", raw: "0:200k", wantErr: "greater than 0"},
		{name: "zero output", raw: "2M:0k", wantErr: "greater than 0"},
		{name: "negative", raw: "-2M:200k", wantErr: "greater than 0"},
		{name: "nan", raw: "NaN:200k", wantErr: "finite"},
		{name: "inf", raw: "2M:Inf", wantErr: "finite"},
		{name: "overflow", raw: "1e308m:1k", wantErr: "finite"},
		{name: "junk suffix", raw: "2G:200k", wantErr: "not a number"},
		{name: "suffix only", raw: "m:200k", wantErr: "not a number"},
		{name: "extra colon", raw: "1:2:3", wantErr: "output part"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ParseTokenBudget(tt.raw)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("ParseTokenBudget(%q) error = %v, want %q", tt.raw, err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("ParseTokenBudget(%q): %v", tt.raw, err)
			}
			if math.Abs(got.Input-tt.want.Input) > 1e-6 || math.Abs(got.Output-tt.want.Output) > 1e-6 {
				t.Fatalf("ParseTokenBudget(%q) = %+v, want %+v", tt.raw, got, tt.want)
			}
		})
	}
}

func TestTokenBudget_YAMLRoundTrip(t *testing.T) {
	const doc = `
oneshot:
  budget_tokens:
    input: 2000000
    output: 200000
buckbot:
  per_review_budget_tokens: "1.5M:250k"
`
	var cfg Config
	if err := yaml.Unmarshal([]byte(doc), &cfg); err != nil {
		t.Fatal(err)
	}
	if want := (TokenBudget{Input: 2_000_000, Output: 200_000}); cfg.Oneshot.BudgetTokens != want {
		t.Fatalf("oneshot.budget_tokens = %+v, want %+v", cfg.Oneshot.BudgetTokens, want)
	}
	if want := (TokenBudget{Input: 1_500_000, Output: 250_000}); cfg.Buckbot.PerReviewBudgetTokens != want {
		t.Fatalf("per_review_budget_tokens = %+v, want %+v", cfg.Buckbot.PerReviewBudgetTokens, want)
	}

	out, err := yaml.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	var again Config
	if err := yaml.Unmarshal(out, &again); err != nil {
		t.Fatal(err)
	}
	if again.Oneshot.BudgetTokens != cfg.Oneshot.BudgetTokens || again.Buckbot.PerReviewBudgetTokens != cfg.Buckbot.PerReviewBudgetTokens {
		t.Fatalf("round trip changed the budgets: %+v / %+v", again.Oneshot.BudgetTokens, again.Buckbot.PerReviewBudgetTokens)
	}
}

func TestTokenBudget_YAMLOmitsUnset(t *testing.T) {
	out, err := yaml.Marshal(Config{})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(out), "budget_tokens") {
		t.Fatalf("unset token budgets were written:\n%s", out)
	}
}

func TestTokenBudget_YAMLRejectsBadValues(t *testing.T) {
	for _, doc := range []string{
		"oneshot: {budget_tokens: \"2M\"}",
		"oneshot: {budget_tokens: {input: 100}}",
		"oneshot: {budget_tokens: {input: -1, output: 5}}",
		"oneshot: {budget_tokens: {input: 5, output: 0}}",
		"buckbot: {per_review_budget_tokens: \"0:0\"}",
		"buckbot: {per_review_budget_tokens: 12}",
	} {
		var cfg Config
		if err := yaml.Unmarshal([]byte(doc), &cfg); err == nil {
			t.Errorf("%s was accepted", doc)
		}
	}
}

func TestConfigValidate_TokenBudgets(t *testing.T) {
	for _, tt := range []struct {
		name   string
		mutate func(*Config)
		want   string
	}{
		{name: "unset", mutate: func(*Config) {}},
		{name: "valid", mutate: func(c *Config) {
			c.Oneshot.BudgetTokens = TokenBudget{Input: 1, Output: 1}
			c.Buckbot.PerReviewBudgetTokens = TokenBudget{Input: 1, Output: 1}
		}},
		{name: "negative oneshot", mutate: func(c *Config) { c.Oneshot.BudgetTokens = TokenBudget{Input: -1, Output: 5} }, want: "oneshot.budget_tokens"},
		{name: "half set review", mutate: func(c *Config) { c.Buckbot.PerReviewBudgetTokens = TokenBudget{Input: 5} }, want: "buckbot.per_review_budget_tokens"},
		{name: "nan review", mutate: func(c *Config) { c.Buckbot.PerReviewBudgetTokens = TokenBudget{Input: math.NaN(), Output: 5} }, want: "buckbot.per_review_budget_tokens"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			cfg := DefaultConfig()
			tt.mutate(cfg)
			err := cfg.Validate()
			if tt.want == "" {
				if err != nil {
					t.Fatalf("Validate: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("Validate error = %v, want %q", err, tt.want)
			}
		})
	}
}

func TestTokenBudget_MergeKeepsBaseUnlessSet(t *testing.T) {
	base := DefaultConfig()
	base.Oneshot.BudgetTokens = TokenBudget{Input: 1000, Output: 100}
	override := DefaultConfig()
	override.Buckbot.PerReviewBudgetTokens = TokenBudget{Input: 5000, Output: 500}
	raw := map[string]any{"buckbot": map[string]any{"per_review_budget_tokens": "5k:500"}}

	mergeConfigs(base, override, raw, false)

	if want := (TokenBudget{Input: 1000, Output: 100}); base.Oneshot.BudgetTokens != want {
		t.Fatalf("oneshot.budget_tokens = %+v, want it kept at %+v", base.Oneshot.BudgetTokens, want)
	}
	if want := (TokenBudget{Input: 5000, Output: 500}); base.Buckbot.PerReviewBudgetTokens != want {
		t.Fatalf("per_review_budget_tokens = %+v, want %+v", base.Buckbot.PerReviewBudgetTokens, want)
	}
}
