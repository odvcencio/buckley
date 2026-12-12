package conversation

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"m31labs.dev/buckley/pkg/model"
)

func TestCompactToBudgetCached_MatchesUncachedRepeatedAndTinyLimits(t *testing.T) {
	body, err := json.Marshal(map[string]any{"path": "src/file.go", "content": strings.Repeat("x", 8192)})
	if err != nil {
		t.Fatal(err)
	}
	makeMsgs := func() []model.Message {
		msgs := []model.Message{{Role: "user", Content: "task"}}
		for i := 0; i < 6; i++ {
			id := fmt.Sprint(i)
			msgs = append(msgs, model.Message{Role: "assistant", Reasoning: "signed-reasoning", ToolCalls: []model.ToolCall{{ID: id, Function: model.FunctionCall{Name: "write_file", Arguments: string(body)}}}})
			msgs = append(msgs, model.Message{Role: "tool", ToolCallID: id, Name: "write_file", Content: "ok"})
		}
		msgs = append(msgs, model.Message{Role: "user", Content: "tail"}, model.Message{Role: "assistant", Content: "done"})
		return msgs
	}
	opts := DefaultEfficientContextOptions()
	opts.MaxBytes = 1024
	protected := map[int]bool{}
	cache := make(toolArgumentCache)
	for round := 0; round < 3; round++ {
		want := compactToBudget(makeMsgs(), opts, protected, 0)
		got := compactToBudgetCached(makeMsgs(), opts, protected, 0, cache)
		if !reflect.DeepEqual(want, got) {
			t.Fatalf("round %d cached mismatch:\nwant %#v\ngot  %#v", round, want, got)
		}
		// Second pass with tiny limit exercises the 192-byte path via same cache map.
		opts2 := opts
		opts2.OldToolArgumentBytes = 64
		want2 := compactToBudget(makeMsgs(), opts2, protected, 0)
		got2 := compactToBudgetCached(makeMsgs(), opts2, protected, 0, cache)
		if !reflect.DeepEqual(want2, got2) {
			t.Fatalf("round %d tiny-limit mismatch", round)
		}
	}
	if len(cache) == 0 {
		t.Fatal("expected large arguments to be cached")
	}
	for key := range cache {
		if len(key.arguments) <= 4096 {
			t.Fatalf("cached small argument: %d bytes", len(key.arguments))
		}
	}
	// Pack path: cached internal calls must match plain compactToBudget result shape for first squeeze.
	popts := DefaultEfficientContextOptions()
	popts.MaxBytes = 2048
	projected, _ := packProjectionToRequestBudget(makeMsgs(), 4096, 0, popts)
	if len(projected) == 0 {
		t.Fatal("pack returned empty")
	}
	// Small arguments are never cached.
	smallCache := make(toolArgumentCache)
	_ = compactToolArgumentsCached(`{"path":"a.go"}`, 8, smallCache)
	if len(smallCache) != 0 {
		t.Fatalf("small argument cached: %v", smallCache)
	}
	// Direct helper equality.
	if a, b := compactToolArguments(string(body), 512), compactToolArgumentsCached(string(body), 512, cache); a != b {
		t.Fatalf("helper mismatch")
	}
}
