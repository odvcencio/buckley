package overlay

import (
	"context"
	"strings"
	"testing"
)

func TestEvaluateQualityGates_RequiredAndAdvisory(t *testing.T) {
	dir := t.TempDir()

	// All gates pass + optional advisory gate failing still returns nil error.
	results, err := EvaluateQualityGates(context.Background(), dir, []QualityGate{
		{Name: "pass-check", Command: "echo ok-gate", Required: true},
		{Name: "advisory-lint", Command: "echo warn >&2; exit 1", Required: false},
	})
	if err != nil {
		t.Fatalf("EvaluateQualityGates advisory failure errored: %v", err)
	}
	if len(results) != 2 || !results[0].Passed || results[1].Passed {
		t.Fatalf("unexpected gate results: %+v", results)
	}
	if !strings.Contains(results[0].Output, "ok-gate") {
		t.Errorf("missing output: %+v", results[0])
	}

	// Failing required gate returns error.
	results, err = EvaluateQualityGates(context.Background(), dir, []QualityGate{
		{Name: "pass-check", Command: "true", Required: true},
		{Name: "vet", Command: "echo bad-code; exit 2", Required: true},
	})
	if err == nil {
		t.Fatalf("expected error from required failing gate, got nil (results=%+v)", results)
	}
	if !strings.Contains(err.Error(), "vet") {
		t.Errorf("error missing gate name: %v", err)
	}
	if len(results) != 2 || results[1].Passed || !strings.Contains(results[1].Output, "bad-code") {
		t.Fatalf("unexpected failed results: %+v", results)
	}
}
