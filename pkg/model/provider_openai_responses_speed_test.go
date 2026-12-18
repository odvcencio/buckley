package model

import (
	"encoding/json"
	"fmt"
	"testing"
)

func TestOpenAIContinuationItemsPreserveOpaqueHistory(t *testing.T) {
	original := []json.RawMessage{
		json.RawMessage(`{"type":"reasoning","id":"r1","encrypted_content":"opaque"}`),
		json.RawMessage(`{"type":"message","role":"assistant","content":"hello"}`),
	}
	encoded, err := json.Marshal(openAIContinuationState{Version: openAIContinuationVersion, Items: original})
	if err != nil {
		t.Fatal(err)
	}
	state, err := decodeOpenAIContinuation(encoded)
	if err != nil {
		t.Fatal(err)
	}
	input := append(state.Items, json.RawMessage(`{"type":"message","role":"user","content":"next"}`))
	output := []json.RawMessage{json.RawMessage(`{"type":"reasoning","encrypted_content":"next opaque"}`)}
	items := make([]json.RawMessage, 0, len(input)+len(output))
	items = append(items, input...)
	items = append(items, output...)
	got, err := json.Marshal(openAIContinuationState{Version: openAIContinuationVersion, Items: items})
	if err != nil {
		t.Fatal(err)
	}
	var roundTrip openAIContinuationState
	if err := json.Unmarshal(got, &roundTrip); err != nil {
		t.Fatal(err)
	}
	if len(roundTrip.Items) != 4 || string(roundTrip.Items[0]) != string(original[0]) || string(roundTrip.Items[3]) != string(output[0]) {
		t.Fatalf("opaque history changed: %s", got)
	}
	if string(original[0]) != `{"type":"reasoning","id":"r1","encrypted_content":"opaque"}` || len(original) != 2 {
		t.Fatalf("caller history was changed: %#v", original)
	}
}

func TestOpenAIContinuationEmptyItems(t *testing.T) {
	encoded, err := json.Marshal(openAIContinuationState{Version: openAIContinuationVersion, Items: []json.RawMessage{}})
	if err != nil {
		t.Fatal(err)
	}
	state, err := decodeOpenAIContinuation(encoded)
	if err != nil {
		t.Fatal(err)
	}
	if len(state.Items) != 0 {
		t.Fatalf("expected empty history, got %d items", len(state.Items))
	}
}

func BenchmarkOpenAIContinuationLongHistory(b *testing.B) {
	items := make([]json.RawMessage, 4096)
	for i := range items {
		items[i] = json.RawMessage(fmt.Sprintf(`{"type":"reasoning","id":"%d","encrypted_content":"opaque"}`, i))
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		combined := append(items, json.RawMessage(`{"type":"message","role":"user","content":"next"}`))
		stateItems := make([]json.RawMessage, 0, len(combined)+1)
		stateItems = append(stateItems, combined...)
		stateItems = append(stateItems, json.RawMessage(`{"type":"reasoning","encrypted_content":"reply"}`))
		if _, err := json.Marshal(openAIContinuationState{Version: openAIContinuationVersion, Items: stateItems}); err != nil {
			b.Fatal(err)
		}
	}
}
