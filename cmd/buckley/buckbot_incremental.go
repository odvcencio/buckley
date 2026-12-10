package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/google/uuid"

	"m31labs.dev/buckley/pkg/config"
	"m31labs.dev/buckley/pkg/oneshot/commands"
	"m31labs.dev/buckley/pkg/reviewstate"
)

const envBuckleyReviewDBPath = "BUCKLEY_REVIEW_DB_PATH"

type buckbotCompletedReviewInput struct {
	ReviewID          string
	Repository        string
	Forge             string
	PRNumber          int
	BaseSHA           string
	HeadSHA           string
	Depth             string
	Model             string
	ConfidenceScore   float64
	EvidenceDigest    string
	TokensUsed        int
	CostUSD           float64
	Duration          time.Duration
	Parsed            *commands.ParsedReview
	Scope             *reviewstate.IncrementalScope
	Dispositions      map[string]string
	PriorOpenFindings []reviewstate.Finding
}

func resolveBuckbotReviewDBPath(_ *config.Config) (string, error) {
	if path := strings.TrimSpace(os.Getenv(envBuckleyReviewDBPath)); path != "" {
		return expandHomePath(path)
	}
	if dir := strings.TrimSpace(os.Getenv(envBuckleyDataDir)); dir != "" {
		dir, err := expandHomePath(dir)
		if err != nil {
			return "", err
		}
		return filepath.Join(dir, "buckley-reviews.db"), nil
	}
	if dbPath := strings.TrimSpace(os.Getenv(envBuckleyDBPath)); dbPath != "" {
		resolved, err := expandHomePath(dbPath)
		if err != nil {
			return "", err
		}
		return filepath.Join(filepath.Dir(resolved), "buckley-reviews.db"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("resolve home directory: %w", err)
	}
	return filepath.Join(home, ".buckley", "buckley-reviews.db"), nil
}

func openBuckbotReviewStore(cfg *config.Config) (*reviewstate.Store, error) {
	dbPath, err := resolveBuckbotReviewDBPath(cfg)
	if err != nil {
		return nil, fmt.Errorf("resolve buckbot review store path: %w", err)
	}
	store, err := reviewstate.Open(dbPath)
	if err != nil {
		return nil, fmt.Errorf("open buckbot review store: %w", err)
	}
	return store, nil
}

func prepareIncrementalPRReview(
	ctx context.Context,
	store *reviewstate.Store,
	repoDir string,
	repository string,
	prNumber int,
	baseSHA string,
	newHeadSHA string,
) (*reviewstate.IncrementalScope, error) {
	if store == nil {
		return nil, fmt.Errorf("prepare incremental PR review: review store is required")
	}

	prior, _, err := store.LatestPRReview(ctx, repository, prNumber)
	if err != nil && !errors.Is(err, reviewstate.ErrNotFound) {
		return nil, fmt.Errorf("load prior PR review %s#%d: %w", repository, prNumber, err)
	}
	if prior == nil || !strings.EqualFold(baseSHA, prior.BaseSHA) {
		return nil, nil
	}

	openFindings, err := store.ListFindings(ctx, reviewstate.FindingFilter{
		Repository: repository,
		PRNumber:   prNumber,
		Status:     reviewstate.FindingStatusOpen,
	})
	if err != nil {
		return nil, fmt.Errorf("load open PR findings %s#%d: %w", repository, prNumber, err)
	}

	scope, err := reviewstate.ComputeIncrementalScope(ctx, repoDir, prior, openFindings, newHeadSHA)
	if err != nil {
		return nil, fmt.Errorf("compute incremental scope %s#%d: %w", repository, prNumber, err)
	}
	return scope, nil
}

func appendPRReviewHistory(prompt string, scope *reviewstate.IncrementalScope, currentFiles []string) string {
	if scope == nil || !scope.Incremental || len(scope.ChangedFiles) == 0 {
		return prompt
	}
	const maxHistoryLines = 12
	files := make(map[string]bool, len(currentFiles))
	for _, file := range currentFiles {
		files[file] = true
	}
	var focus strings.Builder
	lines := 0
	for _, finding := range scope.TouchedOpenFindings {
		if files[finding.Path] && lines < maxHistoryLines {
			fmt.Fprintf(&focus, "- Prior open finding %q at %q:%d. Check whether it still applies.\n", finding.ID, finding.Path, finding.Line)
			lines++
		}
	}
	for _, file := range scope.ChangedFiles {
		if files[file] && lines < maxHistoryLines {
			fmt.Fprintf(&focus, "- Changed since the previous review: %q\n", file)
			lines++
		}
	}
	if lines == 0 {
		return prompt
	}
	return prompt + "\n\n## Prior review focus\n\nInspect these changes and open findings first. Use the current evidence for verification and keep the required PR coverage.\n\n" + focus.String()
}

func recordCompletedReview(
	ctx context.Context,
	store *reviewstate.Store,
	input buckbotCompletedReviewInput,
) (*reviewstate.ReviewRecord, *reviewstate.ReconcileResult, error) {
	if store == nil {
		return nil, nil, fmt.Errorf("record completed review: review store is required")
	}
	repo := strings.TrimSpace(input.Repository)
	if repo == "" {
		return nil, nil, fmt.Errorf("record completed review: repository is required")
	}

	reviewID := strings.TrimSpace(input.ReviewID)
	if reviewID == "" {
		reviewID = uuid.NewString()
	}

	now := time.Now().UTC()
	rec := reviewstate.ReviewRecord{
		ID:                 reviewID,
		Repository:         repo,
		Forge:              strings.TrimSpace(input.Forge),
		PRNumber:           input.PRNumber,
		BaseSHA:            strings.TrimSpace(input.BaseSHA),
		HeadSHA:            strings.TrimSpace(input.HeadSHA),
		Depth:              strings.TrimSpace(input.Depth),
		Model:              strings.TrimSpace(input.Model),
		Verdict:            buckbotReviewVerdict(input.Parsed),
		ConfidenceScore:    input.ConfidenceScore,
		Summary:            buckbotReviewSummary(input.Parsed),
		VerificationStatus: buckbotVerificationStatus(input.Parsed),
		EvidenceDigest:     strings.TrimSpace(input.EvidenceDigest),
		TokensUsed:         input.TokensUsed,
		CostUSD:            input.CostUSD,
		DurationMS:         input.Duration.Milliseconds(),
		CreatedAt:          now,
	}
	if input.Scope != nil && input.Scope.Incremental {
		rec.Incremental = true
		rec.PreviousHeadSHA = input.Scope.PreviousHeadSHA
	}

	priorOpen := input.PriorOpenFindings
	if len(priorOpen) == 0 && input.Scope != nil {
		priorOpen = make([]reviewstate.Finding, 0, len(input.Scope.TouchedOpenFindings)+len(input.Scope.UntouchedOpenFindings))
		priorOpen = append(priorOpen, input.Scope.TouchedOpenFindings...)
		priorOpen = append(priorOpen, input.Scope.UntouchedOpenFindings...)
	} else if len(priorOpen) == 0 && input.PRNumber > 0 {
		var err error
		priorOpen, err = store.ListFindings(ctx, reviewstate.FindingFilter{
			Repository: repo,
			PRNumber:   input.PRNumber,
			Status:     reviewstate.FindingStatusOpen,
		})
		if err != nil {
			return nil, nil, fmt.Errorf("load prior open findings for reconciliation: %w", err)
		}
	}

	rawFindings := convertParsedFindings(reviewID, repo, input.PRNumber, input.Parsed, now)
	dispositions := mergeBuckbotDispositions(input.Parsed, input.Dispositions)
	reconciled := reviewstate.ReconcileFindings(priorOpen, rawFindings, dispositions, rec.HeadSHA)

	if err := store.SaveReview(ctx, rec, reconciled.NetNewFindings, reconciled.Transitions...); err != nil {
		return nil, nil, fmt.Errorf("save completed review %s: %w", rec.ID, err)
	}
	return &rec, &reconciled, nil
}

func buildBuckbotThreadQAPrompt(
	ctx context.Context,
	store *reviewstate.Store,
	repository string,
	prNumber int,
	commentBody string,
	botHandle string,
	evidenceExcerpt string,
	history []reviewstate.ThreadComment,
) (*reviewstate.MentionCommand, string, bool, error) {
	cmd, ok := reviewstate.ParseMentionCommand(commentBody, botHandle)
	if !ok {
		return nil, "", false, nil
	}

	var review *reviewstate.ReviewRecord
	var findings []reviewstate.Finding
	if store != nil && strings.TrimSpace(repository) != "" && prNumber > 0 {
		rec, _, err := store.LatestPRReview(ctx, repository, prNumber)
		if err != nil && !errors.Is(err, reviewstate.ErrNotFound) {
			return nil, "", false, fmt.Errorf("load review for Q&A %s#%d: %w", repository, prNumber, err)
		}
		review = rec
		findings, err = store.ListFindings(ctx, reviewstate.FindingFilter{
			Repository: repository,
			PRNumber:   prNumber,
		})
		if err != nil {
			return nil, "", false, fmt.Errorf("load findings for Q&A %s#%d: %w", repository, prNumber, err)
		}
	}

	prompt := reviewstate.BuildThreadQAPrompt(reviewstate.ThreadQARequest{
		Review:          review,
		Findings:        findings,
		EvidenceExcerpt: evidenceExcerpt,
		ThreadHistory:   history,
		Question:        cmd.Argument,
		Command:         cmd.Command,
		BotHandle:       botHandle,
	})
	return cmd, prompt, true, nil
}

func buckbotReviewVerdict(parsed *commands.ParsedReview) string {
	if parsed == nil {
		return "INCOMPLETE"
	}
	if parsed.Approved {
		return "APPROVE"
	}
	if parsed.HasBlockers() {
		return "CHANGES_REQUESTED"
	}
	return "COMMENT"
}

func buckbotReviewSummary(parsed *commands.ParsedReview) string {
	if parsed == nil {
		return ""
	}
	return strings.TrimSpace(parsed.Summary)
}

func buckbotVerificationStatus(parsed *commands.ParsedReview) string {
	if parsed == nil {
		return "UNKNOWN"
	}
	build := parsed.BuildVerification
	test := parsed.TestVerification
	switch {
	case build == commands.VerificationFail || test == commands.VerificationFail:
		return "FAIL"
	case build == commands.VerificationPass && test == commands.VerificationPass:
		return "PASS"
	case build == commands.VerificationPass && test == commands.VerificationNotApplicable:
		return "PASS"
	case build == commands.VerificationPending || test == commands.VerificationPending:
		return "PENDING"
	case build == commands.VerificationNotRun || test == commands.VerificationNotRun:
		return "NOT_RUN"
	case build != "":
		return string(build)
	case test != "":
		return string(test)
	default:
		return "UNKNOWN"
	}
}

func convertParsedFindings(reviewID, repo string, prNumber int, parsed *commands.ParsedReview, now time.Time) []reviewstate.Finding {
	if parsed == nil || len(parsed.Findings) == 0 {
		return nil
	}
	out := make([]reviewstate.Finding, 0, len(parsed.Findings))
	for _, f := range parsed.Findings {
		id := strings.TrimSpace(f.ID)
		if id == "" {
			id = uuid.NewString()
		} else {
			// Scope per review so identical parsed IDs like FINDING-001 across pushes do not collide.
			id = reviewID + ":" + id
		}
		category := "review"
		bodyParts := make([]string, 0, 3)
		if v := strings.TrimSpace(f.Evidence); v != "" {
			bodyParts = append(bodyParts, v)
		}
		if v := strings.TrimSpace(f.Impact); v != "" {
			bodyParts = append(bodyParts, "Impact: "+v)
		}
		if v := strings.TrimSpace(f.Fix); v != "" {
			bodyParts = append(bodyParts, "Fix: "+v)
		}
		out = append(out, reviewstate.Finding{
			ID:          id,
			ReviewID:    reviewID,
			Repository:  repo,
			PRNumber:    prNumber,
			Fingerprint: reviewstate.FindingFingerprint(f.File, category, f.Title),
			Path:        f.File,
			Line:        f.Line,
			Severity:    strings.ToLower(strings.TrimSpace(string(f.Severity))),
			Category:    category,
			Title:       strings.TrimSpace(f.Title),
			Body:        strings.Join(bodyParts, "\n"),
			Status:      reviewstate.FindingStatusOpen,
			CreatedAt:   now,
			UpdatedAt:   now,
		})
	}
	return out
}

func mergeBuckbotDispositions(parsed *commands.ParsedReview, explicit map[string]string) map[string]string {
	merged := make(map[string]string, len(explicit))
	if parsed != nil {
		for _, entry := range parsed.FeedbackEntries {
			id := strings.TrimSpace(entry.ID)
			if id == "" {
				continue
			}
			switch entry.Status {
			case commands.FeedbackAddressed:
				merged[id] = reviewstate.FindingStatusResolved
			case commands.FeedbackDisputed:
				merged[id] = reviewstate.FindingStatusDismissed
			case commands.FeedbackUnresolved:
				merged[id] = reviewstate.FindingStatusOpen
			}
		}
	}
	for k, v := range explicit {
		merged[k] = v
	}
	return merged
}
