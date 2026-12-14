package builtin

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"

	"m31labs.dev/buckley/pkg/agentcoord"
	pkgeusocia "m31labs.dev/buckley/pkg/eusocia"
)

func TestDispatchPeerWorkers_BalancedUnevenWorkers(t *testing.T) {
	large := strings.Repeat("x", 5000)
	params := map[string]any{"workers": []any{
		map[string]any{"initial_task": "a"},
		map[string]any{"initial_task": large},
		map[string]any{"initial_task": "b"},
	}}
	workers := []swarmWorker{
		{index: 0, model: "m", allowedTools: []string{}},
		{index: 1, model: "m", allowedTools: []string{}},
		{index: 2, model: "m", allowedTools: []string{}},
	}
	var mu sync.Mutex
	captured := map[string][]string{}
	send := func(_ context.Context, peer string, payload []byte) ([]byte, error) {
		compiled, err := pkgeusocia.CompileSwarm("peer.eus", payload, pkgeusocia.CompileOptions{})
		if err != nil {
			return nil, err
		}
		rawWorkers, _ := compiled.Params["workers"].([]any)
		results := make([]map[string]any, len(rawWorkers))
		mu.Lock()
		defer mu.Unlock()
		for i, rw := range rawWorkers {
			w, _ := rw.(map[string]any)
			task, _ := w["initial_task"].(string)
			captured[peer] = append(captured[peer], task)
			results[i] = map[string]any{"index": i, "model": "m", "state": string(agentcoord.RunCompleted), "run_id": fmt.Sprintf("run-%s-%d", peer, i)}
		}
		data, err := json.Marshal(map[string]any{"success": true, "data": map[string]any{"workers": results}})
		return data, err
	}
	res := dispatchPeerWorkers(WithSwarmBalancing(context.Background()), params, workers, 2, []string{"p0", "p1"}, send, false)
	if res == nil || !res.Success {
		t.Fatalf("result: %+v", res)
	}
	if len(captured["p0"]) != 1 || captured["p0"][0] != large {
		t.Fatalf("p0 workers = %v, want only large worker", captured["p0"])
	}
	if len(captured["p1"]) != 2 || captured["p1"][0] != "a" || captured["p1"][1] != "b" {
		t.Fatalf("p1 workers = %v, want [a b]", captured["p1"])
	}
}
