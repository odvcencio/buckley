package subagent

import (
	"encoding/json"
	"reflect"
	"testing"

	"m31labs.dev/buckley/pkg/agentcoord"
)

func TestWorkerUsageFromOutcome_TypedInMemoryAndJSONDecoded(t *testing.T) {
	providerCost := 0.42
	want := agentcoord.WorkerUsage{
		InputTokens:      10,
		OutputTokens:     5,
		ModelRequests:    2,
		StreamRetries:    1,
		ToolCalls:        3,
		Estimated:        true,
		CacheReadTokens:  4,
		CacheWriteTokens: 3,
		ThinkingTokens:   2,
		CostUSD:          0.42,
		EstimatedCostUSD: 0.5,
		ProviderCostUSD:  &providerCost,
		CostKnown:        true,
		CostSource:       "provider",
		BilledTo:         "openrouter",
	}

	typed := want
	typed.ProviderCostUSD = &providerCost
	gotTypedPtr := workerUsageFromOutcome(map[string]any{"usage": &typed})
	if gotTypedPtr == nil || !reflect.DeepEqual(*gotTypedPtr, want) {
		t.Fatalf("typed pointer usage = %+v, want %+v", gotTypedPtr, want)
	}
	gotTypedPtr.InputTokens = 999
	if typed.InputTokens == 999 {
		t.Fatal("typed pointer usage was not cloned")
	}
	*gotTypedPtr.ProviderCostUSD = 999
	if typed.ProviderCostUSD == nil || *typed.ProviderCostUSD == 999 {
		t.Fatal("typed pointer provider cost was not deep-cloned")
	}

	// Reset the mutated clone value for the value case; typed itself is intact.
	gotTypedValue := workerUsageFromOutcome(map[string]any{"usage": want})
	if gotTypedValue == nil || !reflect.DeepEqual(*gotTypedValue, want) {
		t.Fatalf("typed value usage = %+v, want %+v", gotTypedValue, want)
	}
	*gotTypedValue.ProviderCostUSD = 888
	if want.ProviderCostUSD == nil || *want.ProviderCostUSD == 888 {
		t.Fatal("typed value provider cost was not deep-cloned")
	}

	raw, err := json.Marshal(map[string]any{"usage": want})
	if err != nil {
		t.Fatal(err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	gotJSON := workerUsageFromOutcome(decoded)
	if gotJSON == nil || !reflect.DeepEqual(*gotJSON, want) {
		t.Fatalf("JSON-decoded usage = %+v, want %+v", gotJSON, want)
	}
	if gotJSON.ProviderCostUSD == nil || *gotJSON.ProviderCostUSD != providerCost {
		t.Fatalf("JSON-decoded provider cost = %v, want %v", gotJSON.ProviderCostUSD, providerCost)
	}
	if gotJSON.CostUSD != want.CostUSD || gotJSON.EstimatedCostUSD != want.EstimatedCostUSD || !gotJSON.CostKnown || gotJSON.CostSource != want.CostSource || gotJSON.BilledTo != want.BilledTo || gotJSON.CacheReadTokens != want.CacheReadTokens || gotJSON.CacheWriteTokens != want.CacheWriteTokens || gotJSON.ThinkingTokens != want.ThinkingTokens {
		t.Fatalf("JSON-decoded cost fields = %+v, want %+v", gotJSON, want)
	}
}

func TestWorkerUsageFromOutcome_NilForms(t *testing.T) {
	var typedNil *agentcoord.WorkerUsage
	cases := map[string]map[string]any{
		"nil outcome":       nil,
		"missing usage":     {},
		"nil usage":         {"usage": nil},
		"typed nil pointer": {"usage": typedNil},
		"nil map":           {"usage": map[string]any(nil)},
		"wrong type":        {"usage": "10"},
	}
	for name, outcome := range cases {
		if got := workerUsageFromOutcome(outcome); got != nil {
			t.Errorf("%s: got %+v, want nil", name, got)
		}
	}
}
