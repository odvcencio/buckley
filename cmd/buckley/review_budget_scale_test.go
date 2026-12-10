package main

import (
	"math"
	"testing"

	"m31labs.dev/buckley/pkg/config"
	"m31labs.dev/buckley/pkg/oneshot"
	"m31labs.dev/buckley/pkg/transparency"
)

func TestCountChangedLines(t *testing.T) {
	diff := "diff --git a/a.go b/a.go\n--- a/a.go\n+++ b/a.go\n@@ -1,3 +1,3 @@\n context\n-old\n+new\n+added\n\\ No newline at end of file\n" +
		"diff --git a/b.go b/b.go\n--- a/b.go\n+++ b/b.go\n@@ -1 +1 @@\n-x\n+y\n"
	if got := countChangedLines(diff); got != 5 {
		t.Fatalf("countChangedLines = %d, want 5 (headers excluded)", got)
	}
	if got := countChangedLines(""); got != 0 {
		t.Fatalf("empty diff = %d", got)
	}
}

func TestScaledReviewBudget(t *testing.T) {
	cases := []struct {
		name                string
		base, perKloc, ceil float64
		lines               int
		want                float64
	}{
		{"scaling off keeps base", 0.5, 0, 0, 5000, 0.5},
		{"scaling off, no base, uncapped", 0, 0, 0, 5000, 0},
		{"base plus per kloc", 0.5, 0.2, 0, 2500, 1.0},
		{"no base cap stays uncapped", 0, 0.2, 0, 1000, 0},
		{"ceiling clamps", 0.5, 1, 2, 10000, 2},
		{"ceiling below base still lets base stand", 3, 1, 2, 100, 3},
		{"tiny diff stays near base", 0.5, 0.2, 0, 10, 0.502},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := scaledReviewBudgetUSD(tc.base, tc.perKloc, tc.ceil, tc.lines)
			if math.Abs(got-tc.want) > 1e-9 {
				t.Fatalf("scaledReviewBudgetUSD = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestWithSizeScaledBudgetRespectsOverrides(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Buckbot.PerReviewBudgetUSD = 0.5
	cfg.Buckbot.BudgetPerKlocUSD = 0.2
	cfg.Buckbot.MaxReviewBudgetUSD = 3
	base := defaultAutomatedReviewOptions(cfg)

	if got := base.withSizeScaledBudget(5000).maxCostUSD; math.Abs(got-1.5) > 1e-9 {
		t.Fatalf("scaled budget = %v, want 1.5", got)
	}
	flag := base.withOverrides(automatedReviewOptions{maxCostUSD: 0.75})
	if got := flag.withSizeScaledBudget(5000).maxCostUSD; got != 0.75 {
		t.Fatalf("--budget was rescaled to %v, want 0.75", got)
	}
	none := base.withOverrides(automatedReviewOptions{clearCostBudget: true})
	if got := none.withSizeScaledBudget(5000).maxCostUSD; got != 0 {
		t.Fatalf("--no-budget was rescaled to %v, want 0", got)
	}
	cfg.Buckbot.BudgetPerKlocUSD = 0
	if got := defaultAutomatedReviewOptions(cfg).withSizeScaledBudget(5000).maxCostUSD; got != 0.5 {
		t.Fatalf("without per-kloc the base %v must stand, got %v", 0.5, got)
	}
}

func TestBuckbotBudgetScalingDefaults(t *testing.T) {
	cfg := config.DefaultConfig()
	if cfg.Buckbot.BudgetPerKlocUSD != 0.10 || cfg.Buckbot.MaxReviewBudgetUSD != 0 {
		t.Fatalf("defaults per_kloc=%v ceiling=%v, want 0.10 and 0 (no ceiling)",
			cfg.Buckbot.BudgetPerKlocUSD, cfg.Buckbot.MaxReviewBudgetUSD)
	}
}

func TestBuckbotBudgetScalingConfigValidation(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Buckbot.BudgetPerKlocUSD = -1
	if err := cfg.Validate(); err == nil {
		t.Fatal("negative budget_per_kloc_usd accepted")
	}
	cfg = config.DefaultConfig()
	cfg.Buckbot.MaxReviewBudgetUSD = -1
	if err := cfg.Validate(); err == nil {
		t.Fatal("negative max_review_budget_usd accepted")
	}
}

func shardResult(cost float64) *oneshot.RunResult {
	return &oneshot.RunResult{Attempts: 1, Trace: &transparency.Trace{Cost: cost}}
}

func TestReviewShardBudget_ProportionalWeightsAndSlack(t *testing.T) {
	allocationCases := []struct {
		name    string
		pool    float64
		weights []float64
		order   []int
		want    []float64 // in reservation order
	}{
		{"skewed weights 70/15/15", 1, []float64{70, 15, 15}, []int{0, 1, 2}, []float64{0.70, 0.15, 0.15}},
		{"skewed weights reserved out of order", 1, []float64{70, 15, 15}, []int{2, 0, 1}, []float64{0.15, 0.70, 0.15}},
		{"equal weights keep equal shares", 0.50, []float64{1, 1}, []int{0, 1}, []float64{0.25, 0.25}},
	}
	for _, tc := range allocationCases {
		t.Run(tc.name, func(t *testing.T) {
			b := newReviewShardBudget(tc.pool, tc.weights)
			var total float64
			for i, index := range tc.order {
				got := b.reserve(index)
				if math.Abs(got-tc.want[i]) > 1e-9 {
					t.Fatalf("reserve(%d) = %v, want %v", index, got, tc.want[i])
				}
				total += got
			}
			if math.Abs(total-tc.pool) > 1e-9 {
				t.Fatalf("total reservations = %v, want pool %v", total, tc.pool)
			}
		})
	}

	t.Run("derived weights floor tiny shards and boost primary with feedback", func(t *testing.T) {
		plain := reviewShardWeights([]int{70, 15, 15}, false)
		total := plain[0] + plain[1] + plain[2]
		if got := plain[0] / total; math.Abs(got-0.6825396825396826) > 1e-9 {
			t.Fatalf("largest shard share = %v, want ~0.683 (70 plus 5%%-of-mean floor)", got)
		}
		if plain[1] != plain[2] || plain[1] <= 15 {
			t.Fatalf("tiny shard weights = %v, want equal shares above raw size (floor)", plain)
		}
		withFeedback := reviewShardWeights([]int{70, 15, 15}, true)
		if !(withFeedback[0] > plain[0]) || withFeedback[1] != plain[1] {
			t.Fatalf("feedback weights = %v, want shard 0 boosted over %v", withFeedback, plain)
		}
		equal := reviewShardWeights([]int{10, 10, 0}, false)
		if equal[0] != equal[1] {
			t.Fatalf("equal sizes must stay equal, got %v", equal)
		}
	})

	t.Run("minor overrun absorbed by unreserved slack", func(t *testing.T) {
		b := newReviewShardBudget(1, []float64{25, 25, 50})
		if got := b.reserve(0); math.Abs(got-0.25) > 1e-9 {
			t.Fatalf("reserve(0) = %v, want 0.25", got)
		}
		// Spent $0.05 over its soft share, but $0.75 was still unreserved:
		// cumulative spend plus in-flight reservations stays within $1.
		if err := b.settle(0.25, shardResult(0.30)); err != nil {
			t.Fatalf("settle overrun within slack: %v", err)
		}
		// Remaining $0.70 scales proportionally across the waiting shards.
		if got := b.reserve(1); math.Abs(got-0.70/3) > 1e-9 {
			t.Fatalf("reserve(1) = %v, want %v", got, 0.70/3)
		}
		if got := b.reserve(2); math.Abs(got-0.70*2/3) > 1e-9 {
			t.Fatalf("reserve(2) = %v, want %v", got, 0.70*2/3)
		}
	})

	t.Run("overrun beyond total cap fails and debt is preserved", func(t *testing.T) {
		b := newReviewShardBudget(1, []float64{50, 25, 25})
		b.reserve(0) // $0.50
		b.reserve(1) // $0.25, leaving $0.25 unreserved
		// $0.85 spent: $0.35 over its share exceeds the $0.25 slack, so
		// cumulative spend plus reservations ($1.10) breaks the $1 cap.
		if err := b.settle(0.50, shardResult(0.85)); err == nil {
			t.Fatal("settle beyond total cap succeeded, want budget-exceeded error")
		}
		if math.Abs(b.available-(-0.10)) > 1e-9 {
			t.Fatalf("available = %v, want signed debt -0.10 preserved", b.available)
		}
		if got := b.reserve(2); got != 0 {
			t.Fatalf("reserve while in debt = %v, want 0 (hand-out clamped, debt kept)", got)
		}
		if math.Abs(b.available-(-0.10)) > 1e-9 {
			t.Fatalf("available after clamped reserve = %v, want -0.10", b.available)
		}
		// An in-flight shard under its reservation repays part of the debt
		// without itself failing.
		if err := b.settle(0.25, shardResult(0.05)); err != nil {
			t.Fatalf("settle under reservation while in debt: %v", err)
		}
		if math.Abs(b.available-0.10) > 1e-9 {
			t.Fatalf("available after repayment = %v, want 0.10", b.available)
		}
	})

	t.Run("unknown cost forfeits reservation without phantom slack", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			result *oneshot.RunResult
		}{
			{"cost unknown", &oneshot.RunResult{Attempts: 1, Trace: &transparency.Trace{Cost: 999, CostUnknown: true}}},
			{"nil result", nil},
			{"nil trace with attempts", &oneshot.RunResult{Attempts: 1}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				b := newReviewShardBudget(1, []float64{50, 50})
				reserved := b.reserve(0)
				if err := b.settle(reserved, tc.result); err != nil {
					t.Fatalf("settle: %v", err)
				}
				if math.Abs(b.available-0.50) > 1e-9 {
					t.Fatalf("available = %v, want 0.50 (reservation forfeited, nothing released)", b.available)
				}
				if got := b.reserve(1); math.Abs(got-0.50) > 1e-9 {
					t.Fatalf("reserve(1) = %v, want 0.50", got)
				}
			})
		}
	})
}
