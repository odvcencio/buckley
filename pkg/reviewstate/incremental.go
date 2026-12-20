package reviewstate

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"sort"
	"strings"
	"unicode/utf8"
)

const (
	// DefaultMaxInterdiffBytes caps the interdiff embedded in IncrementalScope.
	DefaultMaxInterdiffBytes = 256 * 1024

	// maxGitOutputBytes bounds output retained from a single git command.
	maxGitOutputBytes = 16 * 1024 * 1024

	FallbackNone             = ""
	FallbackNoPriorReview    = "no_prior_review"
	FallbackHistoryRewritten = "history_rewritten"
)

// IncrementalScope describes whether a push can be reviewed incrementally against
// a prior review and partitions prior open findings into touched vs untouched.
type IncrementalScope struct {
	Incremental           bool
	FallbackReason        string
	PriorReviewID         string
	PreviousHeadSHA       string
	NewHeadSHA            string
	ChangedFiles          []string
	Interdiff             string
	InterdiffTruncated    bool
	TouchedOpenFindings   []Finding
	UntouchedOpenFindings []Finding
}

// FindingTransition records a status change for an existing prior finding.
type FindingTransition struct {
	FindingID     string
	Fingerprint   string
	OldStatus     string
	NewStatus     string
	ResolvedInSHA string
}

// ReconcileResult holds the deduplicated net-new findings and status transitions
// produced when reconciling an incremental review pass against prior findings.
type ReconcileResult struct {
	NetNewFindings  []Finding
	Transitions     []FindingTransition
	CarriedForward  []Finding
	SuppressedCount int
}

// ComputeIncrementalScope inspects git ancestry and interdiff between prior.HeadSHA
// and newHeadSHA. If prior is nil or history was force-pushed (prior.HeadSHA is not
// an ancestor of newHeadSHA), it falls back cleanly to a full-PR review scope.
func ComputeIncrementalScope(
	ctx context.Context,
	repoDir string,
	prior *ReviewRecord,
	priorFindings []Finding,
	newHeadSHA string,
) (*IncrementalScope, error) {
	return computeIncrementalScope(ctx, repoDir, prior, priorFindings, newHeadSHA, DefaultMaxInterdiffBytes)
}

func computeIncrementalScope(
	ctx context.Context,
	repoDir string,
	prior *ReviewRecord,
	priorFindings []Finding,
	newHeadSHA string,
	maxDiffBytes int,
) (*IncrementalScope, error) {
	repoDir = strings.TrimSpace(repoDir)
	if repoDir == "" {
		return nil, fmt.Errorf("reviewstate: repo directory is required")
	}
	newHeadSHA = strings.TrimSpace(newHeadSHA)
	if newHeadSHA == "" {
		return nil, fmt.Errorf("reviewstate: new head SHA is required")
	}
	if maxDiffBytes <= 0 {
		maxDiffBytes = DefaultMaxInterdiffBytes
	}

	openPrior := filterOpenFindings(priorFindings)

	if prior == nil || strings.TrimSpace(prior.HeadSHA) == "" {
		return &IncrementalScope{
			Incremental:         false,
			FallbackReason:      FallbackNoPriorReview,
			NewHeadSHA:          newHeadSHA,
			TouchedOpenFindings: openPrior,
		}, nil
	}

	priorHeadSHA := strings.TrimSpace(prior.HeadSHA)
	scope := &IncrementalScope{
		PriorReviewID:   prior.ID,
		PreviousHeadSHA: priorHeadSHA,
		NewHeadSHA:      newHeadSHA,
	}

	// Ensure repoDir is a valid git repository and newHeadSHA resolves to a commit.
	if _, err := runGit(ctx, repoDir, "rev-parse", "--verify", newHeadSHA+"^{commit}"); err != nil {
		return nil, fmt.Errorf("reviewstate: verify new head %q: %w", newHeadSHA, err)
	}

	isAncestor, err := gitIsAncestor(ctx, repoDir, priorHeadSHA, newHeadSHA)
	if err != nil {
		return nil, fmt.Errorf("reviewstate: check git ancestry %s..%s: %w", shortSHA(priorHeadSHA), shortSHA(newHeadSHA), err)
	}
	if !isAncestor {
		scope.Incremental = false
		scope.FallbackReason = FallbackHistoryRewritten
		scope.TouchedOpenFindings = openPrior
		return scope, nil
	}

	rangeSpec := priorHeadSHA + ".." + newHeadSHA
	namesOut, err := runGit(ctx, repoDir, "diff", "--name-only", rangeSpec)
	if err != nil {
		return nil, fmt.Errorf("reviewstate: compute interdiff file list %s: %w", rangeSpec, err)
	}
	changedFiles := parseChangedFileList(namesOut)
	changedSet := make(map[string]struct{}, len(changedFiles))
	for _, f := range changedFiles {
		changedSet[f] = struct{}{}
	}

	diffOut, err := runGit(ctx, repoDir, "diff", rangeSpec)
	if err != nil {
		return nil, fmt.Errorf("reviewstate: compute interdiff %s: %w", rangeSpec, err)
	}
	boundedDiff, truncated := boundUTF8String(diffOut, maxDiffBytes)

	var touched, untouched []Finding
	for _, f := range openPrior {
		normPath := normalizePath(f.Path)
		if normPath == "" {
			if len(changedFiles) > 0 {
				touched = append(touched, f)
			} else {
				untouched = append(untouched, f)
			}
			continue
		}
		if _, ok := changedSet[normPath]; ok {
			touched = append(touched, f)
		} else {
			untouched = append(untouched, f)
		}
	}

	scope.Incremental = true
	scope.FallbackReason = FallbackNone
	scope.ChangedFiles = changedFiles
	scope.Interdiff = boundedDiff
	scope.InterdiffTruncated = truncated
	scope.TouchedOpenFindings = touched
	scope.UntouchedOpenFindings = untouched
	return scope, nil
}

// BuildIncrementalPrompt builds a structured prompt instructing the reviewer to
// review only the interdiff and emit explicit dispositions (resolved / still_open)
// for each touched prior finding ID.
func BuildIncrementalPrompt(scope *IncrementalScope) string {
	if scope == nil {
		return ""
	}
	var sb strings.Builder

	if !scope.Incremental {
		sb.WriteString("## Full Pull Request Re-Review\n\n")
		if scope.FallbackReason != "" {
			fmt.Fprintf(&sb, "Incremental re-review fell back to full PR review (reason: `%s`).\n\n", scope.FallbackReason)
		}
		if len(scope.TouchedOpenFindings) > 0 {
			sb.WriteString("### Prior Open Findings to Re-Verify\n")
			writePromptFindingsList(&sb, scope.TouchedOpenFindings)
			sb.WriteString("\nFor each prior finding ID above, emit an explicit disposition: `resolved` or `still_open`.\n")
		}
		return strings.TrimSpace(sb.String())
	}

	sb.WriteString("## Incremental Push-to-Push Re-Review\n\n")
	fmt.Fprintf(&sb, "Commit range: `%s..%s`\n\n", shortSHA(scope.PreviousHeadSHA), shortSHA(scope.NewHeadSHA))
	sb.WriteString("### Instructions\n")
	sb.WriteString("1. Review ONLY the interdiff below. Do not re-review unchanged files.\n")
	sb.WriteString("2. Report ONLY net-new defects introduced or exposed by this push.\n")
	sb.WriteString("3. For every touched prior finding listed below, emit an explicit disposition using its exact ID: `resolved` (verified fixed in this interdiff) or `still_open` (issue remains).\n")
	sb.WriteString("4. Do NOT re-comment on carried-forward untouched findings.\n\n")

	sb.WriteString("### Changed Files in Interdiff\n")
	if len(scope.ChangedFiles) == 0 {
		sb.WriteString("- (none)\n")
	} else {
		for _, f := range scope.ChangedFiles {
			fmt.Fprintf(&sb, "- `%s`\n", f)
		}
	}
	sb.WriteString("\n")

	sb.WriteString("### Touched Prior Open Findings (Disposition Required)\n")
	if len(scope.TouchedOpenFindings) == 0 {
		sb.WriteString("- (none)\n")
	} else {
		writePromptFindingsList(&sb, scope.TouchedOpenFindings)
		sb.WriteString("\nEmit dispositions in the exact format:\n")
		for _, f := range scope.TouchedOpenFindings {
			fmt.Fprintf(&sb, "- `%s`: `resolved` | `still_open` — <brief verification note>\n", f.ID)
		}
	}
	sb.WriteString("\n")

	if len(scope.UntouchedOpenFindings) > 0 {
		fmt.Fprintf(&sb, "### Carried-Forward Untouched Open Findings (%d — Do Not Re-Comment)\n", len(scope.UntouchedOpenFindings))
		for _, f := range scope.UntouchedOpenFindings {
			loc := formatFindingLocation(f.Path, f.Line)
			fmt.Fprintf(&sb, "- `%s` [%s] %s — %s\n", f.ID, fallbackText(f.Severity, "unknown"), loc, f.Title)
		}
		sb.WriteString("\n")
	}

	sb.WriteString("### Interdiff\n")
	if strings.TrimSpace(scope.Interdiff) == "" {
		sb.WriteString("(empty interdiff)\n")
	} else {
		sb.WriteString("```diff\n")
		sb.WriteString(scope.Interdiff)
		if !strings.HasSuffix(scope.Interdiff, "\n") {
			sb.WriteString("\n")
		}
		sb.WriteString("```\n")
		if scope.InterdiffTruncated {
			sb.WriteString("\n_Note: Interdiff was truncated to fit context bounds._\n")
		}
	}

	return strings.TrimSpace(sb.String())
}

// ReconcileFindings deduplicates new findings by fingerprint against prior open findings,
// marks verified fixes resolved with resolved_in_sha, suppresses duplicate comments for
// unchanged open findings, and returns only net-new findings and status transitions.
func ReconcileFindings(
	priorFindings []Finding,
	newFindings []Finding,
	dispositions map[string]string,
	newHeadSHA string,
) ReconcileResult {
	newHeadSHA = strings.TrimSpace(newHeadSHA)
	result := ReconcileResult{}

	activeOpenFingerprints := make(map[string]struct{})
	for _, pf := range priorFindings {
		status := strings.ToLower(strings.TrimSpace(pf.Status))
		if status == "" {
			status = FindingStatusOpen
		}
		if status != FindingStatusOpen {
			continue
		}

		fp := strings.TrimSpace(pf.Fingerprint)
		if fp == "" {
			fp = FindingFingerprint(pf.Path, pf.Category, pf.Title)
			pf.Fingerprint = fp
		}

		disp := lookupDisposition(dispositions, pf.ID, fp)
		switch disp {
		case FindingStatusResolved:
			result.Transitions = append(result.Transitions, FindingTransition{
				FindingID:     pf.ID,
				Fingerprint:   fp,
				OldStatus:     FindingStatusOpen,
				NewStatus:     FindingStatusResolved,
				ResolvedInSHA: newHeadSHA,
			})
		case FindingStatusDismissed:
			result.Transitions = append(result.Transitions, FindingTransition{
				FindingID:     pf.ID,
				Fingerprint:   fp,
				OldStatus:     FindingStatusOpen,
				NewStatus:     FindingStatusDismissed,
				ResolvedInSHA: newHeadSHA,
			})
		default:
			pf.Status = FindingStatusOpen
			result.CarriedForward = append(result.CarriedForward, pf)
			activeOpenFingerprints[fp] = struct{}{}
		}
	}

	seenNewFingerprints := make(map[string]struct{}, len(newFindings))
	for _, nf := range newFindings {
		nf.Path = normalizePath(nf.Path)
		fp := strings.TrimSpace(nf.Fingerprint)
		if fp == "" {
			fp = FindingFingerprint(nf.Path, nf.Category, nf.Title)
		}
		nf.Fingerprint = fp

		if _, exists := activeOpenFingerprints[fp]; exists {
			result.SuppressedCount++
			continue
		}
		if _, dup := seenNewFingerprints[fp]; dup {
			result.SuppressedCount++
			continue
		}
		if strings.TrimSpace(nf.Status) == "" {
			nf.Status = FindingStatusOpen
		}
		seenNewFingerprints[fp] = struct{}{}
		result.NetNewFindings = append(result.NetNewFindings, nf)
	}

	return result
}

func lookupDisposition(dispositions map[string]string, findingID, fingerprint string) string {
	if len(dispositions) == 0 {
		return ""
	}
	raw, ok := dispositions[findingID]
	if !ok && fingerprint != "" {
		raw, ok = dispositions[fingerprint]
	}
	if !ok {
		return ""
	}
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "resolved", "fixed", "addressed":
		return FindingStatusResolved
	case "dismissed", "wontfix", "disputed":
		return FindingStatusDismissed
	case "still_open", "open", "unresolved":
		return FindingStatusOpen
	default:
		return ""
	}
}

func filterOpenFindings(findings []Finding) []Finding {
	var open []Finding
	for _, f := range findings {
		status := strings.ToLower(strings.TrimSpace(f.Status))
		if status == "" || status == FindingStatusOpen {
			open = append(open, f)
		}
	}
	return open
}

func writePromptFindingsList(sb *strings.Builder, findings []Finding) {
	for _, f := range findings {
		loc := formatFindingLocation(f.Path, f.Line)
		fmt.Fprintf(sb, "- `%s` [%s/%s] %s — %s",
			f.ID,
			fallbackText(f.Severity, "unknown"),
			fallbackText(f.Category, "general"),
			loc,
			f.Title,
		)
		if body := strings.TrimSpace(f.Body); body != "" {
			fmt.Fprintf(sb, "\n  Details: %s", normalizeWhitespace(body))
		}
		sb.WriteString("\n")
	}
}

func formatFindingLocation(path string, line int) string {
	path = normalizePath(path)
	switch {
	case path == "" && line <= 0:
		return "(PR-wide)"
	case line > 0:
		return fmt.Sprintf("`%s:%d`", path, line)
	default:
		return fmt.Sprintf("`%s`", path)
	}
}

func fallbackText(s, fallback string) string {
	if trimmed := strings.TrimSpace(s); trimmed != "" {
		return trimmed
	}
	return fallback
}

func shortSHA(sha string) string {
	sha = strings.TrimSpace(sha)
	if len(sha) > 12 {
		return sha[:12]
	}
	return sha
}

func parseChangedFileList(out string) []string {
	seen := make(map[string]struct{})
	var files []string
	for _, line := range strings.Split(out, "\n") {
		p := normalizePath(line)
		if p == "" {
			continue
		}
		if _, dup := seen[p]; dup {
			continue
		}
		seen[p] = struct{}{}
		files = append(files, p)
	}
	sort.Strings(files)
	return files
}

func boundUTF8String(s string, maxBytes int) (string, bool) {
	if len(s) <= maxBytes {
		return s, false
	}
	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut], true
}

func gitIsAncestor(ctx context.Context, repoDir, ancestorSHA, descendantSHA string) (bool, error) {
	cmd := exec.CommandContext(ctx, "git", "-C", repoDir, "merge-base", "--is-ancestor", ancestorSHA, descendantSHA)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	err := cmd.Run()
	if err == nil {
		return true, nil
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		switch exitErr.ExitCode() {
		case 1:
			return false, nil
		case 128:
			// Prior commit is missing from local history (e.g., force-pushed and pruned).
			if _, verifyErr := runGit(ctx, repoDir, "rev-parse", "--verify", ancestorSHA+"^{commit}"); verifyErr != nil {
				return false, nil
			}
		}
	}
	detail := strings.TrimSpace(stderr.String())
	if detail != "" {
		return false, fmt.Errorf("%w: %s", err, detail)
	}
	return false, err
}

func runGit(ctx context.Context, repoDir string, args ...string) (string, error) {
	fullArgs := append([]string{"-C", repoDir}, args...)
	cmd := exec.CommandContext(ctx, "git", fullArgs...)
	var stdout cappedBuffer
	stdout.limit = maxGitOutputBytes
	var stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		detail := strings.TrimSpace(stderr.String())
		if detail != "" {
			return "", fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, detail)
		}
		return "", fmt.Errorf("git %s: %w", strings.Join(args, " "), err)
	}
	return stdout.String(), nil
}

type cappedBuffer struct {
	data  []byte
	limit int
}

func (b *cappedBuffer) Write(p []byte) (int, error) {
	inputLen := len(p)
	remaining := b.limit - len(b.data)
	if remaining > 0 {
		if len(p) > remaining {
			p = p[:remaining]
		}
		b.data = append(b.data, p...)
	}
	// Report all bytes consumed so the child process can finish even when
	// its output exceeds the retained prefix.
	return inputLen, nil
}

func (b *cappedBuffer) String() string {
	return string(b.data)
}
