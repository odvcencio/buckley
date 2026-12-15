package agentloop

import (
	"fmt"
	"strings"
)

// formatBudgetFooter renders a one-line budget and contract telemetry
// footer for appending to a tool result. Unbounded runs (no model-request
// or cost ceiling) stay completely quiet so their tool evidence is
// preserved unadorned.
func formatBudgetFooter(modelRequests, maxModelRequests, toolCalls int, costUSD, maxCostUSD float64, changedFiles int, verified bool) string {
	if maxModelRequests <= 0 && maxCostUSD <= 0 {
		return ""
	}
	parts := make([]string, 0, 5)
	if maxModelRequests > 0 {
		remaining := maxModelRequests - modelRequests
		if remaining < 0 {
			remaining = 0
		}
		parts = append(parts, fmt.Sprintf("requests %d/%d (%d left)", modelRequests, maxModelRequests, remaining))
	}
	parts = append(parts,
		fmt.Sprintf("tool_calls %d", toolCalls),
		fmt.Sprintf("dirty_files %d", changedFiles),
		fmt.Sprintf("verified: %t", verified),
	)
	if maxCostUSD > 0 {
		parts = append(parts, fmt.Sprintf("cost $%.4f/$%.4f", costUSD, maxCostUSD))
	}
	return "\n\n[budget: " + strings.Join(parts, ", ") + "]"
}

func formatBudgetPacingNudge(modelRequests, maxModelRequests, changedFiles int, verified, mutationExpected bool) string {
	if maxModelRequests < 5 || modelRequests <= 0 {
		return ""
	}
	remaining := maxModelRequests - modelRequests
	if remaining < 0 {
		remaining = 0
	}
	usedPct := (modelRequests * 100) / maxModelRequests
	switch {
	case mutationExpected && changedFiles == 0 && usedPct >= 60 && remaining >= 2:
		return "\n[pace: >60% of request budget used with 0 file edits; apply your first edit now and reserve at least 2 requests for run_verification.]"
	case changedFiles > 0 && !verified && remaining >= 1 && remaining <= 3:
		return fmt.Sprintf("\n[pace: %d requests left with unverified edits; run run_verification now before finishing.]", remaining)
	case verified && remaining >= 1 && remaining <= 2:
		return fmt.Sprintf("\n[pace: edits verified with %d requests left; produce your concise final report now.]", remaining)
	default:
		return ""
	}
}
