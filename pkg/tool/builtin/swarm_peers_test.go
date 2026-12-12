package builtin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"m31labs.dev/buckley/pkg/agentcoord"
	"strings"
	"sync"
	"testing"
)

func peerParams() map[string]any {
	ws := swarmWorkers(4)
	for _, w := range ws {
		m := w.(map[string]any)
		m["allowed_tools"] = []any{}
		m["resources"] = []any{}
	}
	return map[string]any{"workers": ws, "economy": true, "max_concurrency": 3}
}

func peerRespond(peer string, mutate func(*[]map[string]any)) []byte {
	recs := []map[string]any{}
	for i := 0; i < 2; i++ {
		recs = append(recs, map[string]any{"index": i, "model": "m", "run_id": fmt.Sprintf("run-%s-%d", peer, i), "state": "completed", "answer": fmt.Sprintf("%s%d", peer, i), "usage": map[string]any{"input_tokens": 10}})
	}
	if mutate != nil {
		mutate(&recs)
	}
	b, _ := json.Marshal(map[string]any{"success": true, "data": map[string]any{"workers": recs}})
	return b
}

func dispatchPeers(t *testing.T, mutateA, mutateB func(*[]map[string]any), errPeer string, params map[string]any) (*Result, map[string]string) {
	t.Helper()
	var mu sync.Mutex
	seen := map[string]string{}
	send := func(_ context.Context, peer string, raw []byte) ([]byte, error) {
		mu.Lock()
		seen[peer] = string(raw)
		mu.Unlock()
		mut := mutateA
		if peer == "b" {
			mut = mutateB
		}
		body := peerRespond(peer, mut)
		if peer == errPeer {
			return body, errors.New("peer boom")
		}
		return body, nil
	}
	r, err := DispatchSwarm(context.Background(), params, []string{"a", "b"}, send)
	if err != nil {
		t.Fatalf("dispatch: %v", err)
	}
	return r, seen
}

func TestDispatchSwarm_PeersEconomyShardsAndUsage(t *testing.T) {
	installDelegationGuardForTest(t)
	t.Setenv(DelegationDepthEnvVar, "0")
	r, seen := dispatchPeers(t, nil, nil, "", peerParams())
	for _, want := range []string{"w0", "w2"} {
		if !strings.Contains(seen["a"], want) {
			t.Fatalf("peer a payload missing %s: %s", want, seen["a"])
		}
	}
	for _, want := range []string{"w1", "w3"} {
		if !strings.Contains(seen["b"], want) {
			t.Fatalf("peer b payload missing %s: %s", want, seen["b"])
		}
	}
	if strings.Contains(seen["a"], "w1") || strings.Contains(seen["b"], "w0") {
		t.Fatalf("shard leak a=%s b=%s", seen["a"], seen["b"])
	}
	if !strings.Contains(seen["a"], `"max_concurrency":2`) || !strings.Contains(seen["b"], `"max_concurrency":1`) {
		t.Fatalf("concurrency a=%s b=%s", seen["a"], seen["b"])
	}
	if !r.Success {
		t.Fatalf("result failed: %+v", r)
	}
	recs, ok := r.Data["workers"].([]swarmRecord)
	if !ok || len(recs) != 4 {
		t.Fatalf("workers %T %+v", r.Data["workers"], r.Data["workers"])
	}
	wantPeer := []string{"a", "b", "a", "b"}
	seenRuns := map[string]bool{}
	for i, rec := range recs {
		if rec.Index != i || rec.Peer != wantPeer[i] || rec.Model != "m" || rec.State != "completed" || rec.Answer != fmt.Sprintf("%s%d", wantPeer[i], i/2) || rec.RunID == "" || seenRuns[rec.RunID] || rec.Usage == nil || rec.Usage.InputTokens != 10 {
			t.Fatalf("rec[%d]=%+v", i, rec)
		}
		seenRuns[rec.RunID] = true
	}
	if got := r.Data["usage"].(agentcoord.WorkerUsage).InputTokens; got != 40 {
		t.Fatalf("usage input_tokens=%d want 40 (%T %+v)", got, r.Data["usage"], r.Data["usage"])
	}
}

func TestDispatchSwarm_PeerErrorRetainsAnswers(t *testing.T) {
	installDelegationGuardForTest(t)
	t.Setenv(DelegationDepthEnvVar, "0")
	r, _ := dispatchPeers(t, nil, nil, "b", peerParams())
	if r.Success {
		t.Fatalf("expected failure, got %+v", r)
	}
	recs := r.Data["workers"].([]swarmRecord)
	if len(recs) != 4 || recs[1].Answer != "b0" || recs[3].Answer != "b1" {
		t.Fatalf("records %+v", recs)
	}
}

func TestDispatchSwarm_InvalidPeerResponsesAndParams(t *testing.T) {
	installDelegationGuardForTest(t)
	t.Setenv(DelegationDepthEnvVar, "0")
	cases := []struct {
		name string
		mut  func(*[]map[string]any)
		prep func(map[string]any)
	}{
		{"missing index", func(rs *[]map[string]any) { delete((*rs)[0], "index") }, nil},
		{"duplicate index", func(rs *[]map[string]any) { (*rs)[1]["index"] = 0 }, nil},
		{"ungranted tool", nil, func(p map[string]any) { p["workers"].([]any)[0].(map[string]any)["allowed_tools"] = []any{"bash"} }},
		{"resources", nil, func(p map[string]any) { p["workers"].([]any)[0].(map[string]any)["resources"] = []any{"x"} }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			installDelegationGuardForTest(t)
			t.Setenv(DelegationDepthEnvVar, "0")
			p := peerParams()
			if tc.prep != nil {
				p["economy"] = false
				tc.prep(p)
			}
			r, sent := dispatchPeers(t, tc.mut, tc.mut, "", p)
			if tc.prep != nil && len(sent) > 0 {
				t.Fatal("invalid request reached a peer")
			}
			if r.Success {
				t.Fatalf("expected failure, got %+v", r)
			}
		})
	}
}
