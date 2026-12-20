package experiment

import "testing"

func TestRankVariants_IgnoresNonComparableCost(t *testing.T) {
	reports := []VariantReport{
		{
			VariantID:     "slow-cheap-unknown",
			RunID:         "r1",
			Status:        RunCompleted,
			RankEligible:  true,
			Verified:      true,
			CriteriaScore: 100,
			Metrics:       RunMetrics{TotalCost: 0.01, DurationMs: 500},
			CostEvidence:  CostEvidence{Status: CostEvidenceUnknown, Comparable: false},
		},
		{
			VariantID:     "fast-known",
			RunID:         "r2",
			Status:        RunCompleted,
			RankEligible:  true,
			Verified:      true,
			CriteriaScore: 100,
			Metrics:       RunMetrics{TotalCost: 0.50, DurationMs: 100},
			CostEvidence:  CostEvidence{Status: CostEvidenceKnown, Comparable: true},
		},
	}
	rankings := rankVariants(reports)
	if len(rankings) != 2 || rankings[0].VariantID != "fast-known" {
		t.Fatalf("expected non-comparable cost tie-break to fall back to duration (fast-known first), got %+v", rankings)
	}
}
