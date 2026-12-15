package main

import (
	"context"
	"fmt"
	"strings"
	"unicode/utf8"

	"m31labs.dev/buckley/pkg/embeddings"
	"m31labs.dev/buckley/pkg/reviewstate"
)

const (
	buckbotMemoryPromptMaxBytes       = 2400
	buckbotMemoryDefaultMaxMatches    = 6
	buckbotMemoryFalsePositiveHeading = "Known false positives / dismissed patterns (avoid re-flagging unless new evidence contradicts)"
	buckbotMemoryConfirmedHeading     = "Past confirmed/fixed findings on similar paths (watch for regressions)"
)

// openBuckbotReviewMemory creates BM25-only review memory over the store's database.
// It returns (nil, nil) when no store/database is available so callers can treat
// memory as optional.
func openBuckbotReviewMemory(store *reviewstate.Store) (*embeddings.ReviewMemory, error) {
	if store == nil || store.DB() == nil {
		return nil, nil
	}
	return embeddings.NewReviewMemory(store.DB(), nil)
}

// buildBuckbotMemoryPromptBlock recalls similar historical findings for repo and
// renders them partitioned into dismissed false positives and confirmed/fixed
// findings. The returned block is bounded to buckbotMemoryPromptMaxBytes bytes.
func buildBuckbotMemoryPromptBlock(ctx context.Context, mem *embeddings.ReviewMemory, repo string, changedFiles []string, maxMatches int) string {
	if mem == nil {
		return ""
	}
	repo = strings.TrimSpace(repo)
	if repo == "" {
		return ""
	}
	if maxMatches <= 0 {
		maxMatches = buckbotMemoryDefaultMaxMatches
	}
	query := strings.Join(changedFiles, " ")
	if strings.TrimSpace(query) == "" {
		query = repo
	}
	matches, err := mem.RecallSimilar(ctx, repo, query, maxMatches)
	if err != nil || len(matches) == 0 {
		return ""
	}

	var falsePositives, confirmed []embeddings.ReviewMemoryMatch
	for _, match := range matches {
		if match.IsFalsePositive {
			falsePositives = append(falsePositives, match)
		} else {
			confirmed = append(confirmed, match)
		}
	}
	if len(falsePositives) == 0 && len(confirmed) == 0 {
		return ""
	}

	var sb strings.Builder
	writeSection := func(heading string, entries []embeddings.ReviewMemoryMatch, limit int) {
		if len(entries) == 0 {
			return
		}
		if limit > buckbotMemoryPromptMaxBytes {
			limit = buckbotMemoryPromptMaxBytes
		}
		headingLine := heading + "\n"
		if sb.Len()+len(headingLine) > limit {
			return
		}
		sb.WriteString(headingLine)
		for _, entry := range entries {
			line := formatBuckbotMemoryMatch(entry) + "\n"
			remaining := limit - sb.Len()
			if remaining <= 0 {
				break
			}
			if len(line) <= remaining {
				sb.WriteString(line)
				continue
			}
			if remaining < 16 {
				break
			}
			sb.WriteString(truncateBuckbotMemoryText(line, remaining-1) + "\n")
			break
		}
	}

	falsePositiveLimit := buckbotMemoryPromptMaxBytes
	if len(confirmed) > 0 {
		// Reserve room for the confirmed heading so truncation of the
		// false-positive section cannot push it out of the block entirely.
		falsePositiveLimit -= len(buckbotMemoryConfirmedHeading) + 1
	}
	writeSection(buckbotMemoryFalsePositiveHeading, falsePositives, falsePositiveLimit)
	writeSection(buckbotMemoryConfirmedHeading, confirmed, buckbotMemoryPromptMaxBytes)

	result := sb.String()
	if len(result) > buckbotMemoryPromptMaxBytes {
		result = truncateBuckbotMemoryText(result, buckbotMemoryPromptMaxBytes)
	}
	return strings.TrimRight(result, " \n")
}

func formatBuckbotMemoryMatch(match embeddings.ReviewMemoryMatch) string {
	entry := match.Entry
	var sb strings.Builder
	sb.WriteString("- ")
	if path := collapseBuckbotMemoryWhitespace(entry.Path); path != "" {
		sb.WriteString("`" + strings.Trim(path, "`") + "` ")
	}
	var meta []string
	if severity := strings.TrimSpace(entry.Severity); severity != "" {
		meta = append(meta, severity)
	}
	if category := strings.TrimSpace(entry.Category); category != "" {
		meta = append(meta, category)
	}
	if outcome := strings.TrimSpace(string(entry.Outcome)); outcome != "" {
		meta = append(meta, outcome)
	}
	if len(meta) > 0 {
		sb.WriteString("[" + strings.Join(meta, "/") + "] ")
	}
	summary := collapseBuckbotMemoryWhitespace(entry.Summary)
	if summary == "" {
		summary = "(no summary)"
	}
	sb.WriteString(summary)
	if entry.PRNumber > 0 {
		fmt.Fprintf(&sb, " (PR #%d)", entry.PRNumber)
	}
	return sb.String()
}

func truncateBuckbotMemoryText(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	if maxBytes <= 0 {
		return ""
	}
	end := maxBytes
	for end > 0 && end < len(s) && !utf8.RuneStart(s[end]) {
		end--
	}
	return s[:end]
}

// recordBuckbotReviewMemory best-effort records resolved transitions as fixed and
// newly added critical/blocker findings as confirmed into review memory.
func recordBuckbotReviewMemory(ctx context.Context, mem *embeddings.ReviewMemory, repo string, prNumber int, reconciled *reviewstate.ReconcileResult) {
	if mem == nil || reconciled == nil {
		return
	}
	repo = strings.TrimSpace(repo)

	enrichment := make(map[string]reviewstate.Finding)
	addEnrichment := func(f reviewstate.Finding) {
		if id := strings.TrimSpace(f.ID); id != "" {
			enrichment[id] = f
		}
		if fp := strings.TrimSpace(f.Fingerprint); fp != "" {
			enrichment[fp] = f
		}
	}
	for _, f := range reconciled.NetNewFindings {
		addEnrichment(f)
	}
	for _, f := range reconciled.CarriedForward {
		addEnrichment(f)
	}

	for _, transition := range reconciled.Transitions {
		if !strings.EqualFold(strings.TrimSpace(transition.NewStatus), reviewstate.FindingStatusResolved) {
			continue
		}
		entryRepo := repo
		entryPR := prNumber
		var path, category, severity string
		if found, ok := enrichment[strings.TrimSpace(transition.FindingID)]; ok {
			if entryRepo == "" {
				entryRepo = strings.TrimSpace(found.Repository)
			}
			if entryPR == 0 {
				entryPR = found.PRNumber
			}
			path, category, severity = found.Path, found.Category, found.Severity
		} else if found, ok := enrichment[strings.TrimSpace(transition.Fingerprint)]; ok {
			if entryRepo == "" {
				entryRepo = strings.TrimSpace(found.Repository)
			}
			if entryPR == 0 {
				entryPR = found.PRNumber
			}
			path, category, severity = found.Path, found.Category, found.Severity
		}
		if entryRepo == "" {
			continue
		}
		_ = mem.RecordFinding(ctx, embeddings.ReviewMemoryEntry{
			ID:       strings.TrimSpace(transition.FindingID),
			Repo:     entryRepo,
			PRNumber: entryPR,
			Path:     path,
			Category: category,
			Severity: severity,
			Summary:  buckbotResolvedTransitionSummary(transition, enrichment),
			Outcome:  embeddings.ReviewOutcomeFixed,
		})
	}

	for _, finding := range reconciled.NetNewFindings {
		if !buckbotFindingIsCriticalOrBlocker(finding.Severity) {
			continue
		}
		entryRepo := repo
		if entryRepo == "" {
			entryRepo = strings.TrimSpace(finding.Repository)
		}
		if entryRepo == "" {
			continue
		}
		entryPR := prNumber
		if entryPR == 0 {
			entryPR = finding.PRNumber
		}
		summary := buckbotFindingMemorySummary(finding)
		if summary == "" {
			continue
		}
		_ = mem.RecordFinding(ctx, embeddings.ReviewMemoryEntry{
			ID:       strings.TrimSpace(finding.ID),
			Repo:     entryRepo,
			PRNumber: entryPR,
			Path:     finding.Path,
			Category: finding.Category,
			Severity: strings.TrimSpace(finding.Severity),
			Summary:  summary,
			Outcome:  embeddings.ReviewOutcomeConfirmed,
		})
	}
}

func buckbotResolvedTransitionSummary(transition reviewstate.FindingTransition, enrichment map[string]reviewstate.Finding) string {
	var details []string
	if id := strings.TrimSpace(transition.FindingID); id != "" {
		details = append(details, "resolved finding "+id)
	} else {
		details = append(details, "resolved finding")
	}
	if fp := strings.TrimSpace(transition.Fingerprint); fp != "" {
		details = append(details, "fingerprint "+fp)
	}
	if sha := strings.TrimSpace(transition.ResolvedInSHA); sha != "" {
		details = append(details, "fixed in "+sha)
	}
	detailText := strings.Join(details, " ")

	if found, ok := enrichment[strings.TrimSpace(transition.FindingID)]; ok {
		if summary := buckbotFindingMemorySummary(found); summary != "" {
			return summary + ": " + detailText
		}
	}
	if found, ok := enrichment[strings.TrimSpace(transition.Fingerprint)]; ok {
		if summary := buckbotFindingMemorySummary(found); summary != "" {
			return summary + ": " + detailText
		}
	}
	return detailText
}

// buckbotFindingIsCriticalOrBlocker reports whether a finding severity should be
// recorded as confirmed. Besides the literal "critical"/"blocker" labels, "major"
// counts because converted buckbot findings use major as the blocker severity
// (critical and major findings must be listed as blockers).
func buckbotFindingIsCriticalOrBlocker(severity string) bool {
	switch strings.ToLower(strings.TrimSpace(severity)) {
	case "critical", "blocker", "major":
		return true
	default:
		return false
	}
}

func buckbotFindingMemorySummary(finding reviewstate.Finding) string {
	title := collapseBuckbotMemoryWhitespace(finding.Title)
	body := collapseBuckbotMemoryWhitespace(finding.Body)
	switch {
	case title != "" && body != "":
		if strings.Contains(body, title) {
			return body
		}
		if strings.Contains(title, body) {
			return title
		}
		return title + ": " + body
	case title != "":
		return title
	case body != "":
		return body
	default:
		if id := strings.TrimSpace(finding.ID); id != "" {
			summary := "Finding " + id
			if fp := strings.TrimSpace(finding.Fingerprint); fp != "" {
				summary += " fingerprint " + fp
			}
			return summary
		}
		return ""
	}
}

func collapseBuckbotMemoryWhitespace(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

// triageBuckbotFinding records a human/agent triage outcome for a stored finding
// into review memory. Dismissed false positives also update the stored finding
// status to dismissed. Memory recording is skipped when mem is nil.
func triageBuckbotFinding(ctx context.Context, store *reviewstate.Store, mem *embeddings.ReviewMemory, findingID string, outcome embeddings.ReviewOutcome, reason string) (*reviewstate.Finding, error) {
	if !outcome.Valid() {
		return nil, fmt.Errorf("buckbot memory: invalid review outcome %q", outcome)
	}
	if store == nil {
		return nil, fmt.Errorf("buckbot memory: review store is required")
	}
	finding, err := store.GetFinding(ctx, findingID)
	if err != nil {
		return nil, err
	}
	if finding == nil {
		return nil, reviewstate.ErrNotFound
	}

	if outcome == embeddings.ReviewOutcomeDismissedFalsePositive {
		if err := store.UpdateFindingStatus(ctx, finding.ID, reviewstate.FindingStatusDismissed, ""); err != nil {
			return nil, err
		}
		finding.Status = reviewstate.FindingStatusDismissed
	}

	if mem != nil {
		summary := buckbotFindingMemorySummary(*finding)
		if trimmedReason := strings.TrimSpace(reason); trimmedReason != "" {
			if summary != "" {
				summary += ": " + trimmedReason
			} else {
				summary = trimmedReason
			}
		}
		if err := mem.RecordFinding(ctx, embeddings.ReviewMemoryEntry{
			ID:       finding.ID,
			Repo:     strings.TrimSpace(finding.Repository),
			PRNumber: finding.PRNumber,
			Path:     finding.Path,
			Category: finding.Category,
			Severity: finding.Severity,
			Summary:  summary,
			Outcome:  outcome,
		}); err != nil {
			return nil, fmt.Errorf("buckbot memory: record triage outcome for finding %q: %w", finding.ID, err)
		}
	}

	return finding, nil
}
