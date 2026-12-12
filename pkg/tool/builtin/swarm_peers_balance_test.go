package builtin

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"

	"m31labs.dev/buckley/pkg/agentcoord"
)

func TestDispatchPeerWorkers_BalancedUnevenWorkers(t *testing.T) {
	large := strings.Repeat("x", 5000)
	params := map[string]any{"workers": []any{
		map[string]any{"prompt": "a"},
		map[string]any{"prompt": large},
		map[string]any{"prompt": "b"},
	}}
	workers := []swarmWorker{
		{index: 0, model: "m", allowedTools: []string{}},
		{index: 1, model: "m", allowedTools: []string{}},
		{index: 2, model: "m", allowedTools: []string{}},
	}
	var mu sync.Mutex
	captured := map[string][]string{}
	send := func(_ context.Context, peer string, payload []byte) ([]byte, error) {
		var decoded struct {
			Workers []struct {
				Prompt string `json:"prompt"`
			} `json:"workers"`
		}
		if err := json.Unmarshal(payload, &decoded); err != nil {
			return nil, err
		}
		results := make([]map[string]any, len(decoded.Workers))
		mu.Lock()
		defer mu.Unlock()
		for i, w := range decoded.Workers {
			captured[peer] = append(captured[peer], w.Prompt)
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
