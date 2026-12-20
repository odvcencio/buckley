package replay

import (
	"context"
	"errors"
	"strings"
	"testing"

	"m31labs.dev/buckley/pkg/evidence"
	"m31labs.dev/buckley/pkg/runledger"
)

type failingEvidenceStore struct {
	evidence.Store
	err error
}

func (s failingEvidenceStore) Get(context.Context, string) (evidence.Object, error) {
	return evidence.Object{}, s.err
}

func TestValidateEventOutputEvidenceWrapsLookupError(t *testing.T) {
	lookupErr := errors.New("evidence unavailable")
	store := failingEvidenceStore{err: lookupErr}
	event := runledger.Event{Payload: map[string]any{"response_evidence_id": "evidence-1"}}
	step := runledger.ExecutionStep{OutputEvidenceID: "evidence-1"}

	err := validateEventOutputEvidence(context.Background(), store, event, step)
	if !errors.Is(err, lookupErr) {
		t.Fatalf("error = %v, want wrapped lookup error", err)
	}
	if !strings.Contains(err.Error(), "evidence-1") {
		t.Fatalf("error = %v, want evidence ID context", err)
	}
}

func TestValidateEventOutputEvidenceSkipsUnavailableLookup(t *testing.T) {
	store := failingEvidenceStore{err: errors.New("evidence unavailable")}
	step := runledger.ExecutionStep{}
	if err := validateEventOutputEvidence(context.Background(), store, runledger.Event{}, step); err != nil {
		t.Fatalf("empty evidence ID: %v", err)
	}
	if err := validateEventOutputEvidence(context.Background(), nil, runledger.Event{Payload: map[string]any{"response_evidence_id": "evidence-1"}}, runledger.ExecutionStep{OutputEvidenceID: "evidence-1"}); err != nil {
		t.Fatalf("nil evidence store: %v", err)
	}
}
