package commands

import (
	"fmt"
	"strings"
)

func promptPRContext(ctx *PRContext) *PRContext {
	if ctx != nil && ctx.promptContext != nil {
		return ctx.promptContext
	}
	return ctx
}

func appendPRContextCurationNotice(sb *strings.Builder, curation PRContextCuration) {
	if sb == nil || curation.SavedTokens <= 0 {
		return
	}
	sb.WriteString("## Context Projection\n\n")
	fmt.Fprintf(sb, "- Supporting evidence: ~%d of ~%d estimated tokens included; ~%d saved.\n",
		curation.IncludedTokens, curation.OriginalTokens, curation.SavedTokens)
	sb.WriteString("- Diff, immutable PR facts, CI state, changed-file coverage, and feedback IDs are protected outside this budget.\n")
	sb.WriteString("- Ellipses or blank feedback bodies indicate budget projection, not missing feedback identity.\n\n")
}

func appendPRContextProviderEvidence(sb *strings.Builder, evidence []PRContextEvidence) {
	if sb == nil {
		return
	}
	for _, item := range evidence {
		if strings.TrimSpace(item.Body) == "" {
			continue
		}
		fmt.Fprintf(sb, "## Deterministic Evidence: %s\n\n", item.Title)
		fmt.Fprintf(sb, "- **Provider**: %s\n", item.Provider)
		if len(item.Files) > 0 {
			fmt.Fprintf(sb, "- **Files**: %s\n", strings.Join(item.Files, ", "))
		}
		sb.WriteString("\n")
		sb.WriteString(item.Body)
		sb.WriteString("\n\n")
	}
}

func projectPRContextEvidenceBodies(evidence []PRContextEvidence, budgetTokens int) {
	remaining := budgetTokens
	// The omission marker in projectPRSupportingText costs about 13
	// estimated tokens; below 16 useful tokens beyond it, a share is
	// too small to project a long body usefully.
	const markerTokens = 13
	for i := range evidence {
		itemsLeft := len(evidence) - i
		share := 0
		if remaining > 0 && itemsLeft > 0 {
			share = remaining / itemsLeft
			if remaining%itemsLeft != 0 {
				share++
			}
		}
		maxTokens := share
		if remaining > 0 && reviewEstimateTokens(evidence[i].Body) > share && share < 16+markerTokens {
			maxTokens = remaining
			if maxTokens > 32 {
				maxTokens = 32
			}
		}
		projected := projectPRSupportingText(evidence[i].Body, maxTokens)
		if strings.TrimSpace(projected) == "…" {
			projected = ""
		}
		evidence[i].Body = projected
		remaining -= reviewEstimateTokens(evidence[i].Body)
		if remaining < 0 {
			remaining = 0
		}
	}
}
