package main

import (
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"

	"m31labs.dev/buckley/pkg/agentloop"
	"m31labs.dev/buckley/pkg/config"
	"m31labs.dev/buckley/pkg/model"
)

type modelPricer interface {
	GetPricing(modelID string) (*model.ModelPricing, error)
}

// pricingWithProvider is optionally implemented by pricers (such as
// *model.Manager) that can report the serving provider alongside pricing in
// a single lookup, so callers need not infer the provider from the model ID.
type pricingWithProvider interface {
	GetPricingWithProvider(modelID string) (*model.ModelPricing, string, error)
}

// lookupPricing performs exactly one pricing lookup and rejects a nil
// pricer, an unavailable or nil price, and non-finite or negative rates.
// When the pricer does not implement pricingWithProvider the provider is
// reported as empty.
func lookupPricing(pricer modelPricer, modelID string, escapeHint string) (*model.ModelPricing, string, error) {
	if pricer == nil {
		return nil, "", fmt.Errorf("cannot price the token budget for %s: no model manager; %s", modelID, escapeHint)
	}
	var pricing *model.ModelPricing
	var providerID string
	var err error
	if p, ok := pricer.(pricingWithProvider); ok {
		pricing, providerID, err = p.GetPricingWithProvider(modelID)
	} else {
		pricing, err = pricer.GetPricing(modelID)
	}
	if err != nil || pricing == nil || math.IsNaN(pricing.Prompt) || math.IsNaN(pricing.Completion) || math.IsInf(pricing.Prompt, 0) || math.IsInf(pricing.Completion, 0) || pricing.Prompt < 0 || pricing.Completion < 0 {
		return nil, "", fmt.Errorf("cannot price the token budget for %s: no price is known for it; %s", modelID, escapeHint)
	}
	return pricing, providerID, nil
}

// directTokenCapProvider reports whether providerID's wire requests can
// enforce a token allowance directly (see cost-bounded request shaping).
func directTokenCapProvider(providerID string) bool {
	switch providerID {
	case "ollama", "openai_compatible", "litellm", "openrouter", "openai", "anthropic", "google":
		return true
	}
	return false
}

// tokenBudgetUSDFromPricing converts a token allowance to dollars from
// pricing already validated by lookupPricing, failing closed when the
// resulting cap is not a positive finite amount.
func tokenBudgetUSDFromPricing(p *model.ModelPricing, modelID string, budget config.TokenBudget, escapeHint string) (float64, model.ModelPricing, error) {
	usd := budget.Input/1_000_000*p.Prompt + budget.Output/1_000_000*p.Completion
	if usd <= 0 || math.IsNaN(usd) || math.IsInf(usd, 0) {
		return 0, model.ModelPricing{}, fmt.Errorf("cannot price the token budget for %s: its price is zero, so the budget would be no cap; %s", modelID, escapeHint)
	}
	return usd, *p, nil
}

// tokenBudgetUSD prices a token allowance for modelID at its full prompt and
// completion rates, with no cache discount, so the dollar cap is conservative.
// It fails closed: a model with no known price, or a zero price that would turn
// the cap into "no cap", is an error. escapeHint names the flags that avoid it.
func tokenBudgetUSD(pricer modelPricer, modelID string, budget config.TokenBudget, escapeHint string) (usd float64, pricing model.ModelPricing, err error) {
	p, _, err := lookupPricing(pricer, modelID, escapeHint)
	if err != nil {
		return 0, model.ModelPricing{}, err
	}
	return tokenBudgetUSDFromPricing(p, modelID, budget, escapeHint)
}

// reportTokenBudget prints how a token allowance became a dollar cap.
func reportTokenBudget(w io.Writer, modelID string, budget config.TokenBudget, pricing model.ModelPricing, usd float64) {
	fmt.Fprintf(w, "budget: %s input + %s output tokens at $%.2f/$%.2f per M = $%.2f (%s)\n",
		groupDigits(budget.Input), groupDigits(budget.Output), pricing.Prompt, pricing.Completion, usd, modelID)
}

func groupDigits(n float64) string {
	s := strconv.FormatFloat(n, 'f', -1, 64)
	whole, frac, hasFrac := strings.Cut(s, ".")
	var b strings.Builder
	for i, r := range whole {
		if i > 0 && (len(whole)-i)%3 == 0 {
			b.WriteByte(',')
		}
		b.WriteRune(r)
	}
	if hasFrac {
		b.WriteString("." + frac)
	}
	return b.String()
}

// smallerPositive returns the smaller of two dollar caps, ignoring a cap of 0
// (no cap).
func smallerPositive(a, b float64) float64 {
	switch {
	case a <= 0:
		return max(b, 0)
	case b <= 0:
		return a
	default:
		return min(a, b)
	}
}

// applyOneShotTokenBudget prices the one-shot token allowance (flag, else
// config key) for the run's model and combines it with the dollar cap already
// in limits, keeping the smaller.
func applyOneShotTokenBudget(limits acpLoopLimits, cfg *config.Config, caps oneShotCaps, pricer modelPricer, modelID string, w io.Writer) (acpLoopLimits, error) {
	budget := caps.BudgetTokens
	if budget.IsZero() && !caps.Set["--budget-tokens"] && cfg != nil {
		budget = cfg.Oneshot.BudgetTokens
	}
	if budget.IsZero() {
		return limits, nil
	}
	usd, pricing, err := tokenBudgetUSD(pricer, modelID, budget, "use --budget <usd> for a dollar cap instead")
	if err != nil {
		return limits, err
	}
	reportTokenBudget(w, modelID, budget, pricing, usd)
	limits.MaxCostUSD = smallerPositive(limits.MaxCostUSD, usd)
	return limits, nil
}

// withReviewTokenBudgets meters zero-priced reviews directly when the
// serving provider can enforce a token cap on the wire, and converts paid
// models' allowances to a dollar cap. The active allowance is the flag
// allowance, else the config allowance when no dollar cap or --no-budget
// replaces it; allowances replaced by --budget, --budget-tokens or
// --no-budget are not priced. A flag allowance combines with --budget by
// taking the smaller amount and is returned as the explicit dollar cap. A
// config allowance instead becomes the base cap that size scaling may raise,
// with the critic reserve derived from it. The model is the one chosen at
// start-up: an adaptive codex route may change models later, and the cap
// does not follow it.
func withReviewTokenBudgets(policy automatedReviewOptions, pricer modelPricer, modelID string, configTokens config.TokenBudget, flagTokens config.TokenBudget, flagUSD float64, noBudget bool, w io.Writer) (automatedReviewOptions, float64, error) {
	const hint = "use --budget <usd> for a dollar cap or --no-budget to run uncapped"
	activeTokens := flagTokens
	if activeTokens.IsZero() && flagUSD == 0 && !noBudget {
		activeTokens = configTokens
	}
	if activeTokens.IsZero() {
		return policy, flagUSD, nil
	}
	// Single pricing lookup, reused for direct metering and dollar conversion.
	prices, providerID, err := lookupPricing(pricer, modelID, hint)
	if err != nil {
		return policy, 0, err
	}
	if prices.Prompt == 0 && prices.Completion == 0 {
		_, hasProvider := pricer.(pricingWithProvider)
		// Providers reporting an ID must be able to enforce the wire cap;
		// pricers without one keep the legacy :free suffix behaviour.
		canDirect := directTokenCapProvider(providerID)
		if !hasProvider {
			canDirect = strings.HasSuffix(modelID, ":free")
		}
		if !canDirect {
			return policy, 0, fmt.Errorf("cannot price the token budget for %s: its price is zero, so the budget would be no cap; %s", modelID, hint)
		}
		if math.IsNaN(activeTokens.Input) || math.IsNaN(activeTokens.Output) || math.IsInf(activeTokens.Input, 0) || math.IsInf(activeTokens.Output, 0) || activeTokens.Input < 1 || activeTokens.Output < 1 ||
			activeTokens.Input >= float64(math.MaxInt) || activeTokens.Output >= float64(math.MaxInt) {
			return policy, 0, fmt.Errorf("review token budget for %s must allow at least one token per dimension and fit in an integer; %s", modelID, hint)
		}
		input, output := int(activeTokens.Input), int(activeTokens.Output)
		policy.tokenBudget = agentloop.NewTokenBudget(input, output)
		fmt.Fprintf(w, "budget: %s input + %s output tokens (%s)\n", groupDigits(float64(input)), groupDigits(float64(output)), modelID)
		return policy, flagUSD, nil
	}
	usd, pricing, err := tokenBudgetUSDFromPricing(prices, modelID, activeTokens, hint)
	if err != nil {
		return policy, 0, err
	}
	reportTokenBudget(w, modelID, activeTokens, pricing, usd)
	if !flagTokens.IsZero() {
		return policy, smallerPositive(flagUSD, usd), nil
	}
	policy.maxCostUSD = smallerPositive(policy.maxCostUSD, usd)
	if policy.approvalCritic {
		policy.criticReserveUSD = policy.maxCostUSD * 0.12
	}
	return policy, 0, nil
}
