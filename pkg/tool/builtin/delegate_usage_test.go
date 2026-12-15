package builtin

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"m31labs.dev/buckley/pkg/agentcoord"
	"m31labs.dev/buckley/pkg/agentloop"
	"m31labs.dev/buckley/pkg/model"
)

func TestReadChildUsageFile_ValidInvalidAndAbsent(t *testing.T) {
	dir := t.TempDir()
	if got := readChildUsageFile(filepath.Join(dir, "missing")); got != nil {
		t.Fatalf("missing file = %v, want nil", got)
	}
	path := filepath.Join(dir, "usage.json")
	want := agentcoord.WorkerUsage{InputTokens: 11, OutputTokens: 7, ModelRequests: 2, StreamRetries: 1, ToolCalls: 3, Estimated: true}
	data, _ := json.Marshal(want)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatal(err)
	}
	got := readChildUsageFile(path)
	if got == nil || *got != want {
		t.Fatalf("usage = %+v, want %+v", got, want)
	}
	if err := os.WriteFile(path, []byte("not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatal(err)
	}
	if got := readChildUsageFile(path); got != nil {
		t.Fatalf("invalid usage = %+v, want nil", got)
	}
	for name, payload := range map[string][]byte{
		"empty": {}, "null": []byte("null"), "missingTotals": []byte(`{"ModelRequests":1}`), "trailing": append(append([]byte{}, data...), []byte(` {}`)...),
	} {
		if err := os.WriteFile(path, payload, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(path, 0o600); err != nil {
			t.Fatal(err)
		}
		if got := readChildUsageFile(path); got != nil {
			t.Fatalf("%s usage = %+v, want nil", name, got)
		}
	}
	if got := readChildUsageFile(dir); got != nil {
		t.Fatalf("directory usage = %+v, want nil", got)
	}
	link := filepath.Join(dir, "link.json")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(path, link); err != nil {
		t.Fatal(err)
	}
	if got := readChildUsageFile(link); got != nil {
		t.Fatalf("symlink usage = %+v, want nil", got)
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	if got := readChildUsageFile(path); got != nil {
		t.Fatalf("world-readable usage = %+v, want nil", got)
	}
}

func TestReadChildUsageFile_RejectsNegativeCosts(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "usage.json")
	for name, payload := range map[string]string{
		"negative cost":          `{"input_tokens":1,"output_tokens":1,"cost_usd":-0.01}`,
		"negative estimated":     `{"input_tokens":1,"output_tokens":1,"estimated_cost_usd":-1}`,
		"negative provider cost": `{"input_tokens":1,"output_tokens":1,"provider_cost_usd":-1}`,
		"negative cache read":    `{"input_tokens":1,"output_tokens":1,"cache_read_tokens":-1}`,
		"negative cache write":   `{"input_tokens":1,"output_tokens":1,"cache_write_tokens":-1}`,
		"negative thinking":      `{"input_tokens":1,"output_tokens":1,"thinking_tokens":-1}`,
	} {
		if err := os.WriteFile(path, []byte(payload), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(path, 0o600); err != nil {
			t.Fatal(err)
		}
		if got := readChildUsageFile(path); got != nil {
			t.Errorf("%s: got %+v, want nil", name, got)
		}
	}
	valid := `{"input_tokens":1,"output_tokens":2,"cache_read_tokens":3,"cache_write_tokens":4,"thinking_tokens":5,"cost_usd":0.5,"estimated_cost_usd":0.6,"provider_cost_usd":0.5,"cost_known":true,"cost_source":"provider","billed_to":"openrouter"}`
	if err := os.WriteFile(path, []byte(valid), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatal(err)
	}
	got := readChildUsageFile(path)
	if got == nil || got.CostUSD != 0.5 || got.ProviderCostUSD == nil || *got.ProviderCostUSD != 0.5 || got.CacheReadTokens != 3 || got.CacheWriteTokens != 4 || got.ThinkingTokens != 5 || !got.CostKnown || got.CostSource != "provider" || got.BilledTo != "openrouter" {
		t.Fatalf("valid cost usage = %+v, want cost fields populated", got)
	}
}

func TestPopulateWorkerUsageCost_ProviderBYOKFreeAndUnknown(t *testing.T) {
	ptr := func(f float64) *float64 { return &f }
	byokUsage := model.Usage{PromptTokens: 10, CompletionTokens: 5, IsBYOK: true, Cost: ptr(0.125)}
	// The cost-details type is not named by this package; set its exported
	// upstream-cost field via the Usage field itself.
	if v := reflect.ValueOf(&byokUsage).Elem().FieldByName("CostDetails"); v.IsValid() && v.CanSet() {
		detail := reflect.New(v.Type().Elem())
		if f := detail.Elem().FieldByName("UpstreamInferenceCost"); f.IsValid() && f.CanSet() {
			f.SetFloat(0.25)
		}
		v.Set(detail)
	}
	cases := []struct {
		name         string
		modelID      string
		res          *agentloop.Result
		wantCost     float64
		wantProvider *float64
		wantKnown    bool
		wantSource   string
		wantCacheRd  int
		wantCacheWr  int
		wantThinking int
	}{
		{
			name:    "provider cost",
			modelID: "provider/model",
			res: &agentloop.Result{
				Usage: model.Usage{
					PromptTokens:           100,
					CompletionTokens:       20,
					CacheWriteTokens:       11,
					PromptTokensDetails:    &model.PromptTokensDetails{CachedTokens: 30},
					CompletionTokenDetails: &model.CompletionTokenDetails{ReasoningTokens: 7},
					Cost:                   ptr(0.12),
				},
			},
			wantCost:     0.12,
			wantProvider: ptr(0.12),
			wantKnown:    true,
			wantSource:   "provider",
			wantCacheRd:  30,
			wantCacheWr:  11,
			wantThinking: 7,
		},
		{
			name:         "byok upstream plus fee",
			modelID:      "openrouter/openai/gpt-test",
			res:          &agentloop.Result{Usage: byokUsage},
			wantCost:     0.375,
			wantProvider: ptr(0.375),
			wantKnown:    true,
			wantSource:   "provider",
		},
		{
			name:    "free model zero cost is known",
			modelID: "openrouter/test/model:free",
			res: &agentloop.Result{
				Usage: model.Usage{PromptTokens: 10, CompletionTokens: 5, Cost: ptr(0)},
			},
			wantCost:     0,
			wantProvider: ptr(0),
			wantKnown:    true,
			wantSource:   "provider",
		},
		{
			name:    "catalog cost from result",
			modelID: "provider/model",
			res: &agentloop.Result{
				Usage:   model.Usage{PromptTokens: 10, CompletionTokens: 5},
				CostUSD: 0.33,
			},
			wantCost:   0.33,
			wantKnown:  true,
			wantSource: "catalog",
		},
		{
			name:    "unknown pricing",
			modelID: "unknown/model",
			res: &agentloop.Result{
				Usage: model.Usage{PromptTokens: 10, CompletionTokens: 5},
			},
			wantCost:   0,
			wantKnown:  false,
			wantSource: "unknown",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			usage := &agentcoord.WorkerUsage{InputTokens: tc.res.Usage.PromptTokens, OutputTokens: tc.res.Usage.CompletionTokens}
			PopulateWorkerUsageCost(usage, nil, tc.modelID, tc.res)
			if usage.CostUSD != tc.wantCost || usage.CostKnown != tc.wantKnown || usage.CostSource != tc.wantSource {
				t.Fatalf("cost = %v known=%v source=%q, want %v known=%v source=%q", usage.CostUSD, usage.CostKnown, usage.CostSource, tc.wantCost, tc.wantKnown, tc.wantSource)
			}
			if tc.wantProvider == nil {
				if usage.ProviderCostUSD != nil {
					t.Fatalf("provider cost = %v, want nil", *usage.ProviderCostUSD)
				}
			} else if usage.ProviderCostUSD == nil || *usage.ProviderCostUSD != *tc.wantProvider {
				t.Fatalf("provider cost = %v, want %v", usage.ProviderCostUSD, *tc.wantProvider)
			}
			if usage.CacheReadTokens != tc.wantCacheRd || usage.CacheWriteTokens != tc.wantCacheWr || usage.ThinkingTokens != tc.wantThinking {
				t.Fatalf("cache/thinking = %d/%d/%d, want %d/%d/%d", usage.CacheReadTokens, usage.CacheWriteTokens, usage.ThinkingTokens, tc.wantCacheRd, tc.wantCacheWr, tc.wantThinking)
			}
		})
	}
	PopulateWorkerUsageCost(nil, nil, "provider/model", &agentloop.Result{})
	usage := &agentcoord.WorkerUsage{}
	PopulateWorkerUsageCost(usage, nil, "provider/model", nil)
	if usage.CostKnown || usage.CostSource != "" {
		t.Fatalf("nil result mutated usage: %+v", usage)
	}
}

func TestPopulateWorkerUsageCost_BYOKFeeOnlyFallsThroughToCatalog(t *testing.T) {
	ptr := func(f float64) *float64 { return &f }
	// OpenRouter BYOK reports only its own fee (here $0) inline; without an
	// upstream cost that fee must not be accepted as a known $0 total.
	feeOnly := &agentloop.Result{
		Usage:   model.Usage{PromptTokens: 10, CompletionTokens: 5, IsBYOK: true, Cost: ptr(0)},
		CostUSD: 0.33,
	}
	usage := &agentcoord.WorkerUsage{InputTokens: 10, OutputTokens: 5}
	PopulateWorkerUsageCost(usage, nil, "openrouter/openai/gpt-test", feeOnly)
	if !usage.CostKnown || usage.CostSource != "catalog" || usage.CostUSD != 0.33 {
		t.Fatalf("byok fee-only with catalog = %+v, want known catalog $0.33", usage)
	}
	if usage.ProviderCostUSD != nil {
		t.Fatalf("byok fee-only provider cost = %v, want nil", *usage.ProviderCostUSD)
	}

	feeOnly.CostUSD = 0
	usage = &agentcoord.WorkerUsage{InputTokens: 10, OutputTokens: 5}
	PopulateWorkerUsageCost(usage, nil, "openrouter/openai/gpt-test", feeOnly)
	if usage.CostKnown || usage.CostSource != "unknown" || usage.ProviderCostUSD != nil {
		t.Fatalf("byok fee-only without catalog = %+v, want unknown cost", usage)
	}

	withUpstream := &agentloop.Result{
		Usage: model.Usage{
			PromptTokens: 10, CompletionTokens: 5, IsBYOK: true, Cost: ptr(0),
			CostDetails: &model.UsageCostDetails{UpstreamInferenceCost: 0.25},
		},
	}
	usage = &agentcoord.WorkerUsage{InputTokens: 10, OutputTokens: 5}
	PopulateWorkerUsageCost(usage, nil, "openrouter/openai/gpt-test", withUpstream)
	if !usage.CostKnown || usage.CostSource != "provider" || usage.CostUSD != 0.25 {
		t.Fatalf("byok with upstream = %+v, want known provider $0.25", usage)
	}
	if usage.ProviderCostUSD == nil || *usage.ProviderCostUSD != 0.25 {
		t.Fatalf("byok with upstream provider cost = %v, want 0.25", usage.ProviderCostUSD)
	}
}

func TestPopulateWorkerUsageCost_MissingNeverKnown(t *testing.T) {
	ptr := func(f float64) *float64 { return &f }
	cases := []struct {
		name string
		res  *agentloop.Result
	}{
		{
			name: "provider cost on missing usage",
			res: &agentloop.Result{
				Usage:   model.Usage{PromptTokens: 10, CompletionTokens: 5, Cost: ptr(0.12)},
				CostUSD: 0.33,
			},
		},
		{
			name: "byok upstream cost on missing usage",
			res: &agentloop.Result{
				Usage: model.Usage{
					PromptTokens: 10, CompletionTokens: 5, IsBYOK: true, Cost: ptr(0),
					CostDetails: &model.UsageCostDetails{UpstreamInferenceCost: 0.25},
				},
				CostUSD: 0.33,
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			usage := &agentcoord.WorkerUsage{InputTokens: 10, OutputTokens: 5, Missing: true}
			PopulateWorkerUsageCost(usage, nil, "openrouter/openai/gpt-test", tc.res)
			if usage.CostKnown || usage.CostSource != "unknown" {
				t.Fatalf("missing usage cost = %+v, want CostKnown=false source=unknown", usage)
			}
			if usage.ProviderCostUSD != nil {
				t.Fatalf("missing usage provider cost = %v, want nil", *usage.ProviderCostUSD)
			}
		})
	}
}

func TestSumWorkerUsage_MissingCostNeverKnown(t *testing.T) {
	provider := 0.5
	known := &agentcoord.WorkerUsage{InputTokens: 10, OutputTokens: 5, CostUSD: 0.5, ProviderCostUSD: &provider, CostKnown: true, CostSource: "provider"}
	missingKnown := &agentcoord.WorkerUsage{Missing: true, CostKnown: true, CostUSD: 0, CostSource: "provider"}

	sum := agentcoord.SumWorkerUsage([]*agentcoord.WorkerUsage{missingKnown})
	if !sum.Missing || sum.CostKnown || sum.CostSource != "unknown" {
		t.Fatalf("missing-only sum = %+v, want Missing with unknown cost", sum)
	}

	sum = agentcoord.SumWorkerUsage([]*agentcoord.WorkerUsage{known, missingKnown})
	if !sum.Missing || sum.CostKnown || sum.CostSource != "partial" {
		t.Fatalf("known+missing sum = %+v, want Missing, CostKnown=false, source=partial", sum)
	}

	sum = agentcoord.SumWorkerUsage([]*agentcoord.WorkerUsage{known, {InputTokens: 1, CostUSD: 0.25, CostKnown: true, CostSource: "provider"}})
	if sum.Missing || !sum.CostKnown || sum.CostSource != "provider" || sum.CostUSD != 0.75 {
		t.Fatalf("all-known sum = %+v, want known provider $0.75", sum)
	}
}
