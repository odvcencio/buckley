package main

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

func TestChildUsageTransport_WriteToPrecreatedFileAndUnset(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "usage.json")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(childUsagePathEnv, path)
	gotPath := takeChildUsagePath()
	if gotPath != path {
		t.Fatalf("path = %q, want %q", gotPath, path)
	}
	if _, present := os.LookupEnv(childUsagePathEnv); present {
		t.Fatal("child usage env remained set")
	}
	want := &agentcoord.WorkerUsage{InputTokens: 5, OutputTokens: 3, ModelRequests: 1, StreamRetries: 2, ToolCalls: 4, Missing: true}
	if err := writeChildUsage(path, want); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var got agentcoord.WorkerUsage
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	if got != *want {
		t.Fatalf("usage = %+v, want %+v", got, *want)
	}

	providerCost := 0.25
	wantCostFields := &agentcoord.WorkerUsage{
		InputTokens:      5,
		OutputTokens:     3,
		ModelRequests:    1,
		StreamRetries:    2,
		ToolCalls:        4,
		CacheReadTokens:  2,
		CacheWriteTokens: 1,
		ThinkingTokens:   3,
		CostUSD:          0.25,
		EstimatedCostUSD: 0.3,
		ProviderCostUSD:  &providerCost,
		CostKnown:        true,
		CostSource:       "provider",
		BilledTo:         "openrouter",
	}
	if err := writeChildUsage(path, wantCostFields); err != nil {
		t.Fatal(err)
	}
	data, err = os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var gotCost agentcoord.WorkerUsage
	if err := json.Unmarshal(data, &gotCost); err != nil {
		t.Fatal(err)
	}
	if wantCostFields.ProviderCostUSD != nil && !reflect.DeepEqual(gotCost, *wantCostFields) {
		t.Fatalf("cost usage = %+v, want %+v", gotCost, *wantCostFields)
	}
	if gotCost.ProviderCostUSD == nil || *gotCost.ProviderCostUSD != providerCost {
		t.Fatalf("provider cost = %v, want %v", gotCost.ProviderCostUSD, providerCost)
	}
}

func TestWriteChildUsage_RejectsSymlinkAndModes(t *testing.T) {
	dir := t.TempDir()
	usage := &agentcoord.WorkerUsage{ModelRequests: 1}
	if err := writeChildUsage(filepath.Join(dir, "missing"), usage); err == nil {
		t.Fatal("missing file unexpectedly accepted")
	}
	target := filepath.Join(dir, "target.json")
	if err := os.WriteFile(target, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(target, 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link.json")
	if err := os.Symlink(target, link); err == nil && writeChildUsage(link, usage) == nil {
		t.Fatal("symlink unexpectedly accepted")
	}
	openPath := filepath.Join(dir, "open.json")
	if err := os.WriteFile(openPath, []byte("keep-open"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(openPath, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := writeChildUsage(openPath, usage); err == nil {
		t.Fatal("group/world-readable file unexpectedly accepted")
	}
	if b, _ := os.ReadFile(openPath); string(b) != "keep-open" {
		t.Fatalf("rejected file was truncated: %q", b)
	}
	if b, _ := os.ReadFile(target); string(b) != "keep" {
		t.Fatalf("symlink target was truncated: %q", b)
	}
}

func TestChildUsageFromResult_MissingUsageNeverKnown(t *testing.T) {
	ptr := func(f float64) *float64 { return &f }

	usage := childUsageFromResult(nil, nil, "provider/model", 3)
	if !usage.Missing || usage.CostKnown || usage.CostSource != "unknown" || usage.StreamRetries != 3 || usage.ProviderCostUSD != nil {
		t.Fatalf("nil result usage = %+v, want missing unknown cost with 3 retries", usage)
	}

	// A result with no reported tokens is missing telemetry even when the
	// result carries provider/catalog cost figures.
	usage = childUsageFromResult(&agentloop.Result{
		Usage:   model.Usage{Cost: ptr(0.12)},
		CostUSD: 0.33,
	}, nil, "provider/model", 1)
	if !usage.Missing || usage.CostKnown || usage.CostSource != "unknown" || usage.CostUSD != 0 || usage.ProviderCostUSD != nil {
		t.Fatalf("zero-token usage = %+v, want missing unknown $0 cost", usage)
	}

	// BYOK fee-only ($0, no upstream cost) with tokens present falls through
	// to the catalog cost instead of masquerading as a known $0.
	usage = childUsageFromResult(&agentloop.Result{
		Usage:   model.Usage{PromptTokens: 10, CompletionTokens: 5, IsBYOK: true, Cost: ptr(0)},
		CostUSD: 0.33,
	}, nil, "openrouter/openai/gpt-test", 0)
	if usage.Missing || !usage.CostKnown || usage.CostSource != "catalog" || usage.CostUSD != 0.33 || usage.ProviderCostUSD != nil {
		t.Fatalf("byok fee-only usage = %+v, want known catalog $0.33", usage)
	}

	usage = childUsageFromResult(&agentloop.Result{
		Usage: model.Usage{
			PromptTokens: 10, CompletionTokens: 5, IsBYOK: true, Cost: ptr(0),
			CostDetails: &model.UsageCostDetails{UpstreamInferenceCost: 0.25},
		},
	}, nil, "openrouter/openai/gpt-test", 0)
	if usage.Missing || !usage.CostKnown || usage.CostSource != "provider" || usage.CostUSD != 0.25 || usage.ProviderCostUSD == nil || *usage.ProviderCostUSD != 0.25 {
		t.Fatalf("byok upstream usage = %+v, want known provider $0.25", usage)
	}

	usage = childUsageFromResult(&agentloop.Result{
		Usage: model.Usage{PromptTokens: 10, CompletionTokens: 5, Cost: ptr(0)},
	}, nil, "openrouter/test/model:free", 0)
	if usage.Missing || !usage.CostKnown || usage.CostSource != "provider" || usage.CostUSD != 0 || usage.ProviderCostUSD == nil || *usage.ProviderCostUSD != 0 {
		t.Fatalf("free usage = %+v, want known provider $0", usage)
	}
}
