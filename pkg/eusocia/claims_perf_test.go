package eusocia

import (
	"fmt"
	"testing"
)

func TestCheckClaims_LargeChainNoFalseConflict(t *testing.T) {
	const count = 200
	workers := make([]any, 0, count)
	for i := 0; i < count; i++ {
		w := map[string]any{
			"id":        fmt.Sprintf("w%03d", i),
			"role":      "implementer",
			"resources": []string{"pkg/shared/file.go"},
		}
		if i > 0 {
			w["depends_on"] = []string{fmt.Sprintf("w%03d", i-1)}
		}
		workers = append(workers, w)
	}
	diags := CheckClaims(workers)
	if len(diags) != 0 {
		t.Fatalf("expected 0 diagnostics for serialized %d-worker chain, got %+v", count, diags)
	}
}
