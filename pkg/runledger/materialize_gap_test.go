package runledger

import "testing"

func TestMaterializeRun_BoundsSparseEvents(t *testing.T) {
	for _, events := range [][]Event{
		{{Sequence: 1_000_000_000}},
		{{Sequence: maxSequenceGapExpansion/2 + 2}, {Sequence: maxSequenceGapExpansion + 3}},
	} {
		if _, err := MaterializeRun("run", events); err == nil {
			t.Fatal("expected oversized sequence gap to fail")
		}
	}
}
