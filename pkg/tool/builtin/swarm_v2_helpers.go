package builtin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"

	"m31labs.dev/buckley/internal/textdiff"
	"m31labs.dev/buckley/pkg/agentcoord"
	"m31labs.dev/buckley/pkg/overlay"
	"m31labs.dev/buckley/pkg/subagent"
)

func releaseCoordinatorClaims(ctx context.Context, coordinator agentcoord.Coordinator, runID, reason string) {
	if coordinator == nil || strings.TrimSpace(runID) == "" {
		return
	}
	if _, ok := coordinator.(*subagent.Coordinator); !ok {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	_ = coordinator.Release(ctx, agentcoord.ClaimRequest{RunID: runID}, reason)
}

const (
	maxUpstreamHandoffBytes     = 4096
	maxUpstreamHandoffPerWorker = 1500
	maxReviewDiffBytes          = 8192
)

type swarmHandoff struct {
	index                                    int
	id, role, state, commit, answer, summary string
	promoted                                 []string
}

// The controller lock protects the dependency list and receipts during capture.
func snapshotHandoff(w *swarmWorker, rec *swarmRecord) swarmHandoff {
	h := swarmHandoff{index: w.index, id: w.id, role: w.role, state: rec.State, commit: rec.CommitSHA, answer: rec.Answer, summary: rec.Summary}
	if rec.Overlay != nil {
		h.promoted = append([]string(nil), rec.Overlay.PromotedFiles...)
	}
	return h
}

func buildUpstreamHandoffBlock(deps []swarmHandoff) string {
	if len(deps) == 0 {
		return ""
	}
	var b bytes.Buffer
	b.WriteString("## Upstream Worker Handoffs\n")
	for _, dep := range deps {
		start := b.Len()
		if dep.id == "" {
			dep.id = fmt.Sprintf("#%d", dep.index)
		}
		if dep.role == "" {
			dep.role = "worker"
		}
		fmt.Fprintf(&b, "- **%s** (%s, %s)", dep.id, dep.role, dep.state)
		if len(dep.promoted) > 0 {
			fmt.Fprintf(&b, " — changed: %s", strings.Join(dep.promoted, ", "))
		}
		if dep.commit != "" {
			fmt.Fprintf(&b, " [commit %s]", dep.commit[:min(8, len(dep.commit))])
		}
		b.WriteByte('\n')
		body := strings.TrimSpace(dep.answer)
		if body == "" {
			body = strings.TrimSpace(dep.summary)
		}
		if len(body) > maxUpstreamHandoffPerWorker {
			body = strings.TrimSpace(body[:maxUpstreamHandoffPerWorker]) + "... [truncated]"
		}
		if body != "" {
			for line := range strings.SplitSeq(body, "\n") {
				b.WriteString("  ")
				b.WriteString(line)
				b.WriteByte('\n')
			}
		}
		if b.Len() > maxUpstreamHandoffBytes {
			b.Truncate(start)
			b.WriteString("- ... [remaining handoffs truncated]\n")
			break
		}
	}
	return strings.TrimSpace(b.String())
}

func buildReviewContextBlock(seedChanges []overlay.FileChange) string {
	var b strings.Builder
	b.WriteString("## Code Review & Gate Contract\n")
	b.WriteString("Inspect the staged changes carefully. You are a read-only gate reviewer.\n")
	b.WriteString("Your final response MUST end with a line matching `VERDICT: APPROVE` or `VERDICT: REJECT: <concise reason>`.\n")
	if len(seedChanges) > 0 {
		b.WriteString("\nStaged upstream diffs:\n")
		for _, ch := range seedChanges {
			patch := textdiff.Unified(ch.RelPath, string(ch.Base), string(ch.After))
			if patch == "" {
				continue
			}
			if b.Len()+len(patch) > maxReviewDiffBytes {
				remain := maxReviewDiffBytes - b.Len()
				if remain > 64 {
					b.WriteString(patch[:remain])
				}
				b.WriteString("\n... [diff truncated]\n")
				break
			}
			b.WriteString(patch)
			if !strings.HasSuffix(patch, "\n") {
				b.WriteString("\n")
			}
		}
	}
	return strings.TrimSpace(b.String())
}

func parseReviewGateVerdict(answer string) (passed bool, reason string) {
	trimmed := strings.TrimSpace(answer)
	if trimmed == "" {
		return false, "review gate produced empty verdict"
	}
	// Check structured JSON verdict if returned directly.
	if strings.HasPrefix(trimmed, "{") {
		var obj struct {
			Verdict string `json:"verdict"`
			Reason  string `json:"reason"`
		}
		if json.Unmarshal([]byte(trimmed), &obj) == nil && obj.Verdict != "" {
			switch strings.ToUpper(strings.TrimSpace(obj.Verdict)) {
			case "APPROVE", "APPROVED", "PASS":
				return true, ""
			case "REJECT", "REJECTED", "FAIL":
				r := strings.TrimSpace(obj.Reason)
				if r == "" {
					r = "rejected by review gate"
				}
				return false, r
			}
		}
	}
	lines := strings.Split(trimmed, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		line := strings.TrimSpace(lines[i])
		if line == "" {
			continue
		}
		upper := strings.ToUpper(line)
		if idx := strings.Index(upper, "VERDICT:"); idx >= 0 {
			rest := strings.TrimSpace(line[idx+len("VERDICT:"):])
			restUpper := strings.ToUpper(rest)
			if strings.HasPrefix(restUpper, "REJECT") {
				reasonText := strings.TrimSpace(strings.TrimPrefix(rest[len("REJECT"):], ":"))
				if strings.HasPrefix(strings.ToUpper(reasonText), "ED") {
					reasonText = strings.TrimSpace(strings.TrimPrefix(reasonText[2:], ":"))
				}
				if reasonText == "" {
					reasonText = "rejected by review gate"
				}
				return false, reasonText
			}
			if strings.HasPrefix(restUpper, "APPROVE") {
				return true, ""
			}
		}
	}
	return false, "review gate did not emit VERDICT: APPROVE or VERDICT: REJECT"
}

func formatRetryFeedback(attempt, maxRetries int, prevErr, prevSummary, prevAnswer string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "## [Retry Attempt %d of %d]\n", attempt, maxRetries)
	b.WriteString("Your previous attempt failed. Fix the root cause below and re-verify before completing.\n")
	if prevErr != "" {
		fmt.Fprintf(&b, "Previous error: %s\n", prevErr)
	}
	tail := strings.TrimSpace(prevSummary)
	if tail == "" {
		tail = strings.TrimSpace(prevAnswer)
	}
	if len(tail) > 1500 {
		tail = "...\n" + tail[len(tail)-1500:]
	}
	if tail != "" {
		fmt.Fprintf(&b, "Previous diagnostics:\n%s\n", tail)
	}
	return strings.TrimSpace(b.String())
}

func injectCombinedGoTestParallelism(cmdStr string, p int) string {
	trimmed := strings.TrimSpace(cmdStr)
	if p <= 0 || !strings.HasPrefix(trimmed, "go test ") {
		return cmdStr
	}
	if strings.Contains(trimmed, " -p ") || strings.Contains(trimmed, " -p=") {
		return cmdStr
	}
	return fmt.Sprintf("go test -p %d %s", p, strings.TrimSpace(strings.TrimPrefix(trimmed, "go test ")))
}

// Keep the original verifier diagnostic intact for worker feedback while
// exposing both the classification and the command error to the reconciler.
type unavailableVerification struct{ error }

func (e unavailableVerification) Unwrap() []error {
	return []error{overlay.ErrVerificationUnavailable, e.error}
}

func buildCombinedVerifyFn(workDir, defaultVerifyCmd, verificationWrapper string, stagedCount, childProcs int) func(context.Context, *overlay.Session, overlay.StructuralDelta) error {
	return func(vCtx context.Context, combined *overlay.Session, delta overlay.StructuralDelta) error {
		var verifyBin string
		var verifyArgs []string
		var verifyDir string
		var extraEnv []string
		pkgLimit := 2
		if childProcs > 0 {
			pkgLimit = min(pkgLimit, childProcs)
		}
		cmdToRun := strings.TrimSpace(defaultVerifyCmd)
		if strings.EqualFold(cmdToRun, "auto") {
			cmdToRun = overlay.SuggestVerificationCommand(combined.Root(), delta.ChangedFiles, nil)
		}
		if cmdToRun != "" {
			cmdStr := cmdToRun
			if stagedCount > 1 {
				cmdStr = injectCombinedGoTestParallelism(cmdStr, pkgLimit)
			}
			if verificationWrapper != "" && !wrapperTokensAlreadyApplied(verificationWrapper, cmdStr) {
				cmdStr = verificationWrapper + " " + cmdStr
			}
			verifyBin, verifyArgs, verifyDir = combined.WrapCommand("sh", []string{"-c", cmdStr})
		} else if stagedCount > 1 {
			if goModDir := findGoModDir(workDir); goModDir != "" {
				seenPkgs := make(map[string]bool)
				var goPkgs []string
				for _, files := range [][]string{delta.ChangedFiles, delta.ImpactedFiles} {
					for _, f := range files {
						if !strings.HasSuffix(f, ".go") {
							continue
						}
						absPath := filepath.Join(workDir, filepath.FromSlash(f))
						rel, err := filepath.Rel(goModDir, absPath)
						if err != nil {
							continue
						}
						if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
							continue
						}
						dir := filepath.Dir(rel)
						pkg := "."
						if dir != "." {
							pkg = "./" + filepath.ToSlash(dir)
						}
						if !seenPkgs[pkg] {
							seenPkgs[pkg] = true
							goPkgs = append(goPkgs, pkg)
						}
					}
				}
				sort.Strings(goPkgs)
				if len(goPkgs) > 0 {
					runFlag := "-run=^$"
					if delta.SignatureChanged && delta.SuggestedRunRegex != "" {
						runFlag = "-run=" + delta.SuggestedRunRegex
					}
					args := append([]string{"test", "-p", strconv.Itoa(pkgLimit), runFlag}, goPkgs...)
					if verificationWrapper != "" {
						wrapParts := strings.Fields(verificationWrapper)
						idx := 0
						for idx < len(wrapParts) && strings.Contains(wrapParts[idx], "=") {
							eq := strings.Index(wrapParts[idx], "=")
							if eq <= 0 {
								break
							}
							extraEnv = append(extraEnv, wrapParts[idx])
							idx++
						}
						if idx < len(wrapParts) {
							cmdArgs := append(append([]string(nil), wrapParts[idx+1:]...), append([]string{"go"}, args...)...)
							verifyBin, verifyArgs, verifyDir = combined.WrapCommand(wrapParts[idx], cmdArgs)
						} else {
							verifyBin, verifyArgs, verifyDir = combined.WrapCommand("go", args)
						}
					} else {
						verifyBin, verifyArgs, verifyDir = combined.WrapCommand("go", args)
					}
				}
			}
		}
		if verifyBin != "" {
			goTmpDir, tmpErr := os.MkdirTemp("", "buckley-combined-gotmp-")
			if tmpErr != nil {
				goTmpDir = ""
			} else {
				defer os.RemoveAll(goTmpDir)
			}
			var cargoTargetDir string
			if strings.Contains(cmdToRun, "cargo ") && strings.TrimSpace(os.Getenv("CARGO_TARGET_DIR")) == "" {
				if cdir, cerr := os.MkdirTemp("", "buckley-combined-cargo-target-"); cerr == nil {
					cargoTargetDir = cdir
					defer os.RemoveAll(cargoTargetDir)
				}
			}
			cmd := exec.CommandContext(vCtx, verifyBin, verifyArgs...)
			cmd.Dir = verifyDir
			if goTmpDir != "" {
				cmd.Env = replaceEnvironmentValue(os.Environ(), "GOTMPDIR", goTmpDir)
				if strings.TrimSpace(os.Getenv("RUFF_CACHE_DIR")) == "" {
					cmd.Env = replaceEnvironmentValue(cmd.Env, "RUFF_CACHE_DIR", filepath.Join(goTmpDir, "ruff-cache"))
				}
				if strings.TrimSpace(os.Getenv("MYPY_CACHE_DIR")) == "" {
					cmd.Env = replaceEnvironmentValue(cmd.Env, "MYPY_CACHE_DIR", filepath.Join(goTmpDir, "mypy-cache"))
				}
			}
			if cargoTargetDir != "" {
				if cmd.Env == nil {
					cmd.Env = os.Environ()
				}
				cmd.Env = replaceEnvironmentValue(cmd.Env, "CARGO_TARGET_DIR", cargoTargetDir)
			}
			if childProcs > 0 || strings.TrimSpace(os.Getenv("GOMAXPROCS")) == "" {
				if cmd.Env == nil {
					cmd.Env = os.Environ()
				}
				gomax := childProcs
				if gomax == 0 {
					gomax = min(6, runtime.GOMAXPROCS(0))
				}
				cmd.Env = replaceEnvironmentValue(cmd.Env, "GOMAXPROCS", strconv.Itoa(gomax))
			}
			if len(extraEnv) > 0 {
				if cmd.Env == nil {
					cmd.Env = os.Environ()
				}
				for _, kv := range extraEnv {
					if eq := strings.Index(kv, "="); eq > 0 {
						cmd.Env = replaceEnvironmentValue(cmd.Env, kv[:eq], kv[eq+1:])
					}
				}
			}
			if out, status, err := runCombinedVerification(vCtx, cmd); err != nil {
				failure := fmt.Errorf("combined verification failed: %w: %s", err, strings.TrimSpace(out))
				// A direct signal or launch error has no exit status. Shells
				// report a killed child as 128+signal and timeout uses 124.
				if status < 0 || status == 124 || status == 126 || status == 127 ||
					(status > 128 && status <= 128+64) || errors.Is(err, context.DeadlineExceeded) {
					return unavailableVerification{failure}
				}
				return failure
			}
		}
		return nil
	}
}

func runCombinedOverlayAutoRepair(
	ctx context.Context,
	tool *SubagentTool,
	coordinator agentcoord.Coordinator,
	batch *swarmOverlayBatch,
	ctrl *swarmController,
	workDir string,
	repairModel string,
	defaultVerifyCmd string,
	verificationWrapper string,
	maxRepairAttempts int,
	initialReceipt overlay.OverlayReceipt,
	initialErr error,
) (overlay.OverlayReceipt, string, *swarmRecord, error) {
	if batch == nil || batch.reconciler == nil || coordinator == nil {
		return initialReceipt, "", nil, initialErr
	}
	if maxRepairAttempts <= 0 {
		return initialReceipt, "", nil, initialErr
	}
	lastReceipt := initialReceipt
	lastErr := initialErr
	var lastRepairRunID string
	var lastRepairRec *swarmRecord

	for attempt := 1; attempt <= maxRepairAttempts; attempt++ {
		repairChanges, conflictFiles, prepErr := batch.reconciler.PrepareRepairChanges()
		if prepErr != nil || len(repairChanges) == 0 {
			return lastReceipt, lastRepairRunID, lastRepairRec, lastErr
		}
		seenRes := map[string]bool{}
		var resources []string
		for _, cf := range conflictFiles {
			if !seenRes[cf] {
				seenRes[cf] = true
				resources = append(resources, cf)
			}
		}
		for _, ch := range repairChanges {
			if !seenRes[ch.RelPath] {
				seenRes[ch.RelPath] = true
				resources = append(resources, ch.RelPath)
			}
		}
		sort.Strings(resources)

		vc := strings.TrimSpace(defaultVerifyCmd)
		if vc == "" || strings.EqualFold(vc, "auto") {
			vc = overlay.SuggestVerificationCommand(workDir, resources, repairChanges)
		}

		var prompt strings.Builder
		fmt.Fprintf(&prompt, "Combined-overlay auto-repair pass %d/%d.\n", attempt, maxRepairAttempts)
		fmt.Fprintf(&prompt, "Reconciliation or combined verification failed with:\n%v\n\n", lastErr)
		if len(conflictFiles) > 0 {
			fmt.Fprintf(&prompt, "Files with conflict markers (`<<<<<<<` / `=======` / `>>>>>>>`): %s\n", strings.Join(conflictFiles, ", "))
		}
		prompt.WriteString("Resolve any conflict markers cleanly, fix any cross-worker build/test issues inside your overlay, and run verification before finishing.")
		if hydrated, _ := overlay.HydrateContext(workDir, resources, repairChanges, overlay.HydrateOptions{TaskHint: prompt.String()}); hydrated != "" {
			prompt.WriteString("\n\n")
			prompt.WriteString(hydrated)
		}

		taskID := fmt.Sprintf("swarm-repair-%d-%s", attempt, strings.ReplaceAll(lastRepairRunID, " ", ""))
		if taskID == fmt.Sprintf("swarm-repair-%d-", attempt) {
			taskID = fmt.Sprintf("swarm-repair-%d", attempt)
		}
		launchParams := map[string]any{
			"initial_task":       prompt.String(),
			"model":              repairModel,
			"resources":          resources,
			"isolation":          overlay.ModeOverlay,
			"timeout_seconds":    180,
			"max_model_requests": 14,
			"task_id":            taskID,
		}
		if vc != "" {
			launchParams["verification_command"] = vc
		}
		// Seed this repair session with the combined + conflict-marked repairChanges.
		batch.registerWorkerLaunch(taskID, nil, repairChanges, nil)
		if ctrl != nil {
			ctrl.emitEvent("overlay.repair", fmt.Sprintf("__repair_%d", attempt), -1, "", fmt.Sprintf("starting repair attempt %d/%d", attempt, maxRepairAttempts), map[string]any{"conflicts": conflictFiles})
		}
		res, err := tool.spawnAdmitted(ctx, coordinator, launchParams, true, true)
		if err != nil || res == nil || !res.Success {
			if err != nil {
				lastErr = fmt.Errorf("%w (repair attempt %d failed to spawn: %v)", lastErr, attempt, err)
			} else if res != nil && res.Error != "" {
				lastErr = fmt.Errorf("%w (repair attempt %d failed: %s)", lastErr, attempt, res.Error)
			}
			continue
		}
		run, ok := res.Data["run"].(agentcoord.Run)
		if !ok || run.ID == "" {
			continue
		}
		finalRun, werr := coordinator.Wait(ctx, run.ID)
		releaseCoordinatorClaims(ctx, coordinator, run.ID, "auto-repair pass finished")
		rec := swarmRecord{Index: -attempt, ID: fmt.Sprintf("__repair_%d", attempt), Model: repairModel, Role: "repair"}
		rec.applyRun(finalRun)
		if werr != nil || finalRun.State != agentcoord.RunCompleted || rec.Error != "" {
			if werr != nil && rec.Error == "" {
				rec.Error = werr.Error()
			}
			lastRepairRec = &rec
			continue
		}

		// Merge repairChanges + repair worker edits cleanly via StageChanges from reconciler.
		repairEdits, sErr := batch.reconciler.SeedChangesForWorkers([]string{finalRun.ID})
		if sErr != nil {
			lastErr = fmt.Errorf("%w (extract repair edits: %v)", lastErr, sErr)
			lastRepairRec = &rec
			continue
		}
		repairPaths := make([]string, 0, len(repairEdits))
		for _, ch := range repairEdits {
			repairPaths = append(repairPaths, ch.RelPath)
		}
		sort.Strings(repairPaths)
		rec.Overlay = &overlay.OverlayReceipt{PromotedFiles: repairPaths}

		mergedByRel := make(map[string]overlay.FileChange, len(repairChanges)+len(repairEdits))
		for _, ch := range repairChanges {
			mergedByRel[ch.RelPath] = ch
		}
		for _, ch := range repairEdits {
			if prev, ok := mergedByRel[ch.RelPath]; ok {
				ch.Base = prev.Base
				ch.BaseExists = prev.BaseExists
				ch.BaseMode = prev.BaseMode
			}
			mergedByRel[ch.RelPath] = ch
		}
		merged := make([]overlay.FileChange, 0, len(mergedByRel))
		for _, ch := range mergedByRel {
			merged = append(merged, ch)
		}
		sort.Slice(merged, func(i, j int) bool { return merged[i].RelPath < merged[j].RelPath })

		if err := batch.reconciler.ReplaceAllStaged(finalRun.ID, merged); err != nil {
			lastErr = fmt.Errorf("%w (replace staged with repair: %v)", lastErr, err)
			lastRepairRec = &rec
			continue
		}

		verifyFn := buildCombinedVerifyFn(workDir, defaultVerifyCmd, verificationWrapper, 2, batch.verifyChildGOMAXPROCS)
		receipt, commitErr := batch.reconciler.CommitBatch(ctx, verifyFn)
		lastReceipt = receipt
		lastRepairRunID = finalRun.ID
		lastRepairRec = &rec
		if commitErr == nil {
			if ctrl != nil {
				ctrl.emitEvent("overlay.repair", rec.ID, -1, finalRun.ID, fmt.Sprintf("repair attempt %d succeeded", attempt), map[string]any{"promoted": receipt.PromotedFiles})
			}
			return receipt, finalRun.ID, &rec, nil
		}
		lastErr = commitErr
	}
	return lastReceipt, lastRepairRunID, lastRepairRec, lastErr
}

func topologicalWorkerOrder(workers []swarmWorker, depIndices [][]int) []int {
	n := len(workers)
	indegree := make([]int, n)
	dependents := make([][]int, n)
	for i := 0; i < n; i++ {
		for _, dep := range depIndices[i] {
			if dep >= 0 && dep < n {
				indegree[i]++
				dependents[dep] = append(dependents[dep], i)
			}
		}
	}
	var queue []int
	for i := 0; i < n; i++ {
		if indegree[i] == 0 {
			queue = append(queue, i)
		}
	}
	var order []int
	emitted := make([]bool, n)
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		if emitted[cur] {
			continue
		}
		emitted[cur] = true
		order = append(order, cur)
		for _, dep := range dependents[cur] {
			indegree[dep]--
			if indegree[dep] == 0 {
				queue = append(queue, dep)
			}
		}
	}
	for i := 0; i < n; i++ {
		if !emitted[i] {
			order = append(order, i)
		}
	}
	return order
}

func attributePromotedFilesForCommit(
	workers []swarmWorker,
	depIndices [][]int,
	records []swarmRecord,
	succeeded []bool,
	promotedFiles []string,
	repairRec *swarmRecord,
) []struct {
	workerIdx int
	model     string
	effort    string
	id        string
	runID     string
	paths     []string
} {
	if len(promotedFiles) == 0 {
		return nil
	}
	promotedSet := make(map[string]bool, len(promotedFiles))
	for _, p := range promotedFiles {
		promotedSet[p] = true
	}
	order := topologicalWorkerOrder(workers, depIndices)
	// Attribute each promoted file to the LAST topological succeeded writable worker that touched or declared it.
	ownerByFile := make(map[string]int, len(promotedFiles))
	for _, idx := range order {
		if !succeeded[idx] {
			continue
		}
		if records[idx].Overlay != nil {
			for _, f := range records[idx].Overlay.PromotedFiles {
				if promotedSet[f] {
					ownerByFile[f] = idx
				}
			}
		}
	}
	if repairRec != nil && repairRec.Overlay != nil {
		for _, f := range repairRec.Overlay.PromotedFiles {
			if promotedSet[f] {
				ownerByFile[f] = -2
			}
		}
	}
	// Fallback: any promoted file not recorded in Overlay (or written by repair pass).
	repairIdx := -1
	if repairRec != nil {
		repairIdx = -2
	}
	for _, p := range promotedFiles {
		if _, ok := ownerByFile[p]; ok {
			continue
		}
		if repairIdx == -2 {
			ownerByFile[p] = -2
			continue
		}
		for _, idx := range order {
			if !succeeded[idx] {
				continue
			}
			for _, res := range workers[idx].resources {
				clean := strings.TrimSpace(res)
				if colon := strings.Index(clean, "::decl:"); colon >= 0 {
					clean = clean[:colon]
				}
				if clean == p {
					ownerByFile[p] = idx
				}
			}
		}
	}

	pathsByOwner := make(map[int][]string)
	for _, p := range promotedFiles {
		if owner, ok := ownerByFile[p]; ok {
			pathsByOwner[owner] = append(pathsByOwner[owner], p)
		}
	}

	var plan []struct {
		workerIdx int
		model     string
		effort    string
		id        string
		runID     string
		paths     []string
	}
	for _, idx := range order {
		paths := pathsByOwner[idx]
		if len(paths) == 0 {
			continue
		}
		sort.Strings(paths)
		plan = append(plan, struct {
			workerIdx int
			model     string
			effort    string
			id        string
			runID     string
			paths     []string
		}{
			workerIdx: idx,
			model:     workers[idx].model,
			effort:    workers[idx].effort,
			id:        workers[idx].id,
			runID:     records[idx].RunID,
			paths:     paths,
		})
	}
	if repairRec != nil && len(pathsByOwner[-2]) > 0 {
		paths := pathsByOwner[-2]
		sort.Strings(paths)
		plan = append(plan, struct {
			workerIdx int
			model     string
			effort    string
			id        string
			runID     string
			paths     []string
		}{
			workerIdx: -1,
			model:     repairRec.Model,
			effort:    "",
			id:        repairRec.ID,
			runID:     repairRec.RunID,
			paths:     paths,
		})
	}
	return plan
}
