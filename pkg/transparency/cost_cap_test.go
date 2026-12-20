package transparency

import (
	"math"
	"testing"
)

func TestCostLedger_BoundsEntriesWhilePreservingTotals(t *testing.T) {
	cl := NewCostLedger()
	total := defaultMaxCostEntries + 100
	for i := 0; i < total; i++ {
		cl.Record(CostEntry{
			Cost:   0.01,
			Tokens: TokenUsage{Input: 10, Output: 5},
		})
	}
	if got := cl.InvocationCount(); got != defaultMaxCostEntries {
		t.Fatalf("InvocationCount() = %d, want capped %d", got, defaultMaxCostEntries)
	}
	wantCost := float64(total) * 0.01
	if math.Abs(cl.SessionTotal()-wantCost) > 1e-6 {
		t.Fatalf("SessionTotal() = %f, want %f", cl.SessionTotal(), wantCost)
	}
	toks := cl.SessionTokens()
	if toks.Input != total*10 || toks.Output != total*5 {
		t.Fatalf("SessionTokens() = %+v, want input=%d output=%d", toks, total*10, total*5)
	}
}
