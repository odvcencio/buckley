// Package diffsignal shapes raw unified diffs into model-friendly context:
// hand-written source changes first at full fidelity, low-signal bulk
// (binary, generated paths, minified content) reduced to one-line summaries.
//
// Motivation: small models generate commit messages and review notes from
// truncated `git diff` output. In repos that commit built artifacts (minified
// bundles, source maps), an alphabetically early artifact can consume the
// entire context budget before the model ever sees the hand-written change,
// producing confidently hallucinated output. Prioritize fixes WHAT fills the
// budget without changing its size.
package diffsignal

import (
	"fmt"
	"path"
	"strings"
)

// Thresholds for low-signal classification and assembly.
const (
	// MaxSignalLineLen is the longest a single diff body line can be before
	// the whole file is classified as minified content.
	MaxSignalLineLen = 2000

	// MinifiedAvgBytesPerLine is the average bytes-per-line above which a
	// file body is classified as minified content.
	MinifiedAvgBytesPerLine = 512

	// MinifiedRatioMinBytes is the smallest body for which the average
	// bytes-per-line heuristic applies; tiny diffs are never ratio-classified.
	MinifiedRatioMinBytes = 4096

	// MaxFileDiffBytes caps the diff content included for a single
	// high-signal file so one large file cannot starve the files after it.
	MaxFileDiffBytes = 64_000

	// MaxParseBytes is the hard ceiling on raw diff input fed to the parser.
	MaxParseBytes = 8_000_000

	// CommitDiffBudget is the output budget for commit-message generation paths.
	// Shared by the CLI oneshot path and the TUI /commit command.
	CommitDiffBudget = 80_000

	// PRDiffBudget is the default total output budget for `buckley pr` diff
	// context. A PR habitually spans many more files than a single commit;
	// reusing CommitDiffBudget starved everything past the first handful of
	// alphabetically-early files. `buckley pr --diff-budget` overrides this.
	PRDiffBudget = 300_000

	// PRFileDiffCap is PrioritizeForPR's per-file cap, in place of
	// MaxFileDiffBytes. It is smaller so the PR budget spreads representative
	// (if truncated) hunks across many files instead of a few large files in
	// the same category consuming the whole budget.
	PRFileDiffCap = 12_000

	// ReviewDiffBudget is the output budget for code-review paths.
	// Reviews must retain complete medium-sized PRs so the approval gate does
	// not depend on Git history that is intentionally absent from an isolated
	// snapshot workspace.
	ReviewDiffBudget = 1_000_000

	// ReviewShardBudget is the high-signal byte target per shard when a diff
	// is too large for one review pass. PrioritizeShards derives the shard
	// count purely from content (ceil(HighSignalBytes/ReviewShardBudget));
	// there is no upper bound on shard count, because the requirement is
	// full coverage of a PR of any size, not a cap that silently drops
	// content. Concurrency (how many shards run at once), not shard count,
	// is where callers bound cost — that limit belongs in the orchestration
	// layer that runs each shard through a model, not here.
	ReviewShardBudget = ReviewDiffBudget
)

// summaryHeader introduces the low-signal section of the assembled context.
const summaryHeader = "=== Low-signal changes (diff content omitted) ==="

const diffBoundary = "diff --git "

// Reason explains why a file's diff content was suppressed.
type Reason string

const (
	ReasonNone          Reason = ""
	ReasonBinary        Reason = "binary"
	ReasonGeneratedPath Reason = "generated path"
	ReasonMinified      Reason = "minified"
	ReasonGeneratedAttr Reason = "generated (gitattributes)"
	// ReasonGeneratedHeader marks a file that opens with the standard
	// "Code generated ... DO NOT EDIT." line.
	ReasonGeneratedHeader Reason = "generated (header)"
	// ReasonGeneratedSibling marks a file whose compressed copy (.br, .gz) or
	// source map (.map) changed beside it: the file is build output too.
	ReasonGeneratedSibling Reason = "generated (build output sibling)"
	// ReasonGeneratedPeer marks a file that shares a directory and extension
	// with a run of generated files: a bulk regeneration touches all of them.
	ReasonGeneratedPeer Reason = "generated (matches regenerated peers)"
	ReasonOverBudget    Reason = "over budget"

	// ReasonUnavailable marks a file whose diff content could not be
	// retrieved from the source at all. For example, GitHub's pull request
	// files API omits the `patch` field for binary content and for diffs
	// that exceed GitHub's own size threshold; a caller reconstructing a
	// diff from that API has no hunks to show for such a file. This differs
	// from ReasonOverBudget, which demotes content Buckley itself chose not
	// to show; ReasonUnavailable means the content was never available to
	// demote in the first place.
	ReasonUnavailable Reason = "diff unavailable"
)

// UnavailableMarker is the sentinel line a diff reconstructor can insert in
// place of a file's hunks when the upstream source withheld the content
// entirely. Split classifies any file whose segment contains this exact
// line as ReasonUnavailable, so the file still surfaces as an explicit,
// honestly-labeled entry instead of vanishing or being misread as an empty
// (no-op) change.
const UnavailableMarker = "Buckley: diff content unavailable from source (binary, or exceeds the source's own diff size threshold)"

// generatedSuffixes are file suffixes for common built artifacts.
var generatedSuffixes = []string{".min.js", ".min.mjs", ".min.css", ".map", ".gz", ".br"}

// generatedDirs are directory names that hold built or vendored content.
var generatedDirs = map[string]bool{
	"dist":         true,
	"build":        true,
	"vendor":       true,
	"node_modules": true,
}

// FileDiff is one file's segment of a unified diff.
type FileDiff struct {
	Path        string
	OldPath     string // set for renames/copies
	Segment     string // raw segment text, exactly as emitted by git
	Insertions  int
	Deletions   int
	Binary      bool
	Unavailable bool // segment contains UnavailableMarker
	Reason      Reason
	// DiffBytes is the size of the file's whole diff text, including text a
	// capture did not retain.
	DiffBytes int
	// GeneratedBy names what produced a generated file when the diff says so:
	// the tool in a "Code generated by" header, or the first source a source
	// map lists. It is empty when the diff does not say.
	GeneratedBy string
	truncated   bool // captured segment is a bounded prefix
}

// Generated reports whether the file is build output: a generated or vendored
// path, minified content, or a gitattributes marking (linguist-generated or
// -diff). Plain binary files, such as images, are not generated.
func (fd FileDiff) Generated() bool {
	switch fd.Reason {
	case ReasonGeneratedPath, ReasonMinified, ReasonGeneratedAttr, ReasonGeneratedHeader, ReasonGeneratedSibling, ReasonGeneratedPeer:
		return true
	}
	return false
}

// LowSignal reports whether the file's content was classified as noise.
func (fd FileDiff) LowSignal() bool { return fd.Reason != ReasonNone }

// Result is the assembled, budget-respecting diff context.
type Result struct {
	// Context is the assembled text: high-signal diffs first, then one-line
	// summaries for every suppressed file.
	Context string

	// Truncated is true when real content was cut (per-file cap, total
	// budget, or oversized raw input). Low-signal summarization alone does
	// not set it; the summary section is self-describing.
	Truncated bool

	// LowSignal counts files reduced to summary lines.
	LowSignal int
}

// Split parses a unified diff into per-file segments and classifies each.
// Concatenating the returned Segments reproduces the input from the first
// "diff --git" boundary onward.
func Split(raw string) []FileDiff {
	_, files := splitWithPreamble(raw, nil)
	return files
}

// SplitWith is Split with a caller-supplied predicate for paths that
// gitattributes mark as generated. A nil predicate matches Split.
func SplitWith(raw string, generated func(path string) bool) []FileDiff {
	_, files := splitWithPreamble(raw, generated)
	return files
}

// Options adjust Prioritize.
type Options struct {
	// ForPR selects the PrioritizeForPR ranking and per-file cap.
	ForPR bool
	// Generated reports paths that gitattributes mark as generated
	// (linguist-generated or -diff). They render as summary lines.
	Generated func(path string) bool
}

// PrioritizeWith is Prioritize or PrioritizeForPR, per opts, with the
// gitattributes predicate applied during classification.
func PrioritizeWith(raw string, maxBytes int, opts Options) Result {
	if opts.ForPR {
		return prioritizeCore(raw, maxBytes, PRFileDiffCap, rankFilesForPR, opts.Generated)
	}
	return prioritizeCore(raw, maxBytes, MaxFileDiffBytes, nil, opts.Generated)
}

// Prioritize reorders a unified diff so high-signal source changes fill the
// budget first and low-signal files appear only as summary lines. maxBytes
// is the total output budget; values <= 0 mean no total budget (per-file
// caps and low-signal summarization still apply).
func Prioritize(raw string, maxBytes int) Result {
	return prioritizeCore(raw, maxBytes, MaxFileDiffBytes, nil, nil)
}

// PrioritizeForReview preserves complete source files when their combined diff
// fits the explicit review budget. A representative per-file excerpt is useful
// for commit messages, but cannot support a complete review. Low-signal filters,
// the total output budget and the hard raw-input ceiling remain unchanged.
func PrioritizeForReview(raw string, maxBytes int) Result {
	if maxBytes <= 0 {
		maxBytes = ReviewDiffBudget
	}
	perFileCap := maxBytes
	if perFileCap > MaxParseBytes {
		perFileCap = MaxParseBytes
	}
	return prioritizeCore(raw, maxBytes, perFileCap, nil, nil)
}

// PrioritizeForPR is Prioritize with two adjustments the `buckley pr` path
// needs that other callers (commit, review) do not:
//
//  1. Ranking: within the high-signal set, files are reordered by category
//     (source first, tests next, docs/config after, dotdirs/scratch/handoff
//     notes last) before the budget is spent, rather than git's alphabetical
//     emission order. Git's order otherwise lets ".github/", "CHANGELOG.md",
//     or "Makefile" consume a PR-scale budget before any hand-written source
//     change is even considered, purely because '.' and upper-case letters
//     sort ahead of lower-case package paths.
//  2. Spreading: the per-file cap is PRFileDiffCap (smaller than
//     MaxFileDiffBytes) so a handful of large same-category files cannot
//     consume the entire budget and demote every later file in that
//     category to a bare, hunk-free summary line.
//
// Low-signal classification (binary/generated/minified) and the
// MaxParseBytes raw-input ceiling behave identically to Prioritize.
func PrioritizeForPR(raw string, maxBytes int) Result {
	return prioritizeCore(raw, maxBytes, PRFileDiffCap, rankFilesForPR, nil)
}

// prioritizeCore is the shared assembly engine behind Prioritize and
// PrioritizeForPR. perFileCap bounds how much of any single file's segment
// is kept at full fidelity before it is cut with a truncation note. rank, if
// non-nil, reorders the high-signal (normal) file-processing order before
// the budget is spent; low-signal files are unaffected (they never consume
// budget beyond their one summary line, in original emission order).
func prioritizeCore(raw string, maxBytes int, perFileCap int, rank func(files []FileDiff, normal []int) []int, generated func(string) bool) Result {
	truncated := false

	// Important-1b: before cutting at MaxParseBytes, scan the FULL input for
	// file boundaries beyond the cap so those files still get summary lines
	// rather than vanishing entirely.
	var overBudgetFiles []FileDiff
	if len(raw) > MaxParseBytes {
		overBudgetFiles = scanBoundariesBeyond(raw, MaxParseBytes)
		raw = cutAtLineBoundary(raw, MaxParseBytes)
		truncated = true
	}

	raw = strings.TrimSpace(raw)
	if raw == "" {
		return Result{}
	}

	preamble, files := splitWithPreamble(raw, generated)
	if len(files) == 0 {
		// Not a recognizable per-file diff: preserve legacy behavior.
		if maxBytes > 0 && len(raw) > maxBytes {
			return Result{Context: cutAtLineBoundary(raw, maxBytes), Truncated: true}
		}
		return Result{Context: raw, Truncated: truncated}
	}

	// Append stub entries for files that were beyond MaxParseBytes so they
	// appear as summary lines.
	classifyStubs(overBudgetFiles, generated)
	files = append(files, overBudgetFiles...)

	return prioritizeFiles(preamble, files, truncated, maxBytes, perFileCap, rank)
}

func prioritizeFiles(preamble string, files []FileDiff, truncated bool, maxBytes, perFileCap int, rank func([]FileDiff, []int) []int) Result {
	// Partition while preserving git's emission order within each class.
	var normal []int
	summarized := 0
	for i, f := range files {
		if f.LowSignal() {
			summarized++
		} else {
			normal = append(normal, i)
		}
	}
	if rank != nil {
		normal = rank(files, normal)
	}

	// Compute exact summary line sizes upfront so budget accounting is precise.
	// summaryLineSize[i] is the byte length of summaryLine(files[i])+"\n".
	// Generated files collapse into one line per group, so they carry no
	// per-file summary line of their own.
	summaryLineSize := make([]int, len(files))
	for i, f := range files {
		if f.LowSignal() && !f.Generated() {
			summaryLineSize[i] = len(summaryLine(f)) + 1 // +1 for '\n'
		}
	}

	groups := GroupGenerated(files)
	summaryBytes := 0
	for _, g := range groups {
		summaryBytes += len(g.Line()) + 1
	}
	for _, size := range summaryLineSize {
		summaryBytes += size
	}
	exactSummaryBytes := func() int {
		if summaryBytes == 0 {
			return 0
		}
		return len(summaryHeader) + 2 + summaryBytes
	}

	// Assemble high-signal content first, demoting whole files to summary
	// lines once the budget (minus exact space for the summary section) runs
	// out. Per-file caps bound the demotion granularity.
	var content strings.Builder
	if maxBytes > 0 && len(preamble) > maxBytes {
		preamble = cutAtLineBoundary(preamble, maxBytes)
		truncated = true
	}
	content.WriteString(preamble)
	used := len(preamble)

	for _, idx := range normal {
		f := files[idx]
		seg := f.Segment
		if f.truncated && seg == "" {
			files[idx].Reason = ReasonOverBudget
			summaryLineSize[idx] = len(summaryLine(files[idx])) + 1
			summaryBytes += summaryLineSize[idx]
			summarized++
			truncated = true
			continue
		}
		if len(seg) > perFileCap || f.truncated {
			limit := perFileCap
			if f.truncated {
				limit = min(limit, len(seg))
			}
			if f.truncated && len(seg) <= perFileCap {
				if end := strings.LastIndexByte(seg, '\n'); end > 0 {
					seg = seg[:end]
				}
			}
			seg = cutAtLineBoundary(seg, limit) +
				fmt.Sprintf("\n[... %s: diff truncated at %d bytes ...]\n", f.Path, limit)
			truncated = true
		}
		if maxBytes > 0 {
			reserve := exactSummaryBytes()
			if len(seg) > maxBytes-used-reserve {
				// Demote this and let later (possibly smaller) files try;
				// they fall through to summaries too if they don't fit.
				files[idx].Reason = ReasonOverBudget
				summaryLineSize[idx] = len(summaryLine(files[idx])) + 1
				summaryBytes += summaryLineSize[idx]
				summarized++
				truncated = true
				continue
			}
		}
		content.WriteString(seg)
		used += len(seg)
	}

	// Append the summary section in original file order.
	out := content.String()
	if summarized > 0 {
		var sb strings.Builder
		sb.WriteString(out)
		if sb.Len() > 0 && !strings.HasSuffix(out, "\n") {
			sb.WriteString("\n")
		}
		if sb.Len() > 0 {
			sb.WriteString("\n")
		}
		header := summaryHeader + "\n"
		remaining := maxBytes - sb.Len()
		if maxBytes > 0 && len(header) > remaining {
			// Even the header cannot fit. Keep the byte ceiling and make the
			// incomplete inventory explicit in the caller's truncation receipt.
			return Result{Context: cutAtLineBoundary(sb.String()+header, maxBytes), Truncated: true, LowSignal: summarized}
		}
		sb.WriteString(header)
		remaining -= len(header)
		entries := summaryEntries(files, groups)
		left, summaryRemaining := len(entries), summaryBytes
		for _, line := range entries {
			more := fmt.Sprintf("... and %d more changed files (truncated)\n", left-1)
			if maxBytes > 0 && summaryRemaining > remaining && (left == 1 || len(line)+len(more) > remaining) {
				more = fmt.Sprintf("... and %d more changed files (truncated)\n", left)
				sb.WriteString(more[:min(len(more), max(0, remaining))])
				truncated = true
				break
			}
			sb.WriteString(line)
			remaining -= len(line)
			summaryRemaining -= len(line)
			left--
		}
		out = sb.String()
	}

	out = strings.TrimRight(out, "\n")
	return Result{Context: out, Truncated: truncated, LowSignal: summarized}
}

// Shard is one review pass's worth of high-signal diff content: a coherent
// slice of files that fits ReviewShardBudget (or a caller-chosen budget) on
// its own.
type Shard struct {
	// Context is the concatenated segment text for this shard's files, in
	// the same emission order PrioritizeShards assigned them.
	Context string

	// Files lists, in emission order, the high-signal file paths carried by
	// this shard. Every high-signal file appears in exactly one Shard's
	// Files across a ShardResult: PrioritizeShards never splits a single
	// file's diff across two shards, and never drops one.
	Files []string
}

// ShardResult is the fan-out counterpart to Result. Prioritize compresses
// budget overflow into one-line summaries; PrioritizeShards instead keeps
// every high-signal file at full fidelity by splitting them across as many
// shards as the content requires. Shard count is derived only from content
// (ceil(HighSignalBytes/shardBudget)) and has no upper bound: a PR of any
// size gets full coverage, never a truncated subset. Low-signal files never
// consume a shard; they are reported once, in Summary and LowSignal, for
// whichever synthesis step needs the accounting.
type ShardResult struct {
	// Shards holds one entry per review pass, in file-emission order. Empty
	// when every changed file was low-signal (there is nothing to review).
	Shards []Shard

	// LowSignal is every file classified as generated, minified, binary, or
	// diff-unavailable. These are reported by Reason, never silently
	// dropped, and never counted toward HighSignalBytes/HighSignalFiles.
	LowSignal []FileDiff

	// Summary is the rendered low-signal section (one line per LowSignal
	// entry). Empty when LowSignal is empty.
	Summary string

	// HighSignalBytes is the total reviewable-content size PrioritizeShards
	// measured: the sum of each high-signal file's segment length, after
	// the same per-file MaxFileDiffBytes cap Prioritize applies. This is
	// the number the shard count is derived from; it deliberately excludes
	// every LowSignal file, so a PR whose bulk is generated bundles reports
	// a small number here even when its raw byte count or file count is
	// large.
	HighSignalBytes int

	// HighSignalFiles is len(LowSignal)'s complement: the count of files
	// that actually consumed shard space.
	HighSignalFiles int

	// Truncated is true only when a per-file cap (MaxFileDiffBytes) or the
	// MaxParseBytes raw-input ceiling cut real content. Shard count itself
	// never truncates content: PrioritizeShards adds shards instead of
	// demoting or dropping high-signal files.
	Truncated bool
}

// HighSignalStats classifies raw without allocating shard content, for
// callers that need the fan-out metric (to project shard count and cost, or
// to decide whether sharding is needed at all) before committing to full
// partitioning.
func HighSignalStats(raw string) (bytes, files int) {
	_, parsed, _ := splitForShardPrioritization(raw)
	for _, f := range parsed {
		if f.LowSignal() {
			continue
		}
		bytes += highSignalFileBytes(f)
		files++
	}
	return bytes, files
}

// EffectiveShardBudget returns the rounded-up average byte allocation for
// wantShards shards. Whole files can make individual shards exceed it.
func EffectiveShardBudget(highSignalBytes, wantShards int) int {
	if wantShards <= 0 || highSignalBytes <= 0 {
		return 0
	}
	budget := (highSignalBytes + wantShards - 1) / wantShards
	if budget < 1 {
		budget = 1
	}
	return budget
}

// highSignalFileBytes is the size PrioritizeShards and HighSignalStats count
// toward HighSignalBytes for one file: its segment length after the same
// MaxFileDiffBytes cap Prioritize applies, so the metric matches what a
// shard will actually contain.
func highSignalFileBytes(f FileDiff) int {
	if len(f.Segment) > MaxFileDiffBytes {
		return MaxFileDiffBytes
	}
	return len(f.Segment)
}

// splitForShardPrioritization applies the same raw-size ceiling and
// stub-entry scanning Prioritize uses, then classifies the remainder into
// per-file segments. It is factored out so HighSignalStats and
// PrioritizeShards agree exactly on what counts as high-signal without
// duplicating the MaxParseBytes handling.
func splitForShardPrioritization(raw string) (preamble string, files []FileDiff, truncated bool) {
	var overBudgetFiles []FileDiff
	if len(raw) > MaxParseBytes {
		overBudgetFiles = scanBoundariesBeyond(raw, MaxParseBytes)
		raw = cutAtLineBoundary(raw, MaxParseBytes)
		truncated = true
	}
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", nil, truncated
	}
	preamble, files = splitWithPreamble(raw, nil)
	classifyStubs(overBudgetFiles, nil)
	files = append(files, overBudgetFiles...)
	return preamble, files, truncated
}

// PrioritizeShards partitions a unified diff into one or more budget-bound
// shards. Unlike Prioritize, high-signal content that exceeds shardBudget is
// never demoted to a summary line and never dropped: it is split into
// additional shards instead, one per review pass, with no upper bound on
// shard count. Low-signal files (generated, minified, binary,
// diff-unavailable) are summarized once and never consume a shard.
//
// Files are grouped by directory first, and a group is split across shards
// only when the group alone exceeds shardBudget; a single file's diff is
// never split across two shards. Directory-first grouping is nearly free:
// git (and GitHub's files API) already emits changed files in path order,
// which already clusters a directory's files together, so this mostly
// preserves emission order and only reorders when a caller's input is not
// already path-sorted.
//
// shardBudget <= 0 uses ReviewShardBudget.
func PrioritizeShards(raw string, shardBudget int) ShardResult {
	return prioritizeShards(raw, shardBudget, 0)
}

// PrioritizeShardsByCount partitions high-signal files into the requested
// number of nonempty shards, up to the number of available files.
func PrioritizeShardsByCount(raw string, count int) ShardResult {
	return prioritizeShards(raw, 0, count)
}

func prioritizeShards(raw string, shardBudget, count int) ShardResult {
	if shardBudget <= 0 {
		shardBudget = ReviewShardBudget
	}

	_, files, truncated := splitForShardPrioritization(raw)

	var highSignal, lowSignal []FileDiff
	for _, f := range files {
		if f.LowSignal() {
			lowSignal = append(lowSignal, f)
		} else {
			highSignal = append(highSignal, f)
		}
	}

	highSignalBytes := 0
	for _, f := range highSignal {
		highSignalBytes += highSignalFileBytes(f)
	}

	var shards []Shard
	var capTruncated bool
	if count > 0 {
		shards, capTruncated = packShardsByCount(highSignal, count)
	} else {
		shards, capTruncated = packShards(highSignal, shardBudget)
	}
	if capTruncated {
		truncated = true
	}

	return ShardResult{
		Shards:          shards,
		LowSignal:       lowSignal,
		Summary:         renderLowSignalSummary(lowSignal),
		HighSignalBytes: highSignalBytes,
		HighSignalFiles: len(highSignal),
		Truncated:       truncated,
	}
}

func packShardsByCount(files []FileDiff, count int) ([]Shard, bool) {
	count = min(count, len(files))
	var truncated bool
	remainingBytes := 0
	for i, file := range files {
		capped, cut := capShardFile(file)
		files[i] = capped
		remainingBytes += len(capped.Segment)
		truncated = truncated || cut
	}
	shards := make([]Shard, 0, count)
	for left := count; left > 0; left-- {
		targetBytes := EffectiveShardBudget(remainingBytes, left)
		// Reserve one file for each remaining shard.
		maxFiles := len(files) - left + 1
		var shard Shard
		var content strings.Builder
		for _, file := range files[:maxFiles] {
			shard.Files = append(shard.Files, file.Path)
			content.WriteString(file.Segment)
			if left > 1 && content.Len() >= targetBytes {
				break
			}
		}
		shard.Context = content.String()
		shards = append(shards, shard)
		remainingBytes -= content.Len()
		files = files[len(shard.Files):]
	}
	return shards, truncated
}

func capShardFile(file FileDiff) (FileDiff, bool) {
	if len(file.Segment) <= MaxFileDiffBytes {
		return file, false
	}
	file.Segment = cutAtLineBoundary(file.Segment, MaxFileDiffBytes) +
		fmt.Sprintf("\n[... %s: diff truncated at %d bytes ...]\n", file.Path, MaxFileDiffBytes)
	return file, true
}

// packShards groups high-signal files by directory (stably, preserving each
// directory's first-appearance order) and greedily bin-packs whole
// directory groups into shards. A group is split at file granularity only
// when the group's own total exceeds shardBudget; a single file is never
// split across shards, even if capping it at MaxFileDiffBytes was already
// necessary (that per-file cap is orthogonal to sharding and matches
// Prioritize's existing behavior).
func packShards(highSignal []FileDiff, shardBudget int) (shards []Shard, truncated bool) {
	if len(highSignal) == 0 {
		return nil, false
	}

	type group struct {
		dir   string
		files []FileDiff
		size  int
	}
	order := make([]string, 0)
	groups := make(map[string]*group)
	for _, f := range highSignal {
		f, cut := capShardFile(f)
		truncated = truncated || cut
		dir := path.Dir(f.Path)
		g, ok := groups[dir]
		if !ok {
			g = &group{dir: dir}
			groups[dir] = g
			order = append(order, dir)
		}
		g.files = append(g.files, f)
		g.size += len(f.Segment)
	}

	var currentFiles []string
	var currentContent strings.Builder
	flush := func() {
		if currentContent.Len() == 0 {
			return
		}
		shards = append(shards, Shard{Context: currentContent.String(), Files: currentFiles})
		currentContent.Reset()
		currentFiles = nil
	}
	appendFile := func(f FileDiff) {
		currentContent.WriteString(f.Segment)
		currentFiles = append(currentFiles, f.Path)
	}

	for _, dir := range order {
		g := groups[dir]
		if g.size <= shardBudget {
			// The whole group must land in one shard: start a fresh shard
			// if it does not fit in whatever the current shard has left.
			if currentContent.Len() > 0 && currentContent.Len()+g.size > shardBudget {
				flush()
			}
			for _, f := range g.files {
				appendFile(f)
			}
			continue
		}
		// The group alone exceeds shardBudget: it must split, but never a
		// single file's own diff.
		flush()
		for _, f := range g.files {
			if currentContent.Len() > 0 && currentContent.Len()+len(f.Segment) > shardBudget {
				flush()
			}
			appendFile(f)
		}
	}
	flush()

	return shards, truncated
}

// renderLowSignalSummary renders the shared low-signal section for
// PrioritizeShards callers: one line per suppressed file, in original
// emission order, with no arbitrary length cap. Unlike Prioritize's summary
// section (which shares a single output budget with high-signal content and
// so can itself overflow), PrioritizeShards keeps high-signal content out of
// this budget entirely by sharding, and the low-signal section alone is
// bounded by the number of changed files, not by shardBudget.
func renderLowSignalSummary(lowSignal []FileDiff) string {
	if len(lowSignal) == 0 {
		return ""
	}
	var sb strings.Builder
	sb.WriteString(summaryHeader)
	sb.WriteString("\n")
	for _, entry := range summaryEntries(lowSignal, GroupGenerated(lowSignal)) {
		sb.WriteString(entry)
	}
	return strings.TrimRight(sb.String(), "\n")
}

// scanBoundariesBeyond finds all "diff --git" file headers that start at or
// after byteOffset in s.  It returns stub FileDiff entries (no segment content,
// just path and [over budget] reason) so those files still appear as summary
// lines even though their diff content was discarded.
func scanBoundariesBeyond(s string, byteOffset int) []FileDiff {
	var result []FileDiff
	tail := s[byteOffset:]
	// Find every "\ndiff --git " (or start-of-string) in the tail.
	start := 0
	for {
		var lineStart int
		if start == 0 && strings.HasPrefix(tail[start:], diffBoundary) {
			lineStart = start
		} else {
			j := strings.Index(tail[start:], "\n"+diffBoundary)
			if j < 0 {
				break
			}
			lineStart = start + j + 1 // skip the '\n'
		}

		// Extract the header line.
		end := strings.IndexByte(tail[lineStart:], '\n')
		var headerLine string
		if end < 0 {
			headerLine = tail[lineStart:]
		} else {
			headerLine = tail[lineStart : lineStart+end]
		}
		oldPath, newPath := parseHeaderPaths(headerLine)
		if newPath == "" {
			newPath = oldPath
		}
		fd := FileDiff{
			Path:    newPath,
			OldPath: oldPath,
			Reason:  "over budget",
		}
		if fd.OldPath == fd.Path {
			fd.OldPath = ""
		}
		result = append(result, fd)

		if end < 0 {
			break
		}
		start = lineStart + end + 1
	}
	return result
}

// summaryLine renders the one-line representation of a suppressed file:
//
//	client/js/bootstrap.js | 312 ++ / 298 -- [minified: content omitted]
func summaryLine(f FileDiff) string {
	counts := fmt.Sprintf("%d ++ / %d --", f.Insertions, f.Deletions)
	if f.Binary && f.Insertions == 0 && f.Deletions == 0 {
		counts = "bin"
	}
	path := f.Path
	if f.OldPath != "" && f.OldPath != f.Path {
		path = f.OldPath + " -> " + f.Path
	}
	return fmt.Sprintf("%s | %s [%s: content omitted]", path, counts, f.Reason)
}

// splitWithPreamble splits raw into any text before the first file boundary
// plus the per-file segments, classified.
func splitWithPreamble(raw string, generated func(string) bool) (string, []FileDiff) {
	if raw == "" {
		return "", nil
	}
	var starts []int
	if strings.HasPrefix(raw, diffBoundary) {
		starts = append(starts, 0)
	}
	for i := 0; ; {
		j := strings.Index(raw[i:], "\n"+diffBoundary)
		if j < 0 {
			break
		}
		starts = append(starts, i+j+1)
		i += j + 1
	}
	if len(starts) == 0 {
		return raw, nil
	}

	files := make([]FileDiff, 0, len(starts))
	for k, s := range starts {
		end := len(raw)
		if k+1 < len(starts) {
			end = starts[k+1]
		}
		files = append(files, parseSegment(raw[s:end]))
	}
	if generated == nil {
		paths := make([]string, len(files))
		for i := range files {
			paths[i] = files[i].Path
		}
		generated = resolveDefaultGenerated(paths)
	}
	for i := range files {
		classify(&files[i], generated)
	}
	markGeneratedSiblings(files)
	markGeneratedPeers(files)
	for i := range files {
		if files[i].Generated() {
			files[i].GeneratedBy = generatedByHint(files[i].Path, files[i].Segment)
		}
	}
	return raw[:starts[0]], files
}

// parseSegment extracts metadata from a single per-file diff segment.
func parseSegment(seg string) FileDiff {
	fd := FileDiff{Segment: seg, DiffBytes: len(seg)}

	lines := strings.Split(seg, "\n")
	fd.OldPath, fd.Path = parseHeaderPaths(lines[0])

	inHunks := false
	for _, line := range lines[1:] {
		if !inHunks {
			switch {
			case strings.HasPrefix(line, "@@"):
				inHunks = true
			case strings.HasPrefix(line, `+++ "b/`):
				// Quoted form: +++ "b/path"
				fd.Path = unquotePath(strings.TrimPrefix(strings.TrimRight(line, "\t "), `+++ `))
				fd.Path = strings.TrimPrefix(fd.Path, "b/")
			case strings.HasPrefix(line, "+++ b/"):
				fd.Path = unquotePath(strings.TrimPrefix(line, "+++ b/"))
			case strings.HasPrefix(line, `--- "a/`):
				// Quoted form: --- "a/path"
				fd.OldPath = unquotePath(strings.TrimPrefix(strings.TrimRight(line, "\t "), `--- `))
				fd.OldPath = strings.TrimPrefix(fd.OldPath, "a/")
			case strings.HasPrefix(line, "--- a/"):
				fd.OldPath = unquotePath(strings.TrimPrefix(line, "--- a/"))
			case strings.HasPrefix(line, "rename to "):
				fd.Path = unquotePath(strings.TrimPrefix(line, "rename to "))
			case strings.HasPrefix(line, "rename from "):
				fd.OldPath = unquotePath(strings.TrimPrefix(line, "rename from "))
			case strings.HasPrefix(line, "Binary files ") && strings.HasSuffix(line, " differ"):
				fd.Binary = true
			case line == "GIT binary patch":
				fd.Binary = true
			case line == UnavailableMarker:
				fd.Unavailable = true
			}
			continue
		}
		switch {
		case strings.HasPrefix(line, "+") && !strings.HasPrefix(line, "+++"):
			fd.Insertions++
		case strings.HasPrefix(line, "-") && !strings.HasPrefix(line, "---"):
			fd.Deletions++
		}
	}

	if fd.OldPath == fd.Path {
		fd.OldPath = ""
	}
	return fd
}

// parseHeaderPaths extracts the a/ and b/ paths from a "diff --git" line.
// It handles both the unquoted form ("diff --git a/foo b/foo") and git's
// C-quoted form ("diff --git \"a/foo\" \"b/foo\"") used for paths containing
// non-ASCII characters or special bytes.
func parseHeaderPaths(header string) (oldPath, newPath string) {
	rest := strings.TrimPrefix(header, diffBoundary)
	rest = strings.TrimSpace(rest)

	// Quoted form: "a/..." "b/..."
	// consumeQuoted returns the token WITH surrounding quotes, so we must
	// unquote/unescape first (which strips the outer quotes) and only then
	// strip the a/ / b/ prefix.  Doing TrimPrefix before unquoting is a
	// no-op because the string starts with '"', not 'a'.
	if strings.HasPrefix(rest, `"`) {
		aQuoted, afterA := consumeQuoted(rest)
		afterA = strings.TrimLeft(afterA, " ")
		bQuoted, _ := consumeQuoted(afterA)
		oldPath = strings.TrimPrefix(unquotePath(aQuoted), "a/")
		newPath = strings.TrimPrefix(unquotePath(bQuoted), "b/")
		return oldPath, newPath
	}

	// Unquoted form: a/... b/...
	if i := strings.Index(rest, " b/"); i >= 0 {
		oldPath = unquotePath(strings.TrimPrefix(rest[:i], "a/"))
		newPath = unquotePath(rest[i+3:])
	}
	return oldPath, newPath
}

// consumeQuoted returns the content inside the leading double-quoted token
// (including the quotes) and the remainder of s after the closing quote.
// If s does not start with '"', it returns ("", s).
func consumeQuoted(s string) (quoted, rest string) {
	if !strings.HasPrefix(s, `"`) {
		return "", s
	}
	i := 1
	for i < len(s) {
		if s[i] == '\\' {
			i += 2 // skip escape sequence
			continue
		}
		if s[i] == '"' {
			return s[:i+1], s[i+1:]
		}
		i++
	}
	return s, "" // unterminated quote
}

// unquotePath strips trailing terminators and git's C-style quoting from a
// path token.  For quoted paths it removes the surrounding double-quotes and
// decodes octal escape sequences (\nnn) that git uses for non-ASCII bytes,
// producing a displayable (UTF-8) representation.  Full fidelity is not
// required; the goal is a non-empty, recognizable path string.
func unquotePath(p string) string {
	p = strings.TrimRight(p, "\t ")
	if len(p) >= 2 && strings.HasPrefix(p, `"`) && strings.HasSuffix(p, `"`) {
		inner := p[1 : len(p)-1]
		p = unescapeGitPath(inner)
	}
	return p
}

// unescapeGitPath decodes the C-style escape sequences that git inserts into
// quoted path strings.  Only octal sequences (\nnn) and common single-char
// escapes are handled; full C-string unescaping is not required.
func unescapeGitPath(s string) string {
	if !strings.ContainsRune(s, '\\') {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	i := 0
	for i < len(s) {
		if s[i] != '\\' || i+1 >= len(s) {
			b.WriteByte(s[i])
			i++
			continue
		}
		next := s[i+1]
		switch {
		case next >= '0' && next <= '7' && i+3 < len(s) && s[i+2] >= '0' && s[i+2] <= '7' && s[i+3] >= '0' && s[i+3] <= '7':
			// Octal escape \nnn
			val := (int(next-'0') << 6) | (int(s[i+2]-'0') << 3) | int(s[i+3]-'0')
			b.WriteByte(byte(val))
			i += 4
		case next == 'n':
			b.WriteByte('\n')
			i += 2
		case next == 't':
			b.WriteByte('\t')
			i += 2
		case next == '\\':
			b.WriteByte('\\')
			i += 2
		case next == '"':
			b.WriteByte('"')
			i += 2
		default:
			b.WriteByte(s[i])
			i++
		}
	}
	return b.String()
}

// classify sets fd.Reason for low-signal files. Precedence: binary content
// (or gitattributes -diff suppression) > generated/built path > minified
// content heuristics.
func classify(fd *FileDiff, generated func(string) bool) {
	classifyBody(fd, generated, isMinifiedBody(hunkBody(fd.Segment)))
}

func classifyBody(fd *FileDiff, generated func(string) bool, minified bool) {
	switch {
	case generated != nil && generated(fd.Path):
		// First: -diff makes git report "Binary files differ", and the
		// attribute says more than that: the file is build output.
		fd.Reason = ReasonGeneratedAttr
	case fd.Binary:
		fd.Reason = ReasonBinary
	case fd.Unavailable:
		fd.Reason = ReasonUnavailable
	case isGeneratedPath(fd.Path) || (fd.OldPath != "" && isGeneratedPath(fd.OldPath)):
		fd.Reason = ReasonGeneratedPath
	case hasGeneratedHeader(fd.Segment):
		fd.Reason = ReasonGeneratedHeader
	case minified && !isBoundedFixture(fd) && !isBoundedSVGGolden(fd):
		fd.Reason = ReasonMinified
	}
}

// isBoundedSVGGolden retains test expectations whose SVG path data naturally
// contains long lines. A small readable golden is review evidence, even when
// the generic minification heuristic mistakes its geometry for a bundle.
// The normal per-file and total budgets still apply; larger artifacts remain
// summarized, as do binary, unavailable, or generated-path segments above.
func isBoundedSVGGolden(fd *FileDiff) bool {
	if len(fd.Segment) > MaxFileDiffBytes {
		return false
	}
	lower := strings.ToLower(fd.Path)
	if !strings.HasSuffix(lower, ".golden.svg") {
		return false
	}
	for _, segment := range strings.Split(lower, "/") {
		if segment == "testdata" {
			return true
		}
	}
	return false
}

// isGeneratedPath reports whether the path matches common built-artifact
// patterns: known suffixes or a known directory anywhere above the basename.
func isGeneratedPath(path string) bool {
	lower := strings.ToLower(path)
	for _, suffix := range generatedSuffixes {
		if strings.HasSuffix(lower, suffix) {
			return true
		}
	}
	segments := strings.Split(lower, "/")
	for _, dir := range segments[:len(segments)-1] {
		if generatedDirs[dir] {
			return true
		}
	}
	return false
}

// hunkBody returns the segment content from the first hunk header onward.
func hunkBody(seg string) string {
	if strings.HasPrefix(seg, "@@") {
		return seg
	}
	if i := strings.Index(seg, "\n@@"); i >= 0 {
		return seg[i+1:]
	}
	return ""
}

// isMinifiedBody applies the minified-content heuristics: any extremely long
// line, or a very high average bytes-per-line over a non-trivial body.
func isMinifiedBody(body string) bool {
	if body == "" {
		return false
	}
	longest, lineCount := 0, 0
	for rest := body; rest != ""; {
		var line string
		if i := strings.IndexByte(rest, '\n'); i >= 0 {
			line, rest = rest[:i], rest[i+1:]
		} else {
			line, rest = rest, ""
		}
		lineCount++
		if len(line) > longest {
			longest = len(line)
		}
	}
	if longest > MaxSignalLineLen {
		return true
	}
	return len(body) >= MinifiedRatioMinBytes && len(body)/lineCount > MinifiedAvgBytesPerLine
}

// cutAtLineBoundary truncates s to at most n bytes, preferring the last
// complete line.
func cutAtLineBoundary(s string, n int) string {
	if len(s) <= n {
		return s
	}
	cut := s[:n]
	if i := strings.LastIndexByte(cut, '\n'); i > 0 {
		return cut[:i]
	}
	return cut
}

// summaryEntries returns the summary lines in original file order: one line
// per suppressed file, except that each generated group renders once, where
// its first file appeared.
func summaryEntries(files []FileDiff, groups []GeneratedGroup) []string {
	byFile := make(map[string]GeneratedGroup, len(files))
	for _, g := range groups {
		for _, p := range g.Files {
			byFile[p] = g
		}
	}
	emitted := map[string]bool{}
	var entries []string
	for _, f := range files {
		switch {
		case !f.LowSignal():
		case f.Generated():
			g := byFile[f.Path]
			if !emitted[g.Pattern] {
				emitted[g.Pattern] = true
				entries = append(entries, g.Line()+"\n")
			}
		default:
			entries = append(entries, summaryLine(f)+"\n")
		}
	}
	return entries
}

// IsFixturePath reports a path that holds expected test output: under testdata/
// or __snapshots__/, or named *.golden or *.snap. Such files change with the code
// they test.
func IsFixturePath(path string) bool {
	path = strings.ToLower(strings.ReplaceAll(path, "\\", "/"))
	if strings.HasSuffix(path, ".golden") || strings.HasSuffix(path, ".snap") {
		return true
	}
	elements := strings.Split(path, "/")
	for _, dir := range elements[:len(elements)-1] {
		if dir == "testdata" || dir == "__snapshots__" {
			return true
		}
	}
	return false
}

// isBoundedFixture retains a test fixture whose content looks minified because
// it is one long line (a JSON golden file). A person edited it; the model must
// see the change, and it must not count as generated. The per-file budget still
// applies: a fixture over MaxFileDiffBytes, or one cut by the capture limit,
// stays summarized.
func isBoundedFixture(fd *FileDiff) bool {
	return IsFixturePath(fd.Path) && !fd.truncated && len(fd.Segment) <= MaxFileDiffBytes
}
