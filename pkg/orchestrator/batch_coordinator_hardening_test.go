//go:build batch_k8s

package orchestrator

import (
	"strings"
	"testing"
)

func TestBatchHardeningParseResourceListRejectsInvalidQuantity(t *testing.T) {
	_, err := parseResourceList(map[string]string{"cpu": "not-a-quantity"})
	if err == nil {
		t.Fatal("expected invalid resource quantity to return an error")
	}
}

func TestBatchHardeningJobSuffixIsUniqueAndNamesFit(t *testing.T) {
	first := batchHardeningJobSuffix()
	second := batchHardeningJobSuffix()
	if first == second {
		t.Fatalf("job suffixes collided: %q", first)
	}
	name := truncateIdentifier("buckley-"+strings.Repeat("very-long-plan-and-task-", 8)+first, 63)
	if len(name) > 63 {
		t.Fatalf("job name length = %d, want <= 63", len(name))
	}
	if strings.HasSuffix(name, "-") {
		t.Fatalf("truncated name has trailing separator: %q", name)
	}
}

func TestBatchHardeningInvalidQuantityDoesNotPanic(t *testing.T) {
	defer func() {
		if recovered := recover(); recovered != nil {
			t.Fatalf("invalid quantity panicked: %v", recovered)
		}
	}()
	if _, err := parseResourceList(map[string]string{"storage": "invalid"}); err == nil {
		t.Fatal("expected invalid quantity error")
	}
}
