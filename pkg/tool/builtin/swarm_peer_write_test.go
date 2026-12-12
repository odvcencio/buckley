package builtin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"sync/atomic"
	"testing"
)

const (
	patchA0 = "--- a/a.go\n+++ b/a.go\n@@ -1 +1 @@\n-oldA\n+newA0\n"
	patchA1 = "--- a/c.go\n+++ b/c.go\n@@ -1 +1 @@\n-oldC\n+newC1\n"
	patchB0 = "--- a/b.go\n+++ b/b.go\n@@ -1 +1 @@\n-oldB\n+newB0\n"
	patchB1 = "--- a/d.go\n+++ b/d.go\n@@ -1 +1 @@\n-oldD\n+newD1\n"
)

func writablePeerParams(mutate func([]map[string]any)) map[string]any {
	p := peerParams()
	p["economy"] = false
	wsRaw := p["workers"].([]any)
	ws := make([]map[string]any, len(wsRaw))
	for i, w := range wsRaw {
		m := w.(map[string]any)
		ws[i] = m
		m["allowed_tools"] = []any{"read_file", "edit_file"}
		m["resources"] = []any{fmt.Sprintf("%s.go::decl:Foo%d", string(rune('a'+i)), i)}
	}
	if mutate != nil {
		mutate(ws)
	}
	return p
}

func writablePeerRespond(peer string, fail bool) []byte {
	patch := patchA0 + patchA1
	if peer == "b" {
		patch = patchB0 + patchB1
	}
	var envelope map[string]any
	_ = json.Unmarshal(peerRespond(peer, nil), &envelope)
	envelope["data"].(map[string]any)["patch"] = patch
	if fail && peer == "b" {
		envelope["success"] = false
		envelope["error"] = "worker failed"
	}
	b, _ := json.Marshal(envelope)
	return b
}

func dispatchWritablePeers(t *testing.T, fail bool, transportErr bool, params map[string]any) (*Result, *atomic.Int32) {
	t.Helper()
	var calls atomic.Int32
	send := func(_ context.Context, peer string, raw []byte) ([]byte, error) {
		calls.Add(1)
		body := writablePeerRespond(peer, fail)
		if transportErr && peer == "b" {
			return body, errors.New("peer boom")
		}
		return body, nil
	}
	r, err := DispatchWritableSwarm(context.Background(), params, []string{"a", "b"}, send)
	if err != nil {
		t.Fatalf("dispatch writable: %v", err)
	}
	if r == nil {
		t.Fatal("nil result")
	}
	return r, &calls
}

func TestDispatchWritableSwarm_RetainsPatches(t *testing.T) {
	t.Setenv(DelegationDepthEnvVar, "0")
	for _, tc := range []struct {
		name              string
		failed, transport bool
	}{{"success", false, false}, {"partial", true, false}, {"transport", false, true}} {
		t.Run(tc.name, func(t *testing.T) {
			installDelegationGuardForTest(t)
			r, calls := dispatchWritablePeers(t, tc.failed, tc.transport, writablePeerParams(nil))
			if calls.Load() != 2 || r.Success == (tc.failed || tc.transport) {
				t.Fatalf("calls=%d result=%+v", calls.Load(), r)
			}
			patches, ok := CompactSwarmData(r.Data, false)["patches"].(map[string]string)
			if !ok || patches["a"] != patchA0+patchA1 || patches["b"] != patchB0+patchB1 {
				t.Fatalf("patches=%q", patches)
			}
		})
	}
}

func TestDispatchWritableSwarm_InvalidRejectedBeforeSend(t *testing.T) {
	t.Setenv(DelegationDepthEnvVar, "0")
	tests := []struct {
		name            string
		params          map[string]any
		defaultDispatch bool
	}{
		{name: "default rejects edit", defaultDispatch: true, params: writablePeerParams(func(ws []map[string]any) {
			ws[0]["allowed_tools"] = []any{"read_file", "edit_file"}
			ws[0]["resources"] = []any{"a.go::decl:Foo"}
		})},
		{name: "missing paths", params: writablePeerParams(func(ws []map[string]any) { ws[0]["resources"] = []any{} })},
		{name: "missing resources field", params: writablePeerParams(func(ws []map[string]any) { delete(ws[0], "resources") })},
		{name: "unsupported tools", params: writablePeerParams(func(ws []map[string]any) { ws[0]["allowed_tools"] = []any{"read_file", "edit_file", "bash"} })},
		{name: "parent traversal", params: writablePeerParams(func(ws []map[string]any) { ws[0]["resources"] = []any{"../evil.go::decl:Foo"} })},
		{name: "absolute path", params: writablePeerParams(func(ws []map[string]any) { ws[0]["resources"] = []any{"/tmp/evil.go::decl:Foo"} })},
		{name: "invalid entity", params: writablePeerParams(func(ws []map[string]any) { ws[0]["resources"] = []any{"a.go::bogus"} })},
		{name: "git path", params: writablePeerParams(func(ws []map[string]any) { ws[0]["resources"] = []any{".git/evil.go::decl:Foo"} })},
		{name: "duplicate same file different entity", params: writablePeerParams(func(ws []map[string]any) {
			ws[0]["resources"] = []any{"a.go::decl:Foo"}
			ws[1]["resources"] = []any{"a.go::decl:Bar"}
		})},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			installDelegationGuardForTest(t)
			var calls atomic.Int32
			send := func(_ context.Context, peer string, raw []byte) ([]byte, error) {
				calls.Add(1)
				return writablePeerRespond(peer, false), nil
			}
			var r *Result
			if tc.defaultDispatch {
				r, _ = DispatchSwarm(context.Background(), tc.params, []string{"a", "b"}, send)
			} else {
				r, _ = DispatchWritableSwarm(context.Background(), tc.params, []string{"a", "b"}, send)
			}
			if r == nil || r.Success || r.Error == "" {
				t.Fatal("expected rejection error")
			}
			if calls.Load() != 0 {
				t.Fatalf("send called %d times before validation", calls.Load())
			}
		})
	}
}
