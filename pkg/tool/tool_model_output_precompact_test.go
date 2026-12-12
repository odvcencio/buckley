package tool

import (
	"strings"
	"testing"

	"m31labs.dev/buckley/pkg/tool/builtin"
)

func TestToModelOutputWithLimit_OversizeBriefStripsEvidenceRefsWithoutMutatingCaller(t *testing.T) {
	giantRef := strings.Repeat("x", 5000)
	workers := []map[string]any{
		{"run_id": "run_123", "state": "failed", "evidence_refs": []any{giantRef}},
	}
	r := &builtin.Result{
		Success: true,
		Data: map[string]any{
			"compact": true,
			"workers": workers,
		},
	}

	encoded, err := ToModelOutputWithLimit(r, 2048)
	if err != nil {
		t.Fatalf("ToModelOutputWithLimit: %v", err)
	}
	if len(encoded) > 2048 {
		t.Fatalf("encoded length = %d, want <= 2048: %q", len(encoded), encoded)
	}
	if strings.Contains(encoded, giantRef) {
		t.Fatalf("encoded output retained giant evidence_refs: %q", encoded)
	}
	if !strings.Contains(encoded, "run_123") {
		t.Fatalf("encoded output missing run_123 (specialized precompact path not taken): %q", encoded)
	}
	if !strings.Contains(encoded, "failed") {
		t.Fatalf("encoded output missing failed state: %q", encoded)
	}
	if !strings.Contains(encoded, "omitted") {
		t.Fatalf("encoded output missing omitted (stripped precompact path not taken): %q", encoded)
	}
	if !strings.Contains(encoded, "evidence_refs") {
		t.Fatalf("encoded output missing evidence_refs omission marker: %q", encoded)
	}
	refs, ok := workers[0]["evidence_refs"].([]any)
	if !ok || len(refs) != 1 || refs[0] != giantRef {
		t.Fatalf("caller worker evidence_refs mutated: %v", workers[0]["evidence_refs"])
	}
}
