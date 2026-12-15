package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"sort"
	"strings"
	"time"

	"m31labs.dev/buckley/pkg/config"
	"m31labs.dev/buckley/pkg/embeddings"
	"m31labs.dev/buckley/pkg/reviewstate"
)

// buckbotHistoryLoadConfigFn loads configuration for the history commands
// when no explicit config is supplied. It mirrors gitWebhookLoadConfigFn so
// tests can substitute a deterministic loader.
var buckbotHistoryLoadConfigFn = config.Load

// openBuckbotHistoryStore opens the review history store, loading config via
// config.Load when cfg is nil. The review DB path is resolved from the
// environment (BUCKLEY_REVIEW_DB_PATH et al.) by openBuckbotReviewStore.
// Callers own the returned store and must close it.
func openBuckbotHistoryStore(cfg *config.Config) (*reviewstate.Store, error) {
	if cfg == nil {
		loaded, err := buckbotHistoryLoadConfigFn()
		if err != nil {
			return nil, fmt.Errorf("buckbot history: load config: %w", err)
		}
		cfg = loaded
	}
	return openBuckbotReviewStore(cfg)
}

func buckbotHistoryWriter(stdout io.Writer) io.Writer {
	if stdout == nil {
		return io.Discard
	}
	return stdout
}

func writeBuckbotHistoryJSON(stdout io.Writer, value any) error {
	enc := json.NewEncoder(stdout)
	enc.SetIndent("", "  ")
	if err := enc.Encode(value); err != nil {
		return fmt.Errorf("buckbot history: encode JSON: %w", err)
	}
	return nil
}

func buckbotHistoryFallbackText(value, fallback string) string {
	if trimmed := strings.TrimSpace(value); trimmed != "" {
		return trimmed
	}
	return fallback
}

// runBuckbotHistoryCommand lists stored PR reviews, newest first.
func runBuckbotHistoryCommand(args []string, stdout io.Writer) error {
	return runBuckbotHistoryCommandWithConfig(nil, args, stdout)
}

// runBuckbotHistoryCommandWithConfig is runBuckbotHistoryCommand with an
// explicit config (used directly when config.Load should be skipped).
func runBuckbotHistoryCommandWithConfig(cfg *config.Config, args []string, stdout io.Writer) error {
	store, err := openBuckbotHistoryStore(cfg)
	if err != nil {
		return err
	}
	defer func() { _ = store.Close() }()
	return runBuckbotHistoryWithStore(store, args, stdout)
}

func runBuckbotHistoryWithStore(store *reviewstate.Store, args []string, stdout io.Writer) error {
	if store == nil {
		return fmt.Errorf("buckbot history: review store is required")
	}
	stdout = buckbotHistoryWriter(stdout)

	fs := flag.NewFlagSet("buckbot-history", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	repo := fs.String("repo", "", "filter by repository (owner/repo)")
	pr := fs.Int("pr", 0, "filter by PR number")
	limit := fs.Int("limit", 20, "maximum number of reviews to list")
	jsonOut := fs.Bool("json", false, "write reviews as JSON")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("buckbot history: unexpected arguments %q (usage: buckbot history [--repo REPO] [--pr N] [--limit N] [--json])", strings.Join(fs.Args(), " "))
	}
	if *limit <= 0 {
		return fmt.Errorf("buckbot history: --limit must be positive, got %d", *limit)
	}
	if *pr < 0 {
		return fmt.Errorf("buckbot history: --pr must be zero or positive, got %d", *pr)
	}

	reviews, err := store.ListReviews(context.Background(), reviewstate.ReviewFilter{
		Repository: strings.TrimSpace(*repo),
		PRNumber:   *pr,
		Limit:      *limit,
	})
	if err != nil {
		return fmt.Errorf("buckbot history: list reviews: %w", err)
	}
	if reviews == nil {
		reviews = []reviewstate.ReviewRecord{}
	}

	if *jsonOut {
		return writeBuckbotHistoryJSON(stdout, reviews)
	}
	if len(reviews) == 0 {
		_, err := fmt.Fprintln(stdout, "No reviews found.")
		return err
	}
	for _, rec := range reviews {
		line := fmt.Sprintf("%s %s#%d verdict=%s verification=%s head=%s id=%s",
			rec.CreatedAt.Format(time.RFC3339),
			rec.Repository, rec.PRNumber,
			buckbotHistoryFallbackText(rec.Verdict, "UNKNOWN"),
			buckbotHistoryFallbackText(rec.VerificationStatus, "UNKNOWN"),
			buckbotHistoryFallbackText(rec.HeadSHA, "unknown"),
			rec.ID,
		)
		if summary := collapseBuckbotMemoryWhitespace(rec.Summary); summary != "" {
			line += " summary=" + summary
		}
		if _, err := fmt.Fprintln(stdout, line); err != nil {
			return err
		}
	}
	return nil
}

// runBuckbotStatsCommand prints aggregate review statistics.
func runBuckbotStatsCommand(args []string, stdout io.Writer) error {
	return runBuckbotStatsCommandWithConfig(nil, args, stdout)
}

// runBuckbotStatsCommandWithConfig is runBuckbotStatsCommand with an explicit config.
func runBuckbotStatsCommandWithConfig(cfg *config.Config, args []string, stdout io.Writer) error {
	store, err := openBuckbotHistoryStore(cfg)
	if err != nil {
		return err
	}
	defer func() { _ = store.Close() }()
	return runBuckbotStatsWithStore(store, args, stdout)
}

func runBuckbotStatsWithStore(store *reviewstate.Store, args []string, stdout io.Writer) error {
	if store == nil {
		return fmt.Errorf("buckbot stats: review store is required")
	}
	stdout = buckbotHistoryWriter(stdout)

	fs := flag.NewFlagSet("buckbot-stats", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	jsonOut := fs.Bool("json", false, "write stats as JSON")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("buckbot stats: unexpected arguments %q (usage: buckbot stats [--json])", strings.Join(fs.Args(), " "))
	}

	stats, err := store.AggregateStats(context.Background())
	if err != nil {
		return fmt.Errorf("buckbot stats: aggregate stats: %w", err)
	}
	if stats == nil {
		stats = &reviewstate.ReviewStats{}
	}
	if stats.OpenFindingsBySeverity == nil {
		stats.OpenFindingsBySeverity = map[string]int{}
	}

	if *jsonOut {
		return writeBuckbotHistoryJSON(stdout, stats)
	}

	lines := []string{
		fmt.Sprintf("Total reviews: %d", stats.TotalReviews),
		fmt.Sprintf("Approved reviews: %d (approval rate: %.2f)", stats.ApprovedReviews, stats.ApprovalRate),
		fmt.Sprintf("Incremental reviews: %d", stats.IncrementalReviews),
		fmt.Sprintf("Total tokens: %d", stats.TotalTokens),
		fmt.Sprintf("Total cost (USD): %.4f", stats.TotalCostUSD),
		fmt.Sprintf("Avg duration (ms): %.1f", stats.AvgDurationMS),
		fmt.Sprintf("Open findings: %d", stats.OpenFindings),
	}
	lines = append(lines, "Open findings by severity: "+formatBuckbotOpenFindingsBySeverity(stats.OpenFindingsBySeverity))
	for _, line := range lines {
		if _, err := fmt.Fprintln(stdout, line); err != nil {
			return err
		}
	}
	return nil
}

func formatBuckbotOpenFindingsBySeverity(bySeverity map[string]int) string {
	if len(bySeverity) == 0 {
		return "none"
	}
	keys := make([]string, 0, len(bySeverity))
	for severity := range bySeverity {
		keys = append(keys, severity)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, severity := range keys {
		parts = append(parts, fmt.Sprintf("%s=%d", severity, bySeverity[severity]))
	}
	return strings.Join(parts, ", ")
}

// runBuckbotFindingsCommand lists stored findings, newest first.
func runBuckbotFindingsCommand(args []string, stdout io.Writer) error {
	return runBuckbotFindingsCommandWithConfig(nil, args, stdout)
}

// runBuckbotFindingsCommandWithConfig is runBuckbotFindingsCommand with an explicit config.
func runBuckbotFindingsCommandWithConfig(cfg *config.Config, args []string, stdout io.Writer) error {
	store, err := openBuckbotHistoryStore(cfg)
	if err != nil {
		return err
	}
	defer func() { _ = store.Close() }()
	return runBuckbotFindingsWithStore(store, args, stdout)
}

func runBuckbotFindingsWithStore(store *reviewstate.Store, args []string, stdout io.Writer) error {
	if store == nil {
		return fmt.Errorf("buckbot findings: review store is required")
	}
	stdout = buckbotHistoryWriter(stdout)

	fs := flag.NewFlagSet("buckbot-findings", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	repo := fs.String("repo", "", "filter by repository (owner/repo)")
	pr := fs.Int("pr", 0, "filter by PR number")
	status := fs.String("status", "", "filter by finding status (open, resolved, or dismissed)")
	limit := fs.Int("limit", 50, "maximum number of findings to list")
	jsonOut := fs.Bool("json", false, "write findings as JSON")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("buckbot findings: unexpected arguments %q (usage: buckbot findings [--repo REPO] [--pr N] [--status STATUS] [--limit N] [--json])", strings.Join(fs.Args(), " "))
	}
	if *limit <= 0 {
		return fmt.Errorf("buckbot findings: --limit must be positive, got %d", *limit)
	}
	if *pr < 0 {
		return fmt.Errorf("buckbot findings: --pr must be zero or positive, got %d", *pr)
	}
	statusFilter := strings.ToLower(strings.TrimSpace(*status))
	switch statusFilter {
	case "", reviewstate.FindingStatusOpen, reviewstate.FindingStatusResolved, reviewstate.FindingStatusDismissed:
	default:
		return fmt.Errorf("buckbot findings: invalid --status %q (use open, resolved, or dismissed)", *status)
	}

	findings, err := store.ListFindings(context.Background(), reviewstate.FindingFilter{
		Repository: strings.TrimSpace(*repo),
		PRNumber:   *pr,
		Status:     statusFilter,
		Limit:      *limit,
	})
	if err != nil {
		return fmt.Errorf("buckbot findings: list findings: %w", err)
	}
	if findings == nil {
		findings = []reviewstate.Finding{}
	}

	if *jsonOut {
		return writeBuckbotHistoryJSON(stdout, findings)
	}
	if len(findings) == 0 {
		_, err := fmt.Fprintln(stdout, "No findings found.")
		return err
	}
	for _, finding := range findings {
		location := finding.Path
		if finding.Line > 0 {
			location = fmt.Sprintf("%s:%d", finding.Path, finding.Line)
		}
		line := fmt.Sprintf("[%s] %s %s %s#%d %s %s",
			buckbotHistoryFallbackText(finding.Status, "unknown"),
			finding.ID,
			buckbotHistoryFallbackText(finding.Severity, "unknown"),
			finding.Repository, finding.PRNumber,
			location,
			collapseBuckbotMemoryWhitespace(finding.Title),
		)
		if _, err := fmt.Fprintln(stdout, strings.TrimSpace(line)); err != nil {
			return err
		}
	}
	return nil
}

// buckbotTriageCommandResult is the JSON form of a triage command result. The
// embedded Finding flattens its fields (id, status, title, ...) to the top
// level alongside the recorded outcome and reason.
type buckbotTriageCommandResult struct {
	reviewstate.Finding
	Outcome embeddings.ReviewOutcome `json:"outcome"`
	Reason  string                   `json:"reason,omitempty"`
}

// runBuckbotTriageCommand records a triage outcome for one finding:
// dismissing a false positive (-- or /buckbot dismiss) updates its stored
// status, while confirming/fixed outcomes are recorded in review memory.
func runBuckbotTriageCommand(outcome embeddings.ReviewOutcome, args []string, stdout io.Writer) error {
	return runBuckbotTriageCommandWithConfig(nil, outcome, args, stdout)
}

// runBuckbotTriageCommandWithConfig is runBuckbotTriageCommand with an explicit config.
func runBuckbotTriageCommandWithConfig(cfg *config.Config, outcome embeddings.ReviewOutcome, args []string, stdout io.Writer) error {
	if !outcome.Valid() {
		return fmt.Errorf("buckbot triage: invalid outcome %q (use %s, %s, or %s)",
			outcome, embeddings.ReviewOutcomeDismissedFalsePositive, embeddings.ReviewOutcomeConfirmed, embeddings.ReviewOutcomeFixed)
	}
	store, err := openBuckbotHistoryStore(cfg)
	if err != nil {
		return err
	}
	defer func() { _ = store.Close() }()
	return runBuckbotTriageWithStore(store, outcome, args, stdout)
}

func runBuckbotTriageWithStore(store *reviewstate.Store, outcome embeddings.ReviewOutcome, args []string, stdout io.Writer) error {
	if store == nil {
		return fmt.Errorf("buckbot triage: review store is required")
	}
	if !outcome.Valid() {
		return fmt.Errorf("buckbot triage: invalid outcome %q (use %s, %s, or %s)",
			outcome, embeddings.ReviewOutcomeDismissedFalsePositive, embeddings.ReviewOutcomeConfirmed, embeddings.ReviewOutcomeFixed)
	}
	stdout = buckbotHistoryWriter(stdout)

	fs := flag.NewFlagSet("buckbot-triage", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	reason := fs.String("reason", "", "triage reason recorded with the outcome")
	jsonOut := fs.Bool("json", false, "write the triaged finding as JSON")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return fmt.Errorf("buckbot triage: usage: buckbot triage [--reason TEXT] [--json] <finding-id>")
	}
	findingID := strings.TrimSpace(fs.Arg(0))
	if findingID == "" {
		return fmt.Errorf("buckbot triage: usage: buckbot triage [--reason TEXT] [--json] <finding-id>")
	}
	reasonText := strings.TrimSpace(*reason)

	mem, memErr := openBuckbotReviewMemory(store)
	if memErr != nil {
		return fmt.Errorf("buckbot triage: open review memory: %w", memErr)
	}

	finding, err := triageBuckbotFinding(context.Background(), store, mem, findingID, outcome, reasonText)
	if err != nil {
		if errors.Is(err, reviewstate.ErrNotFound) {
			return fmt.Errorf("buckbot triage: finding %q: %w", findingID, err)
		}
		return fmt.Errorf("buckbot triage: finding %q: %w", findingID, err)
	}

	result := buckbotTriageCommandResult{
		Finding: *finding,
		Outcome: outcome,
		Reason:  reasonText,
	}
	if *jsonOut {
		return writeBuckbotHistoryJSON(stdout, result)
	}

	line := fmt.Sprintf("Triaged finding %s: outcome=%s status=%s",
		finding.ID, outcome, buckbotHistoryFallbackText(finding.Status, "unknown"))
	if title := collapseBuckbotMemoryWhitespace(finding.Title); title != "" {
		line += " title=" + title
	}
	if reasonText != "" {
		line += " reason=" + collapseBuckbotMemoryWhitespace(reasonText)
	}
	_, err = fmt.Fprintln(stdout, line)
	return err
}
