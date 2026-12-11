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

// tokenBudgetUSD prices a token allowance for modelID at its full prompt and
// completion rates, with no cache discount, so the dollar cap is conservative.
// It fails closed: a model with no known price, or a zero price that would turn
// the cap into "no cap", is an error. escapeHint names the flags that avoid it.
func tokenBudgetUSD(pricer modelPricer, modelID string, budget config.TokenBudget, escapeHint string) (usd float64, pricing model.ModelPricing, err error) {
	if pricer == nil {
		return 0, model.ModelPricing{}, fmt.Errorf("cannot price the token budget for %s: no model manager; %s", modelID, escapeHint)
	}
	p, err := pricer.GetPricing(modelID)
	if err != nil || p == nil {
		return 0, model.ModelPricing{}, fmt.Errorf("cannot price the token budget for %s: no price is known for it; %s", modelID, escapeHint)
	}
	usd = budget.Input/1_000_000*p.Prompt + budget.Output/1_000_000*p.Completion
	if usd <= 0 {
		return 0, model.ModelPricing{}, fmt.Errorf("cannot price the token budget for %s: its price is zero, so the budget would be no cap; %s", modelID, escapeHint)
	}
	return usd, *p, nil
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

// withReviewTokenBudgets meters free OpenRouter reviews directly and converts
// paid models' allowances to a dollar cap. A priced config allowance becomes
// the base cap that size scaling may raise. A priced flag allowance and
// --budget combine by taking the smaller amount.
// Allowances that --budget, --budget-tokens or --no-budget replace are not
// priced. The model is the one chosen at start-up: an adaptive codex route may
// change models later, and the cap does not follow it.
func withReviewTokenBudgets(policy automatedReviewOptions, pricer modelPricer, modelID string, configTokens config.TokenBudget, flagTokens config.TokenBudget, flagUSD float64, noBudget bool, w io.Writer) (automatedReviewOptions, float64, error) {
	const hint = "use --budget <usd> for a dollar cap or --no-budget to run uncapped"
	activeTokens := flagTokens
	if activeTokens.IsZero() && flagUSD == 0 && !noBudget {
		activeTokens = configTokens
	}
	// Only the native OpenRouter route can enforce a token allowance without
	// sending the request through the existing dollar-priced admission path.
	isFreeRoute := strings.HasSuffix(modelID, ":free")
	if manager, ok := pricer.(*model.Manager); ok {
		isFreeRoute = isFreeRoute && manager.ProviderIDForModel(modelID) == "openrouter"
	}
	if !activeTokens.IsZero() && isFreeRoute && pricer != nil {
		prices, err := pricer.GetPricing(modelID)
		if err == nil && prices != nil && prices.Prompt == 0 && prices.Completion == 0 {
			if activeTokens.Input < 1 || activeTokens.Output < 1 ||
				activeTokens.Input >= float64(math.MaxInt) || activeTokens.Output >= float64(math.MaxInt) {
				return policy, 0, fmt.Errorf("review token budget must allow at least one token per dimension and fit in an integer")
			}
			input, output := int(activeTokens.Input), int(activeTokens.Output)
			policy.tokenBudget = agentloop.NewTokenBudget(input, output)
			fmt.Fprintf(w, "budget: %s input + %s output tokens (%s)\n", groupDigits(float64(input)), groupDigits(float64(output)), modelID)
			return policy, flagUSD, nil
		}
	}
	explicitUSD := flagUSD
	if !flagTokens.IsZero() {
		usd, pricing, err := tokenBudgetUSD(pricer, modelID, flagTokens, hint)
		if err != nil {
			return policy, 0, err
		}
		reportTokenBudget(w, modelID, flagTokens, pricing, usd)
		explicitUSD = smallerPositive(flagUSD, usd)
	}
	if explicitUSD > 0 || noBudget || configTokens.IsZero() {
		return policy, explicitUSD, nil
	}
	usd, pricing, err := tokenBudgetUSD(pricer, modelID, configTokens, hint)
	if err != nil {
		return policy, 0, err
	}
	reportTokenBudget(w, modelID, configTokens, pricing, usd)
	policy.maxCostUSD = smallerPositive(policy.maxCostUSD, usd)
	if policy.approvalCritic {
		policy.criticReserveUSD = policy.maxCostUSD * 0.12
	}
	return policy, 0, nil
}
