package commands

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	pathpkg "path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"m31labs.dev/buckley/pkg/diffsignal"
	"m31labs.dev/buckley/pkg/model"
	"m31labs.dev/buckley/pkg/tool"
	"m31labs.dev/buckley/pkg/transparency"
)

const (
	ReviewScopeBranch            = "branch"
	ReviewScopeChanges           = "changes"
	ReviewScopeWorktree          = "worktree"
	maxProjectFileInventoryBytes = 96 << 10
)

// BranchContext contains context for branch review.
type BranchContext struct {
	RepoRoot          string
	Branch            string
	BaseBranch        string
	HeadCommit        string
	BaseCommit        string
	Scope             string
	IncludesUnstaged  bool
	IncludesUntracked bool
	UntrackedFiles    []string
	ExcludedUntracked []string
	Files             []FileChange
	// GeneratedFiles are the changed paths classified as generated. They are
	// collapsed into GeneratedGroups and excluded from the Coverage ledger.
	GeneratedFiles    []string
	GeneratedGroups   []diffsignal.GeneratedGroup
	generated         []diffsignal.FileDiff
	Stats             DiffStats
	Diff              string
	Unstaged          string
	DiffTruncated     bool
	UnstagedTruncated bool
	ContextIncomplete bool
	RecentLog         string
	AgentsMD          string
	CanopyReview      string
	CanopyStatus      string
}

// addGenerated records the generated files that raw (a diff the review reads)
// changes.
func (c *BranchContext) addGenerated(raw string) {
	c.generated = mergeGeneratedFiles(c.generated, raw)
	c.GeneratedFiles = diffsignal.GeneratedFiles(c.generated)
	c.GeneratedGroups = diffsignal.GroupGenerated(c.generated)
}

// ProjectContext contains context for project review.
type ProjectContext struct {
	RepoRoot          string
	Branch            string
	HeadCommit        string
	Tree              string
	TrackedFiles      []string
	UntrackedFiles    []string
	IncludesUntracked bool
	ExcludedUntracked []string
	GoMod             string
	PackageJSON       string
	ReadmeMD          string
	AgentsMD          string
	RecentLog         string
	CanopySummary     string
	CanopyStatus      string
	CanopySummaryToon bool
	ContextIncomplete bool
}

// FileChange represents a file change.
type FileChange struct {
	Status  string
	Path    string
	OldPath string
}

// DiffStats contains diff statistics.
type DiffStats struct {
	Files      int
	Insertions int
	Deletions  int
}

// BranchContextOptions configures branch context assembly.
type BranchContextOptions struct {
	Context         context.Context
	MaxDiffBytes    int
	IncludeUnstaged bool
	// UntrackedPaths explicitly allowlists repository-relative untracked text
	// paths for model input. Callers must obtain clear user authorization.
	UntrackedPaths []string
	IncludeAgents  bool
	IncludeCanopy  bool
	BaseBranch     string
	Scope          string
	// CapturedUntracked is immutable worktree evidence supplied by the review
	// snapshot. A non-nil slice (including empty) is authoritative and prevents
	// a second live read from diverging from verification. When it is nil and
	// UntrackedPaths is non-empty, direct callers capture the explicit allowlist.
	CapturedUntracked []model.ReviewUntrackedFile
	// CapturedExcludedUntracked records repository-relative paths rejected by
	// automatic snapshot filtering so prompts can disclose the boundary without
	// exposing file contents.
	CapturedExcludedUntracked []string
}

// DefaultBranchContextOptions returns sensible defaults.
func DefaultBranchContextOptions() BranchContextOptions {
	return BranchContextOptions{
		MaxDiffBytes:    diffsignal.ReviewDiffBudget,
		IncludeUnstaged: true,
		IncludeAgents:   true,
		IncludeCanopy:   true,
		BaseBranch:      "",
		Scope:           ReviewScopeWorktree,
	}
}

// ProjectContextOptions configures project context assembly.
type ProjectContextOptions struct {
	Context       context.Context
	MaxTreeDepth  int
	IncludeAgents bool
	IncludeCanopy bool
}

// DefaultProjectContextOptions returns sensible defaults.
func DefaultProjectContextOptions() ProjectContextOptions {
	return ProjectContextOptions{
		MaxTreeDepth:  2,
		IncludeAgents: true,
		IncludeCanopy: true,
	}
}

// resolveBranchUntrackedEvidence returns one immutable untracked boundary for
// the whole context assembly. A non-nil CapturedUntracked slice is authoritative
// even when empty; this is how callers prevent a second live read after the
// snapshot has already decided which paths are safe to expose.
func resolveBranchUntrackedEvidence(opts BranchContextOptions, root string) ([]model.ReviewUntrackedFile, []string, bool, error) {
	if opts.CapturedUntracked != nil {
		if len(opts.UntrackedPaths) > 0 {
			if err := validateCapturedReviewUntracked(opts.UntrackedPaths, opts.CapturedUntracked); err != nil {
				return nil, nil, false, err
			}
		}
		return opts.CapturedUntracked, append([]string(nil), opts.CapturedExcludedUntracked...), true, nil
	}
	if len(opts.UntrackedPaths) == 0 {
		return nil, nil, false, nil
	}
	captureCtx := opts.Context
	if captureCtx == nil {
		captureCtx = context.Background()
	}
	untracked, err := model.CaptureReviewUntrackedFiles(captureCtx, root, opts.UntrackedPaths)
	if err != nil {
		return nil, nil, false, fmt.Errorf("capture reviewable untracked files: %w", err)
	}
	return untracked, nil, true, nil
}

func setBranchUntrackedBoundary(ctx *BranchContext, files []model.ReviewUntrackedFile, excluded []string, enabled bool) {
	if ctx == nil {
		return
	}
	ctx.IncludesUntracked = enabled
	ctx.UntrackedFiles = ctx.UntrackedFiles[:0]
	for _, file := range files {
		ctx.UntrackedFiles = append(ctx.UntrackedFiles, file.Path)
	}
	ctx.ExcludedUntracked = append(ctx.ExcludedUntracked[:0], excluded...)
	sort.Strings(ctx.UntrackedFiles)
	sort.Strings(ctx.ExcludedUntracked)
}

// AssembleBranchContext gathers context for branch review.
func AssembleBranchContext(opts BranchContextOptions) (*BranchContext, *transparency.ContextAudit, error) {
	audit := transparency.NewContextAudit()
	ctx := &BranchContext{}

	root, err := reviewGitOutput("rev-parse", "--show-toplevel")
	if err != nil {
		return nil, nil, fmt.Errorf("not in a git repository: %w", err)
	}
	ctx.RepoRoot = strings.TrimSpace(root)

	branch, _ := reviewGitOutputAt(ctx.RepoRoot, "rev-parse", "--abbrev-ref", "HEAD")
	ctx.Branch = strings.TrimSpace(branch)
	audit.Add("branch", reviewEstimateTokens(ctx.Branch))

	ctx.HeadCommit, err = resolveReviewCommit(ctx.RepoRoot, "HEAD")
	if err != nil {
		return nil, nil, fmt.Errorf("resolve review HEAD: %w", err)
	}
	audit.Add("head commit", reviewEstimateTokens(ctx.HeadCommit))

	ctx.Scope = normalizeReviewScope(opts.Scope)
	ctx.IncludesUnstaged = opts.IncludeUnstaged
	if len(opts.UntrackedPaths) > 0 && (!opts.IncludeUnstaged || ctx.Scope != ReviewScopeWorktree) {
		return nil, nil, fmt.Errorf("untracked review input requires worktree scope with unstaged changes enabled")
	}
	audit.Add("review scope", reviewEstimateTokens(ctx.Scope))

	requestedBaseBranch := strings.TrimSpace(opts.BaseBranch)
	ctx.BaseBranch = requestedBaseBranch
	var resolvedBaseCommit string
	if ctx.Scope != ReviewScopeChanges {
		ctx.BaseBranch, resolvedBaseCommit = resolveBranchReviewBase(ctx.RepoRoot, ctx.BaseBranch)
	}
	if ctx.Scope == ReviewScopeChanges {
		ctx.BaseBranch = "(local changes)"
		ctx.BaseCommit = ctx.HeadCommit
	} else if resolvedBaseCommit != "" {
		// resolveBranchReviewBase already resolved this exact ref; avoid
		// repeating the identical `git rev-parse --verify`.
		ctx.BaseCommit = resolvedBaseCommit
	} else {
		ctx.BaseCommit, err = resolveReviewCommit(ctx.RepoRoot, ctx.BaseBranch)
		if err != nil {
			return nil, nil, fmt.Errorf("resolve review base %q: %w", ctx.BaseBranch, err)
		}
	}
	if ctx.BaseBranch != "" {
		auditName := "base branch"
		if requestedBaseBranch != "" && ctx.BaseBranch != requestedBaseBranch {
			auditName = fmt.Sprintf("base branch (%s -> %s; upstream ahead)", requestedBaseBranch, ctx.BaseBranch)
		}
		audit.Add(auditName, reviewEstimateTokens(ctx.BaseBranch))
	}
	if ctx.BaseCommit != "" {
		audit.Add("base commit", reviewEstimateTokens(ctx.BaseCommit))
	}

	if ctx.Scope == ReviewScopeChanges {
		untracked, excluded, includesUntracked, err := resolveBranchUntrackedEvidence(opts, ctx.RepoRoot)
		if err != nil {
			return nil, nil, err
		}
		setBranchUntrackedBoundary(ctx, untracked, excluded, includesUntracked)

		nameStatus, err := localNameStatus(ctx.RepoRoot, opts.IncludeUnstaged)
		if err != nil {
			return nil, nil, fmt.Errorf("failed to get local changed files: %w", err)
		}
		nameStatus = appendReviewUntrackedNameStatus(nameStatus, untracked)
		ctx.Files = parseNameStatus(nameStatus)
		audit.Add("changed files", reviewEstimateTokens(nameStatus))

		diffBytes := opts.MaxDiffBytes
		if len(untracked) > 0 {
			// Append immutable untracked patches before prioritization so the
			// shared diff budget accounts for tracked and new files together.
			diffBytes = 0
		}
		diff, rawTruncated, err := localDiff(ctx.RepoRoot, diffBytes, opts.IncludeUnstaged)
		if err != nil {
			return nil, nil, fmt.Errorf("failed to get local diff: %w", err)
		}
		diff = appendReviewUntrackedDiff(diff, untracked)
		ctx.addGenerated(diff)
		diffRes := diffsignal.Prioritize(diff, opts.MaxDiffBytes)
		ctx.Diff = diffRes.Context
		ctx.DiffTruncated = rawTruncated || diffRes.Truncated
		diffTokens := reviewEstimateTokens(ctx.Diff)
		if ctx.DiffTruncated {
			audit.AddTruncated("local changes", diffTokens, opts.MaxDiffBytes/4)
		} else {
			audit.Add("local changes", diffTokens)
		}

		ctx.Stats = getLocalDiffStats(ctx.RepoRoot, opts.IncludeUnstaged)
		for _, file := range untracked {
			ctx.Stats.Insertions += file.Insertions
		}
		ctx.Stats.Files = len(ctx.Files)
	} else {
		nameStatus, err := reviewGitOutputAt(ctx.RepoRoot, "diff", "--name-status", ctx.BaseCommit+"..."+ctx.HeadCommit, "--")
		if err != nil {
			nameStatus, err = reviewGitOutputAt(ctx.RepoRoot, "diff", "--name-status", ctx.BaseCommit, ctx.HeadCommit, "--")
			if err != nil {
				return nil, nil, fmt.Errorf("failed to get changed files: %w", err)
			}
		}
		ctx.Files = parseNameStatus(nameStatus)
		audit.Add("changed files", reviewEstimateTokens(nameStatus))

		diff, rawTruncated, err := reviewGitOutputLimitedAt(ctx.RepoRoot, diffsignal.MaxParseBytes, "diff", ctx.BaseCommit+"..."+ctx.HeadCommit, "--")
		if err != nil {
			diff, rawTruncated, err = reviewGitOutputLimitedAt(ctx.RepoRoot, diffsignal.MaxParseBytes, "diff", ctx.BaseCommit, ctx.HeadCommit, "--")
		}
		if err != nil {
			return nil, nil, fmt.Errorf("failed to get diff: %w", err)
		}
		ctx.addGenerated(diff)
		diffRes := diffsignal.Prioritize(diff, opts.MaxDiffBytes)
		ctx.Diff = diffRes.Context
		ctx.DiffTruncated = rawTruncated || diffRes.Truncated
		diffTokens := reviewEstimateTokens(ctx.Diff)
		if ctx.DiffTruncated {
			audit.AddTruncated("git diff", diffTokens, opts.MaxDiffBytes/4)
		} else {
			audit.Add("git diff", diffTokens)
		}

		ctx.Stats = getDiffStats(ctx.RepoRoot, ctx.BaseCommit, ctx.HeadCommit)
		if ctx.Stats.Files == 0 {
			ctx.Stats.Files = len(ctx.Files)
		}

		if ctx.Scope == ReviewScopeWorktree {
			// Worktree review always includes staged changes. Safe untracked
			// evidence is supplied by the immutable snapshot when enabled, or is
			// captured from an explicit allowlist for direct callers.
			untracked, excluded, includesUntracked, err := resolveBranchUntrackedEvidence(opts, ctx.RepoRoot)
			if err != nil {
				return nil, nil, err
			}
			setBranchUntrackedBoundary(ctx, untracked, excluded, includesUntracked)
			localStatus, err := localNameStatus(ctx.RepoRoot, opts.IncludeUnstaged)
			if err != nil {
				return nil, nil, fmt.Errorf("failed to get worktree changed files: %w", err)
			}
			localStatus = appendReviewUntrackedNameStatus(localStatus, untracked)
			if strings.TrimSpace(localStatus) != "" {
				ctx.Files = mergeFileChanges(ctx.Files, parseNameStatus(localStatus))
			}
			localStats := getLocalDiffStats(ctx.RepoRoot, opts.IncludeUnstaged)
			for _, file := range untracked {
				localStats.Files++
				localStats.Insertions += file.Insertions
			}
			ctx.Stats.Files = len(ctx.Files)
			ctx.Stats.Insertions += localStats.Insertions
			ctx.Stats.Deletions += localStats.Deletions
			localChanges, localRawTrunc, err := localDiff(ctx.RepoRoot, 0, opts.IncludeUnstaged)
			if err != nil {
				return nil, nil, fmt.Errorf("failed to get worktree diff: %w", err)
			}
			localChanges = appendReviewUntrackedDiff(localChanges, untracked)
			if strings.TrimSpace(localChanges) != "" {
				// Reserve space for the truncation marker so appending it never
				// pushes ctx.Unstaged past MaxDiffBytes (marker is 16 bytes).
				const truncMarker = "\n... (truncated)"
				unstagedBudget := opts.MaxDiffBytes
				if unstagedBudget > len(truncMarker) {
					unstagedBudget -= len(truncMarker)
				}
				ctx.addGenerated(localChanges)
				unstagedRes := diffsignal.Prioritize(localChanges, unstagedBudget)
				ctx.Unstaged = unstagedRes.Context
				ctx.UnstagedTruncated = localRawTrunc || unstagedRes.Truncated
				if ctx.UnstagedTruncated {
					ctx.Unstaged += truncMarker
					audit.AddTruncated("worktree changes", reviewEstimateTokens(ctx.Unstaged), opts.MaxDiffBytes/4)
				} else {
					audit.Add("worktree changes", reviewEstimateTokens(ctx.Unstaged))
				}
			}
		}
	}

	enrichBranchReviewContext(opts, ctx, audit)

	return ctx, audit, nil
}

func enrichBranchReviewContext(opts BranchContextOptions, ctx *BranchContext, audit *transparency.ContextAudit) {
	if opts.IncludeCanopy {
		ctx.CanopyReview, ctx.CanopyStatus = collectCanopyReview(opts.Context, ctx.RepoRoot, ctx.BaseCommit)
		if ctx.CanopyReview != "" {
			audit.Add("canopy structural review", reviewEstimateTokens(ctx.CanopyReview))
		}
	}

	logArgs := []string{"log", "--oneline", "--max-count=10", ctx.HeadCommit}
	if ctx.Scope != ReviewScopeChanges {
		logArgs = []string{"log", "--oneline", "--max-count=10", ctx.BaseCommit + ".." + ctx.HeadCommit}
	}
	log, _ := reviewGitOutputAt(ctx.RepoRoot, logArgs...)
	if strings.TrimSpace(log) != "" {
		ctx.RecentLog = log
		audit.Add("recent commits", reviewEstimateTokens(log))
	}

	if opts.IncludeAgents {
		index, err := reviewBranchAgentsPathIndex(ctx, opts.IncludeUnstaged)
		if err != nil {
			ctx.ContextIncomplete = true
			audit.Add("AGENTS.md (unavailable)", 0)
		} else {
			ctx.AgentsMD, ctx.ContextIncomplete = assembleReviewAgentsContext(
				nestedBranchAgentsCandidates(ctx.Files),
				func(path string, maxBytes int) (string, bool, error) {
					return readBranchSnapshotFile(ctx, opts.IncludeUnstaged, index, path, maxBytes)
				},
				audit,
			)
		}
	}
}

// AssembleProjectContext gathers context for project review.
func AssembleProjectContext(opts ProjectContextOptions) (*ProjectContext, *transparency.ContextAudit, error) {
	audit := transparency.NewContextAudit()
	ctx := &ProjectContext{}

	root, err := reviewGitOutput("rev-parse", "--show-toplevel")
	if err != nil {
		return nil, nil, fmt.Errorf("not in a git repository: %w", err)
	}
	ctx.RepoRoot = strings.TrimSpace(root)

	branch, _ := reviewGitOutputAt(ctx.RepoRoot, "rev-parse", "--abbrev-ref", "HEAD")
	ctx.Branch = strings.TrimSpace(branch)
	audit.Add("branch", reviewEstimateTokens(ctx.Branch))

	ctx.HeadCommit, err = resolveReviewCommit(ctx.RepoRoot, "HEAD")
	if err != nil {
		return nil, nil, fmt.Errorf("resolve project review HEAD: %w", err)
	}
	audit.Add("head commit", reviewEstimateTokens(ctx.HeadCommit))

	trackedFiles, err := trackedProjectFiles(ctx.RepoRoot)
	if err != nil {
		return nil, nil, fmt.Errorf("enumerate tracked project files: %w", err)
	}
	tracked := make(map[string]struct{}, len(trackedFiles))
	for _, path := range trackedFiles {
		tracked[path] = struct{}{}
	}

	tree := buildTrackedTree(trackedFiles, opts.MaxTreeDepth)
	if len(trackedFiles) > 0 {
		ctx.TrackedFiles = trackedFiles
	}
	if tree != "" {
		ctx.Tree = tree
		audit.Add("directory tree", reviewEstimateTokens(tree))
	}

	if content, truncated, readErr := readTrackedProjectFile(ctx.RepoRoot, tracked, "go.mod", 5_000); readErr != nil {
		ctx.ContextIncomplete = true
		audit.Add("go.mod (unavailable)", 0)
	} else if truncated {
		ctx.GoMod = content
		ctx.ContextIncomplete = true
		audit.AddTruncated("go.mod", reviewEstimateTokens(content), reviewEstimateTokens(content)+1)
	} else if content != "" {
		ctx.GoMod = content
		audit.Add("go.mod", reviewEstimateTokens(content))
	}

	if content, truncated, readErr := readTrackedProjectFile(ctx.RepoRoot, tracked, "package.json", 5_000); readErr != nil {
		ctx.ContextIncomplete = true
		audit.Add("package.json (unavailable)", 0)
	} else if truncated {
		ctx.PackageJSON = content
		ctx.ContextIncomplete = true
		audit.AddTruncated("package.json", reviewEstimateTokens(content), reviewEstimateTokens(content)+1)
	} else if content != "" {
		ctx.PackageJSON = content
		audit.Add("package.json", reviewEstimateTokens(content))
	}

	if content, truncated, readErr := readTrackedProjectFile(ctx.RepoRoot, tracked, "README.md", 8_000); readErr != nil {
		ctx.ContextIncomplete = true
		audit.Add("README.md (unavailable)", 0)
	} else if truncated {
		ctx.ReadmeMD = content
		ctx.ContextIncomplete = true
		audit.AddTruncated("README.md", reviewEstimateTokens(content), reviewEstimateTokens(content)+1)
	} else if content != "" {
		ctx.ReadmeMD = content
		audit.Add("README.md", reviewEstimateTokens(content))
	}

	if opts.IncludeAgents {
		agents, incomplete := assembleReviewAgentsContext(
			nestedProjectAgentsCandidates(trackedFiles),
			func(path string, maxBytes int) (string, bool, error) {
				return readTrackedProjectFile(ctx.RepoRoot, tracked, path, maxBytes)
			},
			audit,
		)
		ctx.AgentsMD = agents
		ctx.ContextIncomplete = ctx.ContextIncomplete || incomplete
	}

	if opts.IncludeCanopy {
		ctx.CanopySummary, ctx.CanopyStatus = collectCanopyProjectSummary(opts.Context, ctx.RepoRoot)
		if ctx.CanopySummary != "" {
			ctx.CanopySummary, ctx.CanopySummaryToon = compactCanopyPrompt(ctx.CanopySummary, tool.NewResultCodec())
			audit.Add("Canopy project summary", reviewEstimateTokens(ctx.CanopySummary))
		} else {
			audit.Add("Canopy project summary ("+ctx.CanopyStatus+")", 0)
		}
	}

	log, _ := reviewGitOutputAt(ctx.RepoRoot, "log", "--oneline", "--max-count=5", ctx.HeadCommit)
	if strings.TrimSpace(log) != "" {
		ctx.RecentLog = log
		audit.Add("recent commits", reviewEstimateTokens(log))
	}

	return ctx, audit, nil
}

// BuildBranchPrompt builds the user prompt for branch review.
func BuildBranchPrompt(ctx *BranchContext) string {
	var sb strings.Builder

	sb.WriteString("## Repository Information\n\n")
	sb.WriteString("- **Root**: `.` (captured repository root; use repository-relative paths)\n")
	sb.WriteString(fmt.Sprintf("- **Branch**: %s\n", ctx.Branch))
	sb.WriteString(fmt.Sprintf("- **Head Commit**: `%s` (immutable)\n", ctx.HeadCommit))
	sb.WriteString(fmt.Sprintf("- **Base Ref**: %s (display only; do not re-resolve)\n", ctx.BaseBranch))
	sb.WriteString(fmt.Sprintf("- **Base Commit**: `%s` (immutable)\n", ctx.BaseCommit))
	sb.WriteString(fmt.Sprintf("- **Review Scope**: %s\n", defaultIfEmpty(ctx.Scope, ReviewScopeWorktree)))
	sb.WriteString(fmt.Sprintf("- **Diff Completeness**: %s\n", reviewCompleteness(ctx.DiffTruncated || ctx.UnstagedTruncated)))
	if ctx.ContextIncomplete {
		sb.WriteString("- **Context Completeness**: INCOMPLETE — project guidance was unavailable or truncated; do not approve\n")
	}
	sb.WriteString("- **Verification Identity**: use only the captured commit content and supplied diff; never resolve live branch refs\n")
	if ctx.IncludesUntracked {
		sb.WriteString("- **Included Local State**: explicitly opted-in filtered untracked text files (or automatic safe capture for this review mode; contents may still contain secrets)\n")
		sb.WriteString("- **Excluded Local State**: ignored, known secret-like, binary, symlink/non-regular untracked files; untracked AGENTS.md; and Git index-hidden assume-unchanged/skip-worktree edits\n")
	} else {
		sb.WriteString("- **Excluded Local State**: untracked files and Git index-hidden assume-unchanged/skip-worktree edits\n")
	}
	sb.WriteString("\n")

	if ctx.RecentLog != "" {
		sb.WriteString("## Commits on this Branch\n\n")
		sb.WriteString("```\n")
		sb.WriteString(ctx.RecentLog)
		sb.WriteString("\n```\n\n")
	}

	sb.WriteString("## Files Changed\n\n")
	sb.WriteString(fmt.Sprintf("**Summary**: %d files, +%d/-%d lines\n\n",
		ctx.Stats.Files, ctx.Stats.Insertions, ctx.Stats.Deletions))

	generatedPaths := make(map[string]struct{}, len(ctx.GeneratedFiles))
	for _, p := range ctx.GeneratedFiles {
		generatedPaths[p] = struct{}{}
	}
	sb.WriteString("```\n")
	for _, f := range ctx.Files {
		if _, generated := generatedPaths[f.Path]; generated {
			continue
		}
		sb.WriteString(fmt.Sprintf("%s\t%s\n", f.Status, f.Path))
	}
	sb.WriteString("```\n\n")
	sb.WriteString(generatedPromptSection(ctx.GeneratedGroups))
	changedPaths := make([]string, 0, len(ctx.Files))
	for _, file := range ctx.Files {
		changedPaths = append(changedPaths, file.Path)
	}
	appendReviewVerificationTargets(&sb, changedPaths, ctx.AgentsMD)

	if len(ctx.UntrackedFiles) > 0 || len(ctx.ExcludedUntracked) > 0 {
		sb.WriteString("## Worktree Boundary Inventory\n\n")
		sb.WriteString("These paths were captured or rejected by the immutable local-state boundary. Do not infer that an excluded path was inspected.\n\n")
		if len(ctx.UntrackedFiles) > 0 {
			sb.WriteString("### Included untracked text files\n\n```text\n")
			for _, path := range ctx.UntrackedFiles {
				sb.WriteString(path)
				sb.WriteByte('\n')
			}
			sb.WriteString("```\n\n")
		}
		if len(ctx.ExcludedUntracked) > 0 {
			sb.WriteString("### Excluded untracked paths\n\n```text\n")
			for _, path := range ctx.ExcludedUntracked {
				sb.WriteString(path)
				sb.WriteByte('\n')
			}
			sb.WriteString("```\n\n")
		}
	}

	if ctx.CanopyReview != "" {
		sb.WriteString("## Primary Structural Review (Canopy)\n\n")
		sb.WriteString("Use this diff-scoped structural evidence before opening additional files. Validate findings against the supplied diff and snapshot tools.\n\n")
		sb.WriteString("```json\n")
		sb.WriteString(ctx.CanopyReview)
		sb.WriteString("\n```\n\n")
	} else if ctx.CanopyStatus != "" {
		sb.WriteString("- **Canopy**: unavailable for this snapshot (" + ctx.CanopyStatus + ")\n\n")
	}

	sb.WriteString("## Full Diff\n\n")
	sb.WriteString("```diff\n")
	sb.WriteString(ctx.Diff)
	sb.WriteString("\n```\n\n")

	if ctx.Unstaged != "" {
		if ctx.IncludesUnstaged {
			sb.WriteString("## Worktree Changes (staged and unstaged)\n\n")
		} else {
			sb.WriteString("## Worktree Changes (staged only; unstaged excluded)\n\n")
		}
		sb.WriteString("```diff\n")
		sb.WriteString(ctx.Unstaged)
		sb.WriteString("\n```\n\n")
	}

	if ctx.AgentsMD != "" {
		sb.WriteString("## Project Guidelines (applicable AGENTS.md chain)\n\n")
		sb.WriteString(ctx.AgentsMD)
		sb.WriteString("\n\n")
	}

	return sb.String()
}

func reviewCompleteness(truncated bool) string {
	if truncated {
		return "TRUNCATED — do not approve without retrieving the omitted hunks"
	}
	return "COMPLETE"
}

// BuildProjectPrompt builds the user prompt for project review.
func BuildProjectPrompt(ctx *ProjectContext) string {
	var sb strings.Builder

	sb.WriteString("## Repository Information\n\n")
	sb.WriteString("- **Root**: `.` (captured repository root; use repository-relative paths)\n")
	sb.WriteString(fmt.Sprintf("- **Branch**: %s\n", ctx.Branch))
	sb.WriteString(fmt.Sprintf("- **Head Commit**: `%s` (immutable)\n", ctx.HeadCommit))
	if ctx.IncludesUntracked {
		sb.WriteString("- **Snapshot**: captured tracked worktree plus filtered non-ignored untracked text files; ignored and unsafe local state remains excluded\n")
		if len(ctx.ExcludedUntracked) > 0 {
			sb.WriteString(fmt.Sprintf("- **Excluded Local State**: %d untracked paths rejected by the review boundary; see the explicit inventory below\n", len(ctx.ExcludedUntracked)))
		}
	} else {
		sb.WriteString("- **Snapshot**: Git-visible tracked files only; untracked and index-hidden paths are intentionally excluded\n")
	}
	if ctx.ContextIncomplete {
		sb.WriteString("- **Context Completeness**: INCOMPLETE — tracked metadata was unavailable or truncated\n")
	}
	sb.WriteString("\n")

	if ctx.Tree != "" {
		sb.WriteString("## Project Structure\n\n")
		sb.WriteString("```\n")
		sb.WriteString(ctx.Tree)
		sb.WriteString("\n```\n\n")
	}

	if inventory := buildProjectFileInventory(ctx.TrackedFiles); inventory != "" {
		sb.WriteString("## Tracked File Inventory (review TOC)\n\n")
		sb.WriteString("This is the captured Git-visible inventory. Every path must be classified as inspected or explicitly excluded; if the inventory is marked truncated, use find_files before claiming complete coverage.\n\n")
		sb.WriteString("```text\n")
		sb.WriteString(inventory)
		sb.WriteString("\n```\n\n")
	}

	if len(ctx.UntrackedFiles) > 0 || len(ctx.ExcludedUntracked) > 0 {
		sb.WriteString("## Worktree Boundary Inventory\n\n")
		sb.WriteString("These paths are part of the immutable review boundary or were deliberately excluded by its safety policy. Do not infer that an excluded path was inspected.\n\n")
		if len(ctx.UntrackedFiles) > 0 {
			sb.WriteString("### Included untracked text files\n\n```text\n")
			for _, path := range ctx.UntrackedFiles {
				sb.WriteString(path)
				sb.WriteByte('\n')
			}
			sb.WriteString("```\n\n")
		}
		if len(ctx.ExcludedUntracked) > 0 {
			sb.WriteString("### Excluded untracked paths\n\n```text\n")
			for _, path := range ctx.ExcludedUntracked {
				sb.WriteString(path)
				sb.WriteByte('\n')
			}
			sb.WriteString("```\n\n")
		}
	}

	if ctx.CanopySummary != "" {
		sb.WriteString("## Primary Project Health Map (Canopy)\n\n")
		sb.WriteString("Use this abridged structural TOC as the repository navigation map: it includes major call sites, direct callers and callees for important flows, complexity hotspots, and structural coverage. Prioritize high-risk paths and boundaries, then expand it into exhaustive repository coverage. It is not a sampling limit and does not replace reading the captured files.\n\n")
		sb.WriteString("- **Source status**: " + ctx.CanopyStatus + "\n\n")
		if ctx.CanopySummaryToon {
			sb.WriteString("```text\n")
		} else {
			sb.WriteString("```json\n")
		}
		sb.WriteString(ctx.CanopySummary)
		sb.WriteString("\n```\n\n")
	} else if ctx.CanopyStatus != "" {
		sb.WriteString("- **Canopy**: unavailable (" + ctx.CanopyStatus + ")\n\n")
	}

	if ctx.GoMod != "" {
		sb.WriteString("## go.mod\n\n")
		sb.WriteString("```\n")
		sb.WriteString(ctx.GoMod)
		sb.WriteString("\n```\n\n")
	}

	if ctx.PackageJSON != "" {
		sb.WriteString("## package.json\n\n")
		sb.WriteString("```json\n")
		sb.WriteString(ctx.PackageJSON)
		sb.WriteString("\n```\n\n")
	}

	if ctx.ReadmeMD != "" {
		sb.WriteString("## README.md\n\n")
		sb.WriteString(ctx.ReadmeMD)
		sb.WriteString("\n\n")
	}

	if ctx.AgentsMD != "" {
		sb.WriteString("## Project Guidelines (applicable AGENTS.md chain)\n\n")
		sb.WriteString(ctx.AgentsMD)
		sb.WriteString("\n\n")
	}

	if ctx.RecentLog != "" {
		sb.WriteString("## Recent Git History\n\n")
		sb.WriteString("```\n")
		sb.WriteString(ctx.RecentLog)
		sb.WriteString("\n```\n\n")
	}

	return sb.String()
}

// buildProjectFileInventory renders a compact, deterministic TOC for the
// captured Git-visible project snapshot. The model can use it to maintain a
// coverage ledger without receiving file contents up front; a bounded marker
// makes it impossible to mistake a prompt-size truncation for completeness.
func buildProjectFileInventory(files []string) string {
	if len(files) == 0 {
		return ""
	}

	ordered := append([]string(nil), files...)
	sort.Strings(ordered)
	var sb strings.Builder
	for _, path := range ordered {
		path = strings.TrimSpace(filepath.ToSlash(path))
		if path == "" {
			continue
		}
		if sb.Len()+len(path)+1 > maxProjectFileInventoryBytes {
			fmt.Fprintf(&sb, "... (inventory truncated after %d bytes; use find_files for complete enumeration)", sb.Len())
			break
		}
		sb.WriteString(path)
		sb.WriteByte('\n')
	}
	return strings.TrimRight(sb.String(), "\n")
}

// detectBaseBranch tries to find main or master branch. It also returns the
// commit that `git rev-parse --verify` already resolved for the returned
// name, so the caller does not repeat the identical resolution.
func detectBaseBranch(root string) (string, string) {
	if commit, err := resolveReviewCommit(root, "origin/main"); err == nil {
		return "origin/main", commit
	}
	if commit, err := resolveReviewCommit(root, "origin/master"); err == nil {
		return "origin/master", commit
	}
	if commit, err := resolveReviewCommit(root, "main"); err == nil {
		return "main", commit
	}
	if commit, err := resolveReviewCommit(root, "master"); err == nil {
		return "master", commit
	}
	return "main", ""
}

// resolveBranchReviewBase protects explicit short branch names from stale local
// refs. When the corresponding remote-tracking branch is strictly ahead,
// review the ref that represents the current integration base. Fully-qualified
// refs and immutable revisions remain exact escape hatches.
//
// The second return value is the commit already resolved for the returned
// branch name when that name is exactly the ref this function just verified
// with `git rev-parse --verify`; an empty commit means the caller still
// needs to resolve the returned name itself (it named a different, unverified
// ref, e.g. the caller's original request).
func resolveBranchReviewBase(root, requested string) (string, string) {
	requested = strings.TrimSpace(requested)
	if requested == "" {
		return detectBaseBranch(root)
	}

	localRef := "refs/heads/" + requested
	localCommit, err := resolveReviewCommit(root, localRef)
	if err != nil {
		return requested, ""
	}

	upstream, err := reviewGitOutputAt(
		root,
		"for-each-ref",
		"--format=%(upstream:short)",
		"--count=1",
		localRef,
	)
	if err != nil {
		return requested, ""
	}
	upstream = strings.TrimSpace(upstream)
	if upstream == "" {
		upstream = "origin/" + requested
	}

	upstreamCommit, err := resolveReviewCommit(root, upstream)
	if err != nil || upstreamCommit == localCommit {
		return requested, ""
	}
	if _, err := reviewGitOutputAt(root, "merge-base", "--is-ancestor", localCommit, upstreamCommit); err != nil {
		return requested, ""
	}
	return upstream, upstreamCommit
}

func parseNameStatus(output string) []FileChange {
	var changes []FileChange
	for _, line := range strings.Split(output, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		parts := strings.Split(line, "\t")
		if len(parts) < 2 {
			continue
		}
		change := FileChange{
			Status: parts[0][:1],
			Path:   parts[len(parts)-1],
		}
		if (change.Status == "R" || change.Status == "C") && len(parts) >= 3 {
			change.OldPath = parts[1]
			change.Path = parts[2]
		}
		changes = append(changes, change)
	}
	return changes
}

func mergeFileChanges(base, extra []FileChange) []FileChange {
	if len(extra) == 0 {
		return base
	}
	seen := make(map[string]struct{}, len(base)+len(extra))
	merged := make([]FileChange, 0, len(base)+len(extra))
	for _, change := range append(base, extra...) {
		key := change.Status + "\x00" + change.OldPath + "\x00" + change.Path
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		merged = append(merged, change)
	}
	return merged
}

func getDiffStats(root, baseCommit, headCommit string) DiffStats {
	output, err := reviewGitOutputAt(root, "diff", "--numstat", baseCommit+"..."+headCommit, "--")
	if err != nil {
		output, _ = reviewGitOutputAt(root, "diff", "--numstat", baseCommit, headCommit, "--")
	}
	if output == "" {
		return DiffStats{}
	}

	var stats DiffStats
	for _, line := range strings.Split(output, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		parts := strings.Split(line, "\t")
		if len(parts) < 3 {
			continue
		}
		stats.Files++

		ins, errIns := strconv.Atoi(parts[0])
		del, errDel := strconv.Atoi(parts[1])
		if errIns == nil && errDel == nil {
			stats.Insertions += ins
			stats.Deletions += del
		}
	}
	return stats
}

func getLocalDiffStats(root string, includeUnstaged bool) DiffStats {
	if includeUnstaged {
		return parseDiffStats(localNumstat(root, "HEAD"))
	}
	return parseDiffStats(localNumstat(root, "--cached"))
}

func localNumstat(root string, args ...string) string {
	fullArgs := append([]string{"diff", "--numstat"}, args...)
	fullArgs = append(fullArgs, "--")
	output, _ := reviewGitOutputAt(root, fullArgs...)
	return output
}

func parseDiffStats(output string) DiffStats {
	if output == "" {
		return DiffStats{}
	}

	var stats DiffStats
	for _, line := range strings.Split(output, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		parts := strings.Split(line, "\t")
		if len(parts) < 3 {
			continue
		}
		stats.Files++

		ins, errIns := strconv.Atoi(parts[0])
		del, errDel := strconv.Atoi(parts[1])
		if errIns == nil && errDel == nil {
			stats.Insertions += ins
			stats.Deletions += del
		}
	}
	return stats
}

func localNameStatus(root string, includeUnstaged bool) (string, error) {
	args := []string{"diff", "--name-status"}
	if includeUnstaged {
		args = append(args, "HEAD")
	} else {
		args = append(args, "--cached")
	}
	args = append(args, "--")
	return reviewGitOutputAt(root, args...)
}

func appendReviewUntrackedNameStatus(status string, files []model.ReviewUntrackedFile) string {
	if len(files) == 0 {
		return status
	}
	var result strings.Builder
	result.WriteString(strings.TrimSpace(status))
	for _, file := range files {
		if result.Len() > 0 {
			result.WriteByte('\n')
		}
		result.WriteString("A\t")
		result.WriteString(file.Path)
	}
	return result.String()
}

func validateCapturedReviewUntracked(allowlistedPaths []string, files []model.ReviewUntrackedFile) error {
	allowed := make(map[string]struct{}, len(allowlistedPaths))
	for _, raw := range allowlistedPaths {
		path := filepath.ToSlash(filepath.Clean(filepath.FromSlash(strings.TrimSpace(raw))))
		if path == "." || filepath.IsAbs(path) || path == ".." || strings.HasPrefix(path, "../") {
			return fmt.Errorf("unsafe captured untracked allowlist path %q", raw)
		}
		allowed[path] = struct{}{}
	}
	for _, file := range files {
		if _, ok := allowed[file.Path]; !ok {
			return fmt.Errorf("captured untracked review evidence %q was not explicitly allowlisted", file.Path)
		}
		delete(allowed, file.Path)
	}
	if len(allowed) > 0 {
		missing := make([]string, 0, len(allowed))
		for path := range allowed {
			missing = append(missing, path)
		}
		sort.Strings(missing)
		return fmt.Errorf("captured untracked review evidence is missing allowlisted paths: %s", strings.Join(missing, ", "))
	}
	return nil
}

func appendReviewUntrackedDiff(diff string, files []model.ReviewUntrackedFile) string {
	if len(files) == 0 {
		return diff
	}
	var result strings.Builder
	result.Grow(len(diff))
	result.WriteString(strings.TrimSpace(diff))
	for _, file := range files {
		if result.Len() > 0 {
			result.WriteByte('\n')
		}
		result.Write(file.Patch)
	}
	return result.String()
}

func localDiff(root string, maxBytes int, includeUnstaged bool) (string, bool, error) {
	args := []string{"diff"}
	if includeUnstaged {
		args = append(args, "HEAD")
	} else {
		args = append(args, "--cached")
	}
	args = append(args, "--")
	diff, truncated, err := reviewGitOutputLimitedAt(root, diffsignal.MaxParseBytes, args...)
	if err != nil {
		return "", false, err
	}
	if maxBytes > 0 && len(diff) > maxBytes {
		diff = diff[:maxBytes]
		truncated = true
	}
	return diff, truncated, nil
}

func normalizeReviewScope(scope string) string {
	switch strings.ToLower(strings.TrimSpace(scope)) {
	case "", ReviewScopeWorktree:
		return ReviewScopeWorktree
	case ReviewScopeBranch, "commits":
		return ReviewScopeBranch
	case ReviewScopeChanges, "change", "local", "working-tree":
		return ReviewScopeChanges
	default:
		return ReviewScopeWorktree
	}
}

func defaultIfEmpty(value, fallback string) string {
	if strings.TrimSpace(value) == "" {
		return fallback
	}
	return value
}

// RevalidateBranchContext verifies that the named refs used to assemble the
// review still resolve to the immutable commits recorded in the context.
// Evidence commands themselves use only those commits, so movement after this
// check cannot silently change the supplied diff.
func RevalidateBranchContext(ctx *BranchContext) error {
	if ctx == nil {
		return fmt.Errorf("branch review context is required")
	}
	if strings.TrimSpace(ctx.RepoRoot) == "" || strings.TrimSpace(ctx.HeadCommit) == "" {
		return fmt.Errorf("branch review context is missing repository identity")
	}

	root, err := reviewGitOutputAt(ctx.RepoRoot, "rev-parse", "--show-toplevel")
	if err != nil {
		return fmt.Errorf("revalidate review repository: %w", err)
	}
	if filepath.Clean(strings.TrimSpace(root)) != filepath.Clean(ctx.RepoRoot) {
		return fmt.Errorf("review repository changed while context was assembled")
	}

	head, err := resolveReviewCommit(ctx.RepoRoot, "HEAD")
	if err != nil {
		return fmt.Errorf("revalidate review HEAD: %w", err)
	}
	if head != ctx.HeadCommit {
		return fmt.Errorf("review HEAD moved from %s to %s while context was assembled", ctx.HeadCommit, head)
	}

	if ctx.Scope == ReviewScopeChanges {
		return nil
	}
	if strings.TrimSpace(ctx.BaseBranch) == "" || strings.TrimSpace(ctx.BaseCommit) == "" {
		return fmt.Errorf("branch review context is missing base identity")
	}
	base, err := resolveReviewCommit(ctx.RepoRoot, ctx.BaseBranch)
	if err != nil {
		return fmt.Errorf("revalidate review base %q: %w", ctx.BaseBranch, err)
	}
	if base != ctx.BaseCommit {
		return fmt.Errorf("review base %q moved from %s to %s while context was assembled", ctx.BaseBranch, ctx.BaseCommit, base)
	}
	return nil
}

func resolveReviewCommit(root, ref string) (string, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" || strings.HasPrefix(ref, "-") {
		return "", fmt.Errorf("invalid Git revision %q", ref)
	}
	commit, err := reviewGitOutputAt(root, "rev-parse", "--verify", ref+"^{commit}")
	if err != nil {
		return "", err
	}
	commit = strings.TrimSpace(commit)
	if commit == "" {
		return "", fmt.Errorf("git revision %q resolved to an empty commit", ref)
	}
	return commit, nil
}

func trackedProjectFiles(root string) ([]string, error) {
	output, err := reviewGitBytesAt(root, "ls-tree", "-r", "--name-only", "-z", "HEAD", "--")
	if err != nil {
		return nil, err
	}

	seen := reviewNullPathSet(output)
	deleted, err := reviewGitBytesAt(root, "diff", "--no-renames", "--name-only", "-z", "--diff-filter=D", "HEAD", "--")
	if err != nil {
		return nil, err
	}
	for path := range reviewNullPathSet(deleted) {
		delete(seen, path)
	}
	changed, err := reviewGitBytesAt(root, "diff", "--no-renames", "--name-only", "-z", "--diff-filter=ACMRTUXB", "HEAD", "--")
	if err != nil {
		return nil, err
	}
	for path := range reviewNullPathSet(changed) {
		seen[path] = struct{}{}
	}

	files := make([]string, 0, len(seen))
	for path := range seen {
		files = append(files, path)
	}
	sort.Strings(files)
	return files, nil
}

func reviewNullPathSet(output []byte) map[string]struct{} {
	paths := make(map[string]struct{})
	for _, raw := range strings.Split(string(output), "\x00") {
		path := filepath.ToSlash(filepath.Clean(raw))
		if path == "" || path == "." || filepath.IsAbs(path) || path == ".." || strings.HasPrefix(path, "../") {
			continue
		}
		paths[path] = struct{}{}
	}
	return paths
}

type trackedTreeEntry struct {
	path  string
	isDir bool
}

func buildTrackedTree(files []string, maxDepth int) string {
	if maxDepth < 1 {
		return "."
	}

	entries := make(map[string]bool)
	for _, path := range files {
		parts := strings.Split(filepath.ToSlash(path), "/")
		limit := len(parts)
		if limit > maxDepth {
			limit = maxDepth
		}
		for depth := 1; depth <= limit; depth++ {
			entryPath := strings.Join(parts[:depth], "/")
			isDir := depth < len(parts)
			entries[entryPath] = entries[entryPath] || isDir
		}
	}

	ordered := make([]trackedTreeEntry, 0, len(entries))
	for path, isDir := range entries {
		ordered = append(ordered, trackedTreeEntry{path: path, isDir: isDir})
	}
	sort.Slice(ordered, func(i, j int) bool { return ordered[i].path < ordered[j].path })

	var sb strings.Builder
	sb.WriteString(".")
	for _, entry := range ordered {
		depth := strings.Count(entry.path, "/")
		name := filepath.Base(entry.path)
		if entry.isDir {
			name += "/"
		}
		sb.WriteByte('\n')
		sb.WriteString(strings.Repeat("  ", depth))
		sb.WriteString(name)
	}
	return sb.String()
}

func readTrackedProjectFile(root string, tracked map[string]struct{}, path string, maxBytes int) (string, bool, error) {
	path = filepath.ToSlash(filepath.Clean(path))
	if _, ok := tracked[path]; !ok {
		return "", false, nil
	}
	return readTrackedWorktreeSnapshotFile(root, path, maxBytes)
}

type reviewSnapshotFileReader func(path string, maxBytes int) (string, bool, error)

const (
	reviewAgentsPerFileLimit     = 10_000
	reviewNestedAgentsTotalLimit = 40_000
)

// assembleReviewAgentsContext reads the root instructions plus every nested
// instruction file that can govern the reviewed paths. The caller supplies a
// reader bound to the same Git snapshot as the rest of the review evidence.
func assembleReviewAgentsContext(candidates []string, read reviewSnapshotFileReader, audit *transparency.ContextAudit) (string, bool) {
	var content strings.Builder
	incomplete := false

	root, truncated, err := read("AGENTS.md", reviewAgentsPerFileLimit)
	switch {
	case err != nil && !os.IsNotExist(err):
		incomplete = true
		audit.Add("AGENTS.md (unavailable)", 0)
	case truncated:
		content.WriteString(root)
		incomplete = true
		audit.AddTruncated("AGENTS.md", reviewEstimateTokens(root), reviewEstimateTokens(root)+1)
	case root != "":
		content.WriteString(root)
		audit.Add("AGENTS.md", reviewEstimateTokens(root))
	}

	remaining := reviewNestedAgentsTotalLimit
	for _, candidate := range candidates {
		limit := reviewAgentsPerFileLimit
		if limit > remaining {
			limit = remaining
		}
		nested, truncated, err := read(candidate, limit)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			incomplete = true
			audit.Add(candidate+" (unavailable)", 0)
			continue
		}
		if nested == "" && !truncated {
			continue
		}

		if content.Len() > 0 {
			content.WriteString("\n\n")
		}
		content.WriteString("### ")
		content.WriteString(candidate)
		content.WriteString("\n\n")
		content.WriteString(nested)
		remaining -= len(nested)

		if truncated {
			incomplete = true
			audit.AddTruncated(candidate, reviewEstimateTokens(nested), reviewEstimateTokens(nested)+1)
		} else {
			audit.Add(candidate, reviewEstimateTokens(nested))
		}
	}

	return content.String(), incomplete
}

func nestedBranchAgentsCandidates(files []FileChange) []string {
	seen := make(map[string]struct{})
	for _, file := range files {
		addNestedAgentsCandidates(seen, file.Path)
		addNestedAgentsCandidates(seen, file.OldPath)
	}
	return sortedNestedAgentsCandidates(seen)
}

func nestedProjectAgentsCandidates(files []string) []string {
	seen := make(map[string]struct{})
	for _, file := range files {
		file = pathpkg.Clean(strings.TrimSpace(strings.ReplaceAll(file, "\\", "/")))
		if file == "AGENTS.md" || pathpkg.Base(file) != "AGENTS.md" || !validReviewRepoPath(file) {
			continue
		}
		seen[file] = struct{}{}
	}
	return sortedNestedAgentsCandidates(seen)
}

func addNestedAgentsCandidates(seen map[string]struct{}, file string) {
	file = pathpkg.Clean(strings.TrimSpace(strings.ReplaceAll(file, "\\", "/")))
	if !validReviewRepoPath(file) {
		return
	}
	for dir := pathpkg.Dir(file); dir != "." && dir != "/"; dir = pathpkg.Dir(dir) {
		seen[pathpkg.Join(dir, "AGENTS.md")] = struct{}{}
	}
}

func validReviewRepoPath(path string) bool {
	return path != "" && path != "." && path != ".." && !strings.HasPrefix(path, "../") && !strings.HasPrefix(path, "/")
}

func sortedNestedAgentsCandidates(seen map[string]struct{}) []string {
	candidates := make([]string, 0, len(seen))
	for candidate := range seen {
		candidates = append(candidates, candidate)
	}
	sort.Slice(candidates, func(i, j int) bool {
		leftDepth := strings.Count(candidates[i], "/")
		rightDepth := strings.Count(candidates[j], "/")
		if leftDepth != rightDepth {
			return leftDepth < rightDepth
		}
		return candidates[i] < candidates[j]
	})
	return candidates
}

// readBranchSnapshotFile reads path from the snapshot that ctx and
// includeUnstaged select. index is one path->mode listing captured up front
// for the whole snapshot (see reviewBranchAgentsPathIndex); every existence
// and symlink check below is an in-process map lookup against it instead of
// a per-path `git ls-tree`/`git ls-files` spawn, so a caller checking many
// candidate paths (nested AGENTS.md discovery) pays for exactly one process
// per assembly regardless of candidate count.
func readBranchSnapshotFile(ctx *BranchContext, includeUnstaged bool, index map[string]string, path string, maxBytes int) (string, bool, error) {
	if ctx.Scope == ReviewScopeBranch {
		mode, exists := index[path]
		if !exists {
			return "", false, os.ErrNotExist
		}
		if mode == "120000" {
			return "", false, fmt.Errorf("refusing to follow tracked AGENTS.md symlink %q", path)
		}
		return reviewGitOutputLimitedAt(ctx.RepoRoot, maxBytes, "show", ctx.HeadCommit+":"+path)
	}
	if !includeUnstaged {
		mode, exists := index[path]
		if !exists {
			return "", false, os.ErrNotExist
		}
		if mode == "120000" {
			return "", false, fmt.Errorf("refusing to follow tracked AGENTS.md symlink %q", path)
		}
		return reviewGitOutputLimitedAt(ctx.RepoRoot, maxBytes, "show", ":"+path)
	}
	if _, exists := index[path]; !exists {
		return "", false, os.ErrNotExist
	}
	return readTrackedWorktreeSnapshotFile(ctx.RepoRoot, path, maxBytes)
}

// reviewBranchAgentsPathIndex captures, in one Git process, every path
// (with mode where the scope tracks one) that readBranchSnapshotFile needs
// to resolve AGENTS.md discovery candidates against. Building this once per
// assembly replaces the previous one-`git`-process-per-candidate existence
// and symlink check, which was almost always a miss for deeply nested
// changed directories.
func reviewBranchAgentsPathIndex(ctx *BranchContext, includeUnstaged bool) (map[string]string, error) {
	if ctx.Scope == ReviewScopeBranch {
		output, err := reviewGitBytesAt(ctx.RepoRoot, "ls-tree", "-r", "-z", ctx.HeadCommit, "--")
		if err != nil {
			return nil, err
		}
		return parseReviewLsTreeModeIndex(output), nil
	}
	if !includeUnstaged {
		output, err := reviewGitBytesAt(ctx.RepoRoot, "ls-files", "--stage", "-z", "--")
		if err != nil {
			return nil, err
		}
		return parseReviewLsTreeModeIndex(output), nil
	}
	output, err := reviewGitBytesAt(ctx.RepoRoot, "ls-files", "-z", "--")
	if err != nil {
		return nil, err
	}
	index := make(map[string]string)
	for _, raw := range strings.Split(string(output), "\x00") {
		path := filepath.ToSlash(filepath.Clean(raw))
		if path == "" || path == "." {
			continue
		}
		index[path] = ""
	}
	return index, nil
}

// parseReviewLsTreeModeIndex parses the shared "<fields>\t<path>" record
// format that both `git ls-tree -r -z` (mode, type, object) and
// `git ls-files --stage -z` (mode, object, stage) emit, keeping only the
// leading mode field each caller needs for the symlink guard.
func parseReviewLsTreeModeIndex(output []byte) map[string]string {
	index := make(map[string]string)
	for _, record := range strings.Split(string(output), "\x00") {
		if record == "" {
			continue
		}
		tab := strings.IndexByte(record, '\t')
		if tab < 0 {
			continue
		}
		fields := strings.Fields(record[:tab])
		if len(fields) == 0 {
			continue
		}
		path := filepath.ToSlash(filepath.Clean(record[tab+1:]))
		index[path] = fields[0]
	}
	return index
}

func readTrackedWorktreeSnapshotFile(root, path string, maxBytes int) (string, bool, error) {
	changed, err := reviewGitPathChanged(root, path)
	if err != nil {
		return "", false, err
	}
	if !changed {
		mode, exists, err := reviewGitTreePathMode(root, "HEAD", path)
		if err != nil {
			return "", false, err
		}
		if !exists {
			return "", false, os.ErrNotExist
		}
		if mode == "120000" {
			return "", false, fmt.Errorf("refusing to follow tracked symlink %q", path)
		}
		return reviewGitOutputLimitedAt(root, maxBytes, "show", "HEAD:"+path)
	}
	return reviewReadFileLimited(root, filepath.Join(root, filepath.FromSlash(path)), maxBytes)
}

func reviewGitPathChanged(root, path string) (bool, error) {
	cmd := exec.Command("git", "--no-pager", "-C", root, "diff", "--quiet", "--no-ext-diff", "--no-textconv", "HEAD", "--", path)
	err := cmd.Run()
	if err == nil {
		return false, nil
	}
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) || exitErr.ExitCode() != 1 {
		return false, err
	}
	return true, nil
}

func reviewGitTreePathMode(root, treeish, path string) (string, bool, error) {
	output, err := reviewGitOutputAt(root, "ls-tree", treeish, "--", path)
	if err != nil || strings.TrimSpace(output) == "" {
		return "", false, err
	}
	return strings.Fields(output)[0], true, nil
}

func reviewEstimateTokens(s string) int {
	if s == "" {
		return 0
	}
	return (len(s) + 3) / 4
}

func reviewGitOutput(args ...string) (string, error) {
	return reviewGitOutputAt("", args...)
}

func reviewGitOutputAt(root string, args ...string) (string, error) {
	output, err := reviewGitBytesAt(root, args...)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(output)), nil
}

func reviewGitBytesAt(root string, args ...string) ([]byte, error) {
	gitArgs := []string{"--no-pager"}
	if strings.TrimSpace(root) != "" {
		gitArgs = append(gitArgs, "-C", root)
	}
	cmd := exec.Command("git", append(gitArgs, args...)...)
	output, err := cmd.CombinedOutput()
	if err != nil {
		return nil, err
	}
	return output, nil
}

func reviewGitOutputLimitedAt(root string, maxBytes int, args ...string) (string, bool, error) {
	gitArgs := []string{"--no-pager"}
	if strings.TrimSpace(root) != "" {
		gitArgs = append(gitArgs, "-C", root)
	}
	cmd := exec.Command("git", append(gitArgs, args...)...)
	output, err := cmd.Output()
	if err != nil {
		return "", false, err
	}

	if len(output) > maxBytes {
		return string(output[:maxBytes]), true, nil
	}
	return strings.TrimSpace(string(output)), false, nil
}

func reviewReadFileLimited(root, path string, maxBytes int) (string, bool, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return "", false, err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return "", false, fmt.Errorf("refusing to follow tracked symlink %q", path)
	}
	if !info.Mode().IsRegular() {
		return "", false, fmt.Errorf("review context path %q is not a regular file", path)
	}

	resolvedRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		return "", false, err
	}
	resolvedPath, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", false, err
	}
	relative, err := filepath.Rel(resolvedRoot, resolvedPath)
	if err != nil {
		return "", false, err
	}
	if relative == ".." || filepath.IsAbs(relative) || strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
		return "", false, fmt.Errorf("refusing to read review context path %q outside repository root %q", path, root)
	}

	file, err := os.Open(path)
	if err != nil {
		return "", false, err
	}
	defer func() { _ = file.Close() }()
	if maxBytes < 0 {
		maxBytes = 0
	}
	output, err := io.ReadAll(io.LimitReader(file, int64(maxBytes)+1))
	if err != nil {
		return "", false, err
	}
	if len(output) > maxBytes {
		return string(output[:maxBytes]), true, nil
	}
	return string(output), false, nil
}
