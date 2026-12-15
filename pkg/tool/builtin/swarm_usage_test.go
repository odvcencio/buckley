package builtin

import (
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"testing"

	"m31labs.dev/buckley/pkg/agentcoord"
)

func TestSwarmUsage_SumsAndMapsFromResult(t *testing.T) {
	var rec swarmRecord
	rec.applyRun(agentcoord.Run{ID: "r1", State: agentcoord.RunCompleted, Result: agentcoord.Result{Summary: "ok", Usage: &agentcoord.WorkerUsage{InputTokens: 10, OutputTokens: 5, ModelRequests: 2, StreamRetries: 1, ToolCalls: 3}}})
	if rec.Usage == nil || rec.Usage.InputTokens != 10 || rec.Usage.ToolCalls != 3 {
		t.Fatalf("usage not mapped: %+v", rec.Usage)
	}
	rec2 := swarmRecord{Index: 1, Usage: &agentcoord.WorkerUsage{InputTokens: 7, OutputTokens: 3, ModelRequests: 1, ToolCalls: 2, Estimated: true}}
	res := swarmResult([]swarmRecord{rec, rec2}, "")
	u, ok := res.Data["usage"].(agentcoord.WorkerUsage)
	if !ok || u.InputTokens != 17 || u.OutputTokens != 8 || u.ModelRequests != 3 || u.StreamRetries != 1 || u.ToolCalls != 5 || u.Missing || !u.Estimated {
		t.Fatalf("bad summed usage: %+v ok=%v", res.Data["usage"], ok)
	}
	b, err := json.Marshal(u)
	if err != nil {
		t.Fatal(err)
	}
	if string(b) == "" {
		t.Fatal("empty json")
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"input_tokens", "output_tokens", "model_requests", "stream_retries", "tool_calls", "estimated", "missing"} {
		if _, ok := m[k]; !ok {
			t.Fatalf("missing json key %s in %s", k, b)
		}
	}
}

func TestSwarmUsage_MissingWhenRecordLacksUsage(t *testing.T) {
	res := swarmResult([]swarmRecord{{Index: 0, Usage: &agentcoord.WorkerUsage{InputTokens: 4}}, {Index: 1}}, "")
	u, ok := res.Data["usage"].(agentcoord.WorkerUsage)
	if !ok || !u.Missing || u.InputTokens != 4 {
		t.Fatalf("expected missing summed usage, got %+v ok=%v", res.Data["usage"], ok)
	}
}

func TestSwarmUsage_CostAggregation(t *testing.T) {
	p1 := 0.12
	p2 := 0.23
	u1 := &agentcoord.WorkerUsage{InputTokens: 10, CostUSD: 0.123456, EstimatedCostUSD: 0.1, ProviderCostUSD: &p1, CostKnown: true, CostSource: "provider", BilledTo: "team-a"}
	u2 := &agentcoord.WorkerUsage{InputTokens: 7, CostUSD: 0.234567, EstimatedCostUSD: 0.2, ProviderCostUSD: &p2, CostKnown: true, CostSource: "provider", BilledTo: "team-a"}
	recs := []swarmRecord{
		{Index: 0, ID: "w0", Model: "m1", Attempts: 1, Usage: u1},
		{Index: 1, ID: "w1", Model: "m2", Attempts: 2, Usage: u2},
	}
	res := swarmResult(recs, "")
	usage, ok := res.Data["usage"].(agentcoord.WorkerUsage)
	if !ok {
		t.Fatalf("usage type %T", res.Data["usage"])
	}
	wantTotal := u1.CostUSD + u2.CostUSD
	if math.Abs(usage.CostUSD-wantTotal) > 1e-9 {
		t.Fatalf("usage cost = %v, want %v", usage.CostUSD, wantTotal)
	}
	cost, ok := res.Data["cost"].(SwarmCostSummary)
	if !ok {
		t.Fatalf("cost type %T val=%+v", res.Data["cost"], res.Data["cost"])
	}
	if math.Abs(cost.TotalCostUSD-wantTotal) > 1e-9 {
		t.Fatalf("total_cost_usd = %v, want %v (%+v)", cost.TotalCostUSD, wantTotal, cost)
	}
	if math.Abs(cost.TotalEstimatedCostUSD-(u1.EstimatedCostUSD+u2.EstimatedCostUSD)) > 1e-9 {
		t.Fatalf("total estimated = %v", cost.TotalEstimatedCostUSD)
	}
	if !cost.CostKnown {
		t.Fatalf("expected cost known, got %+v", cost)
	}
	if cost.TotalProviderCostUSD == nil || math.Abs(*cost.TotalProviderCostUSD-(p1+p2)) > 1e-9 {
		t.Fatalf("total provider cost = %v, want %v", cost.TotalProviderCostUSD, p1+p2)
	}
	if len(cost.Workers) != 2 {
		t.Fatalf("workers len %d", len(cost.Workers))
	}
	if cost.Workers[0].Index != 0 || cost.Workers[0].ID != "w0" || cost.Workers[0].Model != "m1" || cost.Workers[0].Attempts != 1 || math.Abs(cost.Workers[0].CostUSD-u1.CostUSD) > 1e-12 || !cost.Workers[0].CostKnown || cost.Workers[0].CostSource != "provider" {
		t.Fatalf("worker0 cost summary %+v", cost.Workers[0])
	}
	if cost.Workers[1].Attempts != 2 || math.Abs(cost.Workers[1].CostUSD-u2.CostUSD) > 1e-12 {
		t.Fatalf("worker1 cost summary %+v", cost.Workers[1])
	}
	if cost.Workers[0].ProviderCostUSD == nil || *cost.Workers[0].ProviderCostUSD != p1 || cost.Workers[0].ProviderCostUSD == u1.ProviderCostUSD {
		t.Fatalf("provider cost not cloned: %v vs %v", cost.Workers[0].ProviderCostUSD, u1.ProviderCostUSD)
	}
	wantSummary := fmt.Sprintf("swarm completed (%d workers, $%.6f)", len(recs), wantTotal)
	if res.DisplayData["summary"] != wantSummary {
		t.Fatalf("summary = %q, want %q", res.DisplayData["summary"], wantSummary)
	}
	cb, err := json.Marshal(cost)
	if err != nil {
		t.Fatal(err)
	}
	var cm map[string]any
	if err := json.Unmarshal(cb, &cm); err != nil {
		t.Fatal(err)
	}
	if _, ok := cm["total_cost_usd"]; !ok {
		t.Fatalf("cost json missing total_cost_usd: %s", cb)
	}
	// Brief compaction includes per-worker cost.
	compact := CompactSwarmData(res.Data, true)
	briefWorkers, ok := compact["workers"].([]map[string]any)
	if !ok || len(briefWorkers) != 2 {
		t.Fatalf("brief workers %T %+v", compact["workers"], compact["workers"])
	}
	if got, ok := briefWorkers[0]["cost_usd"].(float64); !ok || math.Abs(got-u1.CostUSD) > 1e-12 {
		t.Fatalf("brief cost_usd = %v ok=%v", briefWorkers[0]["cost_usd"], ok)
	}
}

func TestSwarmUsage_RetryHistoryNoDoubleCount(t *testing.T) {
	u1 := &agentcoord.WorkerUsage{InputTokens: 10, CostUSD: 0.11, CostKnown: true, CostSource: "provider"}
	u2 := &agentcoord.WorkerUsage{InputTokens: 5, CostUSD: 0.22, CostKnown: true, CostSource: "provider"}
	rec := swarmRecord{Index: 0, ID: "w0", Model: "m1", Attempts: 2, RetryHistory: []swarmAttemptRecord{{Attempt: 1, Usage: u1}}}
	rec.applyRun(agentcoord.Run{ID: "r2", State: agentcoord.RunCompleted, Result: agentcoord.Result{Summary: "ok", Usage: u2}})
	if rec.Usage == nil {
		t.Fatal("rec usage nil after applyRun")
	}
	if math.Abs(rec.Usage.CostUSD-(u1.CostUSD+u2.CostUSD)) > 1e-9 {
		t.Fatalf("cumulative cost = %v, want %v", rec.Usage.CostUSD, u1.CostUSD+u2.CostUSD)
	}
	if rec.Usage.InputTokens != 15 {
		t.Fatalf("cumulative input tokens = %d, want 15", rec.Usage.InputTokens)
	}
	if len(rec.RetryHistory) != 1 || rec.RetryHistory[0].Usage == nil || math.Abs(rec.RetryHistory[0].Usage.CostUSD-u1.CostUSD) > 1e-12 {
		t.Fatalf("retry history mutated: %+v", rec.RetryHistory)
	}
	res := swarmResult([]swarmRecord{rec}, "")
	cost, ok := res.Data["cost"].(SwarmCostSummary)
	if !ok {
		t.Fatalf("cost type %T", res.Data["cost"])
	}
	if math.Abs(cost.TotalCostUSD-(u1.CostUSD+u2.CostUSD)) > 1e-9 {
		t.Fatalf("total_cost_usd = %v, want %v (double counting?)", cost.TotalCostUSD, u1.CostUSD+u2.CostUSD)
	}
	if len(cost.Workers) != 1 || math.Abs(cost.Workers[0].CostUSD-(u1.CostUSD+u2.CostUSD)) > 1e-9 {
		t.Fatalf("worker cost %+v", cost.Workers)
	}
}

func TestSwarmUsage_FreeZeroCostKnown(t *testing.T) {
	u := &agentcoord.WorkerUsage{InputTokens: 3, CostUSD: 0, CostKnown: true, CostSource: ":free"}
	rec := swarmRecord{Index: 0, ID: "w0", Model: "some:model:free", Attempts: 1, Usage: u}
	res := swarmResult([]swarmRecord{rec}, "")
	cost, ok := res.Data["cost"].(SwarmCostSummary)
	if !ok {
		t.Fatalf("cost type %T", res.Data["cost"])
	}
	if cost.TotalCostUSD != 0 || !cost.CostKnown {
		t.Fatalf("free cost = %+v, want $0 known", cost)
	}
	if len(cost.Workers) != 1 || !cost.Workers[0].CostKnown || cost.Workers[0].CostUSD != 0 {
		t.Fatalf("free worker cost %+v", cost.Workers)
	}
	summary, _ := res.DisplayData["summary"].(string)
	if !strings.Contains(summary, "$0.000000") {
		t.Fatalf("summary %q should contain $0.000000", summary)
	}
}

func TestSwarmUsage_MixedCostSource(t *testing.T) {
	p := 0.1
	uProv := &agentcoord.WorkerUsage{CostUSD: 0.1, ProviderCostUSD: &p, CostKnown: true, CostSource: "provider"}
	uCat := &agentcoord.WorkerUsage{CostUSD: 0.2, EstimatedCostUSD: 0.2, CostKnown: true, CostSource: "catalog"}
	recs := []swarmRecord{{Index: 0, Usage: uProv}, {Index: 1, Usage: uCat}}
	res := swarmResult(recs, "")
	cost, ok := res.Data["cost"].(SwarmCostSummary)
	if !ok {
		t.Fatalf("cost type %T", res.Data["cost"])
	}
	if cost.CostSource != "mixed" {
		t.Fatalf("cost source = %q, want mixed (%+v)", cost.CostSource, cost)
	}
	if math.Abs(cost.TotalCostUSD-0.3) > 1e-9 {
		t.Fatalf("total = %v, want 0.3", cost.TotalCostUSD)
	}
	if len(cost.Workers) != 2 || cost.Workers[0].CostSource != "provider" || cost.Workers[1].CostSource != "catalog" {
		t.Fatalf("worker sources %+v", cost.Workers)
	}
}

func TestSwarmUsage_PartialUnknownCost(t *testing.T) {
	u := &agentcoord.WorkerUsage{InputTokens: 4, CostUSD: 0.1, CostKnown: true, CostSource: "provider"}
	recs := []swarmRecord{{Index: 0, ID: "w0", Usage: u}, {Index: 1, ID: "w1"}}
	res := swarmResult(recs, "")
	cost, ok := res.Data["cost"].(SwarmCostSummary)
	if !ok {
		t.Fatalf("cost type %T", res.Data["cost"])
	}
	if cost.CostKnown {
		t.Fatalf("expected partial cost unknown, got %+v", cost)
	}
	if len(cost.Workers) != 2 || cost.Workers[1].CostSource != "unknown" || cost.Workers[1].CostUSD != 0 || cost.Workers[1].CostKnown {
		t.Fatalf("unknown worker cost %+v", cost.Workers)
	}

	res2 := swarmResult([]swarmRecord{{Index: 0, Usage: &agentcoord.WorkerUsage{CostKnown: false}}}, "")
	cost2, ok := res2.Data["cost"].(SwarmCostSummary)
	if !ok || cost2.CostKnown {
		t.Fatalf("expected unknown cost2 %+v ok=%v", res2.Data["cost"], ok)
	}
	if len(cost2.Workers) != 1 || cost2.Workers[0].CostSource != "unknown" {
		t.Fatalf("cost2 workers %+v", cost2.Workers)
	}
	if s, _ := res2.DisplayData["summary"].(string); strings.Contains(s, "$") {
		t.Fatalf("unknown zero-cost summary should not contain $: %q", s)
	}
}

func TestSwarmUsage_CompactBriefAnyWorkersIncludesCost(t *testing.T) {
	data := map[string]any{
		"workers": []any{
			map[string]any{"index": 0, "state": "completed", "run_id": "r1", "usage": map[string]any{"cost_usd": 0.5, "cost_known": true}},
			map[string]any{"index": 1, "state": "completed", "run_id": "r2", "usage": &agentcoord.WorkerUsage{CostUSD: 0.25, CostKnown: true}},
		},
	}
	out := CompactSwarmData(data, true)
	workers, ok := out["workers"].([]map[string]any)
	if !ok || len(workers) != 2 {
		t.Fatalf("brief any workers %T %+v", out["workers"], out["workers"])
	}
	if got, ok := workers[0]["cost_usd"].(float64); !ok || math.Abs(got-0.5) > 1e-12 {
		t.Fatalf("any brief cost_usd[0] = %v ok=%v", workers[0]["cost_usd"], ok)
	}
	if got, ok := workers[1]["cost_usd"].(float64); !ok || math.Abs(got-0.25) > 1e-12 {
		t.Fatalf("any brief cost_usd[1] = %v ok=%v", workers[1]["cost_usd"], ok)
	}
}

func TestSwarmUsage_SpeculativeRaceMergesLoserCost(t *testing.T) {
	winner := &agentcoord.WorkerUsage{InputTokens: 100, OutputTokens: 20, CostUSD: 0.0020, CostKnown: true, CostSource: "provider"}
	loser := &agentcoord.WorkerUsage{InputTokens: 50, OutputTokens: 10, CostUSD: 0.0010, CostKnown: true, CostSource: "provider"}
	merged := mergeSpeculativeRaceUsage(winner, []*agentcoord.WorkerUsage{winner, loser})
	if merged == nil || merged.InputTokens != 150 || merged.OutputTokens != 30 {
		t.Fatalf("merged tokens = %+v, want 150/30", merged)
	}
	if math.Abs(merged.CostUSD-0.0030) > 1e-9 || !merged.CostKnown {
		t.Fatalf("merged cost = %+v, want 0.0030 known=true", merged)
	}
}
