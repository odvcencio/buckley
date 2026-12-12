package builtin

import (
	"encoding/json"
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
