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
	mu        sync.Mutex
	available float64
	waiting   int
}

func (b *reviewShardBudget) reserve() float64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	// Hold an equal share for every shard still waiting. Unused spend from
	// completed shards becomes available to the next ones.
	share := b.available / float64(b.waiting)
	b.available -= share
	b.waiting--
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
	b.available += reserved - spent
	b.mu.Unlock()
	if spent > reserved {
		return fmt.Errorf("review cost budget exceeded: shard charged $%.6f against its $%.6f allocation", spent, reserved)
	}
	return nil
}
