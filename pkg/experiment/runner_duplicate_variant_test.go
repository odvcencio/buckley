package experiment

import (
	"context"
	"strings"
	"testing"
)

func TestRunExperiment_RejectsDuplicateVariantIDs(t *testing.T) {
	r := &Runner{}
	exp := &Experiment{
		ID: "exp-dup",
		Variants: []Variant{
			{ID: "dup-1", ModelID: "m1"},
			{ID: "dup-1", ModelID: "m2"},
		},
	}
	_, err := r.RunExperiment(context.Background(), exp)
	if err == nil || !strings.Contains(err.Error(), "duplicate variant ID") {
		t.Fatalf("expected duplicate variant ID error, got %v", err)
	}
}
