package model

import (
	"sync/atomic"
	"testing"

	"m31labs.dev/buckley/pkg/config"
)

func routingConsistencyManager(cfg *config.Config) *Manager {
	return &Manager{
		config:         cfg,
		providers:      map[string]Provider{"p1": &stubProvider{id: "p1"}, "p2": &stubProvider{id: "p2"}, "broad": &stubProvider{id: "broad"}, "narrow": &stubProvider{id: "narrow"}},
		providerOrder:  []string{"p1", "p2", "broad", "narrow"},
		catalog:        map[string]ModelInfo{},
		providerModels: map[string][]string{},
		modelProviders: map[string]string{},
	}
}

func TestProviderRoutingConsistency_LongestPrefixBeatsBroadAndCatchAll(t *testing.T) {
	cfg := &config.Config{Providers: config.ProviderConfig{ModelRouting: map[string]string{"": "broad", "a": "broad", "a/b": "narrow"}}}
	mgr := routingConsistencyManager(cfg)
	for i := 0; i < 100; i++ {
		if got := mgr.ProviderIDForModel("a/b/c"); got != "narrow" {
			t.Fatalf("ProviderIDForModel(a/b/c) = %q, want narrow", got)
		}
	}
	if got := mgr.ProviderIDForModel("zzz"); got != "broad" {
		t.Fatalf("ProviderIDForModel(zzz) = %q, want broad catch-all", got)
	}
}

func TestProviderRoutingConsistency_ExplicitPrefixPrecedence(t *testing.T) {
	cfg := &config.Config{Providers: config.ProviderConfig{ModelRouting: map[string]string{"p1": "p2", "p1/model": "p2"}}}
	mgr := routingConsistencyManager(cfg)
	if got := mgr.ProviderIDForModel("p1/model"); got != "p1" {
		t.Fatalf("ProviderIDForModel(p1/model) = %q, want explicit p1", got)
	}
}

func TestProviderRoutingConsistency_DefaultOverridesCatalogOwner(t *testing.T) {
	cfg := &config.Config{Models: config.ModelConfig{DefaultProvider: "p1"}, Providers: config.ProviderConfig{ModelRouting: map[string]string{}}}
	mgr := routingConsistencyManager(cfg)
	mgr.catalog["vendor/shared"] = ModelInfo{ID: "vendor/shared", Description: "other"}
	mgr.modelProviders["vendor/shared"] = "p2"
	if got := mgr.ProviderIDForModel("vendor/shared"); got != "p1" {
		t.Fatalf("ProviderIDForModel = %q, want configured default p1 over catalog owner p2", got)
	}
}

func TestProviderRoutingConsistency_AliasHookSelectedMetadataHookOnce(t *testing.T) {
	cfg := &config.Config{Models: config.ModelConfig{DefaultProvider: "p1"}, Providers: config.ProviderConfig{ModelRouting: map[string]string{}}}
	mgr := routingConsistencyManager(cfg)
	mgr.catalog["p2/real-model"] = ModelInfo{ID: "p2/real-model", Description: "selected metadata", ContextLength: 32000}
	mgr.modelProviders["p2/real-model"] = "p2"
	mgr.routingHooks = NewRoutingHooks()
	var calls atomic.Int64
	mgr.RoutingHooks().Register(func(decision *RoutingDecision) *RoutingDecision {
		calls.Add(1)
		if decision != nil && decision.RequestedModel == "alias/model" {
			decision.SelectedModel = "p2/real-model"
		}
		return decision
	})
	info, err := mgr.GetModelInfo("alias/model")
	if err != nil {
		t.Fatalf("GetModelInfo: %v", err)
	}
	if info.ID != "p2/real-model" || info.Description != "selected metadata" {
		t.Fatalf("GetModelInfo = %+v, want selected p2 metadata", info)
	}
	if calls.Load() != 1 {
		t.Fatalf("routing hook calls = %d, want 1", calls.Load())
	}
}

func TestModelAvailable_LiteralCatalogHitSkipsRoutingHook(t *testing.T) {
	cases := []struct {
		name         string
		modelID      string
		wantHook     int64
		wantAvaila   bool
		setupCatalog func(*Manager)
	}{
		{
			name: "qualified known key", modelID: "p2/real-model", wantHook: 0, wantAvaila: true,
			setupCatalog: func(mgr *Manager) { mgr.catalog["p2/real-model"] = ModelInfo{ID: "p2/real-model"} },
		},
		{
			name: "bare suffix", modelID: "bare-model", wantHook: 0, wantAvaila: true,
			setupCatalog: func(mgr *Manager) { mgr.catalog["openrouter/bare-model"] = ModelInfo{ID: "openrouter/bare-model"} },
		},
		{
			name: "upstream key with configured prefix", modelID: "p1/bare-upstream", wantHook: 0, wantAvaila: true,
			setupCatalog: func(mgr *Manager) { mgr.catalog["bare-upstream"] = ModelInfo{ID: "bare-upstream"} },
		},
		{
			name: "unknown alias resolved to catalog key", modelID: "alias/model", wantHook: 1, wantAvaila: true,
			setupCatalog: func(mgr *Manager) { mgr.catalog["p2/real-model"] = ModelInfo{ID: "p2/real-model"} },
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := &config.Config{Models: config.ModelConfig{DefaultProvider: "p1"}, Providers: config.ProviderConfig{ModelRouting: map[string]string{}}}
			mgr := routingConsistencyManager(cfg)
			tc.setupCatalog(mgr)
			mgr.routingHooks = NewRoutingHooks()
			var calls atomic.Int64
			mgr.RoutingHooks().Register(func(decision *RoutingDecision) *RoutingDecision {
				calls.Add(1)
				if decision != nil && decision.RequestedModel == "alias/model" {
					decision.SelectedModel = "p2/real-model"
				}
				return decision
			})
			if got := mgr.modelAvailable(tc.modelID); got != tc.wantAvaila {
				t.Fatalf("modelAvailable(%q) = %v, want %v", tc.modelID, got, tc.wantAvaila)
			}
			if calls.Load() != tc.wantHook {
				t.Fatalf("routing hook calls for modelAvailable(%q) = %d, want %d", tc.modelID, calls.Load(), tc.wantHook)
			}
		})
	}
}

func TestProviderRoutingConsistency_ProviderIDAgreesWithDispatchRoute(t *testing.T) {
	cfg := &config.Config{Providers: config.ProviderConfig{ModelRouting: map[string]string{"a/b": "narrow", "": "broad"}}}
	mgr := routingConsistencyManager(cfg)
	for _, modelID := range []string{"a/b/c", "p1/model", "unknown"} {
		route, err := mgr.ResolveModelRoute(modelID)
		if err != nil {
			t.Fatalf("ResolveModelRoute(%q): %v", modelID, err)
		}
		if got := mgr.ProviderIDForModel(modelID); got != route.ProviderID {
			t.Fatalf("ProviderIDForModel(%q) = %q, dispatch route = %q", modelID, got, route.ProviderID)
		}
	}
}

func TestProviderRoutingConsistency_CapabilityResolvesRouteOnce(t *testing.T) {
	cfg := &config.Config{Providers: config.ProviderConfig{ModelRouting: map[string]string{}}}
	mgr := routingConsistencyManager(cfg)
	real := ModelInfo{ID: "p2/real-model", SupportedParameters: []string{"reasoning", "tools"}}
	real.supportedParametersComplete = true
	wrong := ModelInfo{ID: "p1/wrong-model", SupportedParameters: []string{}}
	wrong.supportedParametersComplete = true
	mgr.catalog[real.ID] = real
	mgr.modelProviders[real.ID] = "p2"
	mgr.catalog[wrong.ID] = wrong
	mgr.modelProviders[wrong.ID] = "p1"
	mgr.routingHooks = NewRoutingHooks()
	var calls atomic.Int64
	mgr.RoutingHooks().Register(func(decision *RoutingDecision) *RoutingDecision {
		if calls.Add(1) == 1 {
			decision.SelectedModel = "p2/real-model"
		} else {
			decision.SelectedModel = "p1/wrong-model"
		}
		return decision
	})
	for _, tc := range []struct {
		name string
		call func() CapabilityResolution
	}{
		{"reasoning", func() CapabilityResolution { return mgr.ResolveReasoningCapability("alias/model") }},
		{"tools", func() CapabilityResolution { return mgr.ResolveParameterCapability("alias/model", "tools") }},
	} {
		calls.Store(0)
		got := tc.call()
		if got.ProviderID != "p2" || got.State != CapabilitySupported {
			t.Fatalf("%s = %+v, want supported from p2", tc.name, got)
		}
		if calls.Load() != 1 {
			t.Fatalf("%s routing hook calls = %d, want 1", tc.name, calls.Load())
		}
	}
}

func TestProviderRoutingConsistency_NilConfig(t *testing.T) {
	mgr := routingConsistencyManager(nil)
	if got := mgr.ProviderIDForModel("p2/model"); got != "p2" {
		t.Fatalf("ProviderIDForModel with nil config = %q, want p2", got)
	}
	if got := mgr.ProviderIDForModel("unqualified"); got != "p1" {
		t.Fatalf("ProviderIDForModel(unqualified) with nil config = %q, want p1 from providerOrder", got)
	}
	var nilMgr *Manager
	if got := nilMgr.ProviderIDForModel("p2/model"); got != "" {
		t.Fatalf("nil Manager ProviderIDForModel = %q, want empty", got)
	}
}
