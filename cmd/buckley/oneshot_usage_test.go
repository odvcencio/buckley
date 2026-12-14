package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"m31labs.dev/buckley/pkg/agentcoord"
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
