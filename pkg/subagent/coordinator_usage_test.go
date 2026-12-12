package subagent

import (
	"encoding/json"
	"testing"

	"m31labs.dev/buckley/pkg/agentcoord"
)

func TestWorkerUsageFromOutcome_TypedInMemoryAndJSONDecoded(t *testing.T) {
	want := agentcoord.WorkerUsage{InputTokens: 10, OutputTokens: 5, ModelRequests: 2, StreamRetries: 1, ToolCalls: 3, Estimated: true}

	typed := want
	gotTypedPtr := workerUsageFromOutcome(map[string]any{"usage": &typed})
	if gotTypedPtr == nil || *gotTypedPtr != want {
		t.Fatalf("typed pointer usage = %+v, want %+v", gotTypedPtr, want)
	}
	gotTypedPtr.InputTokens = 999
	if typed.InputTokens == 999 {
		t.Fatal("typed pointer usage was not cloned")
	}

	gotTypedValue := workerUsageFromOutcome(map[string]any{"usage": want})
	if gotTypedValue == nil || *gotTypedValue != want {
		t.Fatalf("typed value usage = %+v, want %+v", gotTypedValue, want)
	}

	raw, err := json.Marshal(map[string]any{"usage": want})
	if err != nil {
		t.Fatal(err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	gotJSON := workerUsageFromOutcome(decoded)
	if gotJSON == nil || *gotJSON != want {
		t.Fatalf("JSON-decoded usage = %+v, want %+v", gotJSON, want)
	}
}

func TestWorkerUsageFromOutcome_NilForms(t *testing.T) {
	var typedNil *agentcoord.WorkerUsage
	cases := map[string]map[string]any{
		"nil outcome":       nil,
		"missing usage":     {},
		"nil usage":         {"usage": nil},
		"typed nil pointer": {"usage": typedNil},
		"nil map":           {"usage": map[string]any(nil)},
		"wrong type":        {"usage": "10"},
	}
	for name, outcome := range cases {
		if got := workerUsageFromOutcome(outcome); got != nil {
			t.Errorf("%s: got %+v, want nil", name, got)
		}
	}
}
