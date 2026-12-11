package durability

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestTurnResponse_ModelRequestCountLegacyAndMeasured(t *testing.T) {
	t.Parallel()
	var legacy TurnResponse
	if err := json.Unmarshal([]byte(`{"kind":"verify","rounds":3}`), &legacy); err != nil {
		t.Fatalf("unmarshal legacy: %v", err)
	}
	if legacy.ModelRequestCount() != 3 {
		t.Fatalf("legacy ModelRequestCount() = %d, want 3", legacy.ModelRequestCount())
	}
	encoded, err := json.Marshal(legacy)
	if err != nil {
		t.Fatalf("marshal legacy: %v", err)
	}
	if strings.Contains(string(encoded), "model_requests") {
		t.Fatalf("legacy marshal = %s, must omit model_requests", encoded)
	}
	var measured TurnResponse
	if err := json.Unmarshal([]byte(`{"kind":"verify","rounds":3,"model_requests":0}`), &measured); err != nil {
		t.Fatalf("unmarshal measured: %v", err)
	}
	if measured.ModelRequests == nil || *measured.ModelRequests != 0 {
		t.Fatalf("ModelRequests = %v, want pointer to 0", measured.ModelRequests)
	}
	if measured.ModelRequestCount() != 0 {
		t.Fatalf("measured ModelRequestCount() = %d, want 0", measured.ModelRequestCount())
	}
	encoded, err = json.Marshal(measured)
	if err != nil {
		t.Fatalf("marshal measured: %v", err)
	}
	if !strings.Contains(string(encoded), `"model_requests":0`) {
		t.Fatalf("measured marshal = %s, want explicit zero model_requests", encoded)
	}
	var roundTripped TurnResponse
	if err := json.Unmarshal(encoded, &roundTripped); err != nil {
		t.Fatalf("roundtrip unmarshal: %v", err)
	}
	if roundTripped.ModelRequestCount() != 0 || roundTripped.Rounds != 3 {
		t.Fatalf("roundtripped count=%d rounds=%d, want 0/3", roundTripped.ModelRequestCount(), roundTripped.Rounds)
	}
}
