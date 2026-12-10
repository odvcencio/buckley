package main

import (
	"fmt"
	"math"
	"strings"
	"sync"

	"m31labs.dev/buckley/pkg/oneshot"
)

// countChangedLines counts added and removed lines in a unified diff, not the
// file headers. Review diffs are already prioritized, so generated, minified
// and binary files appear as summary lines and add nothing here.
func countChangedLines(diff string) int {
	n := 0
	for _, line := range strings.Split(diff, "\n") {
		switch {
		case strings.HasPrefix(line, "+++ "), strings.HasPrefix(line, "--- "):
		case strings.HasPrefix(line, "+"), strings.HasPrefix(line, "-"):
			n++
		}
	}
	return n
}

// scaledReviewBudgetUSD is base + perKloc * (changedLines / 1000), clamped to
// ceiling when ceiling > 0. With no base cap the review stays uncapped, and a
// base above the ceiling is kept: scaling never lowers a cap the user set.
func scaledReviewBudgetUSD(base, perKloc, ceiling float64, changedLines int) float64 {
	if base <= 0 || perKloc <= 0 || changedLines <= 0 {
		return base
	}
	scaled := base + perKloc*float64(changedLines)/1000
	if ceiling > 0 && scaled > ceiling {
		scaled = max(ceiling, base)
	}
	return scaled
}

// withSizeScaledBudget raises the configured per-review cap with the size of
// the prioritized diff. --budget and --no-budget are explicit choices and are
// never rescaled.
func (opts automatedReviewOptions) withSizeScaledBudget(changedLines int) automatedReviewOptions {
	if opts.costOverridden {
		return opts
	}
	scaled := scaledReviewBudgetUSD(opts.maxCostUSD, opts.budgetPerKlocUSD, opts.maxBudgetUSD, changedLines)
	if scaled == opts.maxCostUSD {
		return opts
	}
	opts.maxCostUSD = scaled
	if opts.approvalCritic {
		opts.criticReserveUSD = scaled * 0.12
	}
	return opts
}

type reviewShardBudget struct {
	mu              sync.Mutex
	available       float64
	weights         []float64
	remainingWeight float64
}

func newReviewShardBudget(total float64, weights []float64) *reviewShardBudget {
	b := &reviewShardBudget{available: total, weights: append([]float64(nil), weights...)}
	for _, weight := range weights {
		b.remainingWeight += weight
	}
	return b
}

// Include prompt overhead on every shard and extra headroom on the shard
// responsible for feedback disposition.
func reviewShardWeights(sizes []int, hasFeedback bool) []float64 {
	if len(sizes) == 0 {
		return nil
	}
	var total float64
	for _, size := range sizes {
		total += float64(size)
	}
	mean := total / float64(len(sizes))
	floor := max(1, 0.05*mean)
	weights := make([]float64, len(sizes))
	for i, size := range sizes {
		weights[i] = floor + float64(size)
	}
	if hasFeedback {
		weights[0] += 0.25 * max(mean, floor)
	}
	return weights
}

func (b *reviewShardBudget) reserve(index int) float64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	weight := b.weights[index]
	remaining := b.remainingWeight
	b.remainingWeight -= weight
	b.weights[index] = 0
	if b.available <= 0 || weight == 0 {
		return 0
	}
	share := b.available * (weight / max(weight, remaining))
	b.available -= share
	return share
}

func (b *reviewShardBudget) settle(reserved float64, result *oneshot.RunResult) error {
	if result == nil || (result.Attempts > 0 && (result.Trace == nil || result.Trace.CostUnknown)) {
		return nil // No reliable charge, so keep the reservation spent.
	}
	var spent float64
	if result.Trace != nil {
		spent = result.Trace.Cost
		if spent < 0 || math.IsNaN(spent) || math.IsInf(spent, 0) {
			return fmt.Errorf("review cost budget cannot be reconciled: invalid shard cost")
		}
	}
	b.mu.Lock()
	// Signed accounting: an overrun beyond the reservation is absorbed by
	// unreserved pool slack, but the debt stays on the books (available may
	// go negative) so later reservations are clamped at the reservation
	// step rather than the debt being forgiven here.
	b.available += reserved - spent
	availableAfter := b.available
	b.mu.Unlock()
	if spent > reserved && availableAfter < -1e-9 {
		return fmt.Errorf("review cost budget exceeded: shard charged $%.6f against its $%.6f allocation", spent, reserved)
	}
	return nil
}
