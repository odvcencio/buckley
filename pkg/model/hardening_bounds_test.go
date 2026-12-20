package model

import (
	"math"
	"testing"
	"time"
)

func TestClient_CalculateBackoffClampsOverflow(t *testing.T) {
	c := &Client{
		retryConfig: RetryConfig{
			InitialInterval: 100 * time.Millisecond,
			MaxInterval:     2 * time.Second,
			Multiplier:      10.0,
		},
	}
	delay := c.calculateBackoff(500)
	if delay <= 0 || delay > 3*time.Second {
		t.Fatalf("expected bounded backoff delay, got %v", delay)
	}
}

func TestModelInfo_EstimateRatesRejectsNegativeTokens(t *testing.T) {
	m := ModelInfo{PricingKnown: true, Pricing: ModelPricing{Prompt: 1, Completion: 2}}
	if _, ok := m.EstimateRates(-1); ok {
		t.Fatal("expected negative promptTokens to return ok=false")
	}
}

func TestResolver_ConfigModelForPhaseCaseInsensitive(t *testing.T) {
	r := &Resolver{config: ResolverConfig{Planning: "plan-m", Execution: "exec-m", Review: "rev-m"}}
	if got := r.configModelForPhase("Planning"); got != "plan-m" {
		t.Fatalf("configModelForPhase(Planning) = %q, want plan-m", got)
	}
	if got := r.configModelForPhase("REVIEW"); got != "rev-m" {
		t.Fatalf("configModelForPhase(REVIEW) = %q, want rev-m", got)
	}
}

func TestCostBoundedCachePricingRejectsNaN(t *testing.T) {
	m := &Manager{
		catalog: map[string]ModelInfo{
			"openrouter/test/nan-cache": {
				ID:           "test/nan-cache",
				PricingKnown: true,
				Pricing: ModelPricing{
					Prompt:     1,
					Completion: 2,
					CacheRead:  math.NaN(),
					CacheWrite: 1,
				},
			},
			"test/nan-cache": {
				ID:           "test/nan-cache",
				PricingKnown: true,
				Pricing: ModelPricing{
					Prompt:     1,
					Completion: 2,
					CacheRead:  math.NaN(),
					CacheWrite: 1,
				},
			},
		},
		modelProviders: map[string]string{
			"test/nan-cache": "openrouter",
		},
	}
	if err := m.costBoundedCachePricing("test/nan-cache", "openrouter"); err == nil {
		t.Fatal("expected NaN cache read price to be rejected")
	}
}
