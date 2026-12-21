package builtin

import (
	"reflect"
	"testing"
)

func TestRankPeersForWorkerFiltersUnavailablePeers(t *testing.T) {
	peers := []PeerCapability{
		{Address: "healthy"},
		{Address: " "},
		{Address: "error", ErrorRate: 0.5},
		{Address: "saturated", MaxConcurrency: 2, Active: 2},
		{Address: "available", MaxConcurrency: 2, Active: 1},
	}

	got := RankPeersForWorker(peers, "", false)
	if len(got) != 2 || got[0].Address != "healthy" || got[1].Address != "available" {
		t.Fatalf("RankPeersForWorker() = %#v, want healthy and available", got)
	}
}

func TestRankPeersForWorkerMatchesModelsCaseInsensitively(t *testing.T) {
	peers := []PeerCapability{
		{Address: "wrong", Models: []string{"gpt-4"}},
		{Address: "match", Models: []string{"Claude-3"}},
		{Address: "unrestricted"},
	}

	got := RankPeersForWorker(peers, "claude-3", false)
	if len(got) != 2 || got[0].Address != "match" || got[1].Address != "unrestricted" {
		t.Fatalf("RankPeersForWorker() = %#v, want match and unrestricted", got)
	}
}

func TestRankPeersForWorkerPrefersLocalForReadOnlyAndLocalModels(t *testing.T) {
	peers := []PeerCapability{
		{Address: "remote", MaxConcurrency: 2, Active: 0},
		{Address: "local", LocalFree: true, MaxConcurrency: 2, Active: 1},
	}

	for _, tc := range []struct {
		name       string
		model      string
		readOnly   bool
		wantFirst  string
	}{
		{name: "recon", readOnly: true, wantFirst: "local"},
		{name: "ollama", model: "OLLAMA/llama3", wantFirst: "local"},
		{name: "openai compatible", model: "OpenAI_Compatible/model", wantFirst: "local"},
		{name: "other model", model: "anthropic/claude", wantFirst: "remote"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := RankPeersForWorker(peers, tc.model, tc.readOnly)
			if got[0].Address != tc.wantFirst {
				t.Fatalf("first peer = %q, want %q", got[0].Address, tc.wantFirst)
			}
		})
	}
}

func TestRankPeersForWorkerSortsUtilizationLatencyErrorAndAddress(t *testing.T) {
	peers := []PeerCapability{
		{Address: "z-error", MaxConcurrency: 10, Active: 2, AvgLatencyMS: 30, ErrorRate: 0.2},
		{Address: "b-latency", MaxConcurrency: 10, Active: 2, AvgLatencyMS: 20},
		{Address: "a-latency", MaxConcurrency: 10, Active: 2, AvgLatencyMS: 20},
		{Address: "utilization", MaxConcurrency: 10, Active: 1, AvgLatencyMS: 999},
		{Address: "a-error", MaxConcurrency: 10, Active: 2, AvgLatencyMS: 30, ErrorRate: 0.1},
	}
	original := append([]PeerCapability(nil), peers...)

	got := RankPeersForWorker(peers, "", false)
	var addresses []string
	for _, peer := range got {
		addresses = append(addresses, peer.Address)
	}
	want := []string{"utilization", "a-latency", "b-latency", "a-error", "z-error"}
	if !reflect.DeepEqual(addresses, want) {
		t.Fatalf("peer order = %v, want %v", addresses, want)
	}
	if !reflect.DeepEqual(peers, original) {
		t.Fatalf("input peers mutated: got %#v, want %#v", peers, original)
	}
}

func TestRankPeersForWorkerReturnsAllocatedEmptySlice(t *testing.T) {
	got := RankPeersForWorker(nil, "", false)
	if got == nil {
		t.Fatal("RankPeersForWorker(nil) returned nil, want an allocated empty slice")
	}
}
