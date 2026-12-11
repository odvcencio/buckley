package model

import (
	"testing"

	"m31labs.dev/buckley/pkg/config"
)

func newCostBoundedRoutingTestManager(t *testing.T, calls *int, openAIInfo ModelInfo) *Manager {
	t.Helper()
	anthropicInfo := ModelInfo{ID: "anthropic/priced-model", Pricing: ModelPricing{Prompt: 100, Completion: 100}}
	mgr := &Manager{
		config: &config.Config{
			Models:    config.ModelConfig{DefaultProvider: "openai"},
			Providers: config.ProviderConfig{ModelRouting: map[string]string{}},
		},
		providers: map[string]Provider{
			"openai":    &stubProvider{id: "openai", catalog: ModelCatalog{Data: []ModelInfo{openAIInfo}}},
			"anthropic": &stubProvider{id: "anthropic", catalog: ModelCatalog{Data: []ModelInfo{anthropicInfo}}},
		},
		providerOrder:  []string{"openai", "anthropic"},
		catalog:        map[string]ModelInfo{openAIInfo.ID: openAIInfo, anthropicInfo.ID: anthropicInfo},
		providerModels: map[string][]string{"openai": {openAIInfo.ID}, "anthropic": {anthropicInfo.ID}},
		modelProviders: map[string]string{openAIInfo.ID: "openai", anthropicInfo.ID: "anthropic"},
		routingHooks:   NewRoutingHooks(),
	}
	mgr.RoutingHooks().Register(func(decision *RoutingDecision) *RoutingDecision {
		*calls++
		if decision != nil {
			if *calls == 1 {
				decision.SelectedModel = openAIInfo.ID
			} else {
				decision.SelectedModel = anthropicInfo.ID
			}
		}
		return decision
	})
	return mgr
}

func TestManagerCalculateBoundedCost_UsesResolvedRouteWithoutRerouting(t *testing.T) {
	calls := 0
	mgr := newCostBoundedRoutingTestManager(t, &calls, ModelInfo{ID: "openai/priced-model", Pricing: ModelPricing{Prompt: 2, Completion: 3, CacheRead: 1, CacheWrite: 2}})
	got, err := mgr.CalculateBoundedCost("alias/model", Usage{PromptTokens: 1_000_000, CompletionTokens: 1_000_000})
	if err != nil {
		t.Fatalf("CalculateBoundedCost error: %v", err)
	}
	if got != 5 {
		t.Fatalf("CalculateBoundedCost = %v, want 5 from first resolved openai route", got)
	}
	if calls != 1 {
		t.Fatalf("routing hook calls = %d, want exactly 1", calls)
	}
}

func TestManagerCalculateCost_AliasRoutedToGPT6UsesLongContextPricingWithoutRerouting(t *testing.T) {
	calls := 0
	mgr := newCostBoundedRoutingTestManager(t, &calls, ModelInfo{ID: "openai/gpt-6", Pricing: ModelPricing{Prompt: 2, Completion: 10}})
	got, err := mgr.CalculateCost("alias/model", Usage{PromptTokens: 1_000_000, CompletionTokens: 1_000_000})
	if err != nil {
		t.Fatalf("CalculateCost error: %v", err)
	}
	// Long-context GPT-6 tier: prompt 2*2=4 and completion 10*1.5=15 per 1M tokens.
	if got != 19 {
		t.Fatalf("CalculateCost = %v, want 19 from long-context pricing of openai/gpt-6", got)
	}
	if calls != 1 {
		t.Fatalf("routing hook calls = %d, want exactly 1", calls)
	}
}

func TestManagerCachePricingKnown_UsesResolvedRouteWithoutRerouting(t *testing.T) {
	calls := 0
	mgr := newCostBoundedRoutingTestManager(t, &calls, ModelInfo{ID: "openai/priced-model", Pricing: ModelPricing{Prompt: 2, Completion: 3, CacheRead: 1, CacheWrite: 2}})
	if !mgr.CachePricingKnown("alias/model") {
		t.Fatal("CachePricingKnown = false, want true from first resolved openai route with cache prices")
	}
	if calls != 1 {
		t.Fatalf("routing hook calls = %d, want exactly 1", calls)
	}
}
