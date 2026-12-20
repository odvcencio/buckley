package builtin

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	"m31labs.dev/buckley/pkg/agentcoord"
	"m31labs.dev/buckley/pkg/overlay"
)

type tournamentCandidateResult struct {
	idx        int
	model      string
	taskID     string
	runID      string
	run        agentcoord.Run
	err        error
	durationMS int64
	diffLines  int
	diffFiles  int
	costUSD    float64
	passed     bool
}

func countOverlayDiffMetrics(changes []overlay.FileChange) (diffLines, diffFiles int) {
	if len(changes) == 0 {
		return 0, 0
	}
	diffFiles = len(changes)
	for _, ch := range changes {
		before := overlayTextLines(string(ch.Base))
		if !ch.BaseExists {
			before = nil
		}
		after := overlayTextLines(string(ch.After))
		if ch.Deleted {
			after = nil
		}
		diffLines += absInt(len(after)-len(before)) + lineDeltaCount(before, after)
	}
	return diffLines, diffFiles
}

func absInt(v int) int {
	if v < 0 {
		return -v
	}
	return v
}

func lineDeltaCount(before, after []string) int {
	n := min(len(before), len(after))
	diff := 0
	for i := 0; i < n; i++ {
		if before[i] != after[i] {
			diff++
		}
	}
	return diff
}

func candidateCostUSD(run agentcoord.Run) float64 {
	if run.Result.Usage == nil {
		return 0
	}
	if run.Result.Usage.CostUSD > 0 {
		return run.Result.Usage.CostUSD
	}
	if run.Result.Usage.EstimatedCostUSD > 0 {
		return run.Result.Usage.EstimatedCostUSD
	}
	return 0
}

// selectTournamentWinner deterministically chooses the best passing candidate:
// smallest line diff -> fewest changed files -> lowest costUSD -> lowest durationMS -> lowest candidate index.
func selectTournamentWinner(results []tournamentCandidateResult) (tournamentCandidateResult, bool) {
	var winner tournamentCandidateResult
	found := false
	for _, candidate := range results {
		if !candidate.passed {
			continue
		}
		if !found || tournamentCandidateLess(candidate, winner) {
			winner = candidate
			found = true
		}
	}
	return winner, found
}

func tournamentCandidateLess(a, b tournamentCandidateResult) bool {
	if a.diffLines != b.diffLines {
		return a.diffLines < b.diffLines
	}
	if a.diffFiles != b.diffFiles {
		return a.diffFiles < b.diffFiles
	}
	if a.costUSD != b.costUSD {
		return a.costUSD < b.costUSD
	}
	if a.durationMS != b.durationMS {
		return a.durationMS < b.durationMS
	}
	return a.idx < b.idx
}

func buildAdversarialTaskPrompts(w swarmWorker) (redTask, blueTask string) {
	contract := strings.TrimSpace(w.task)
	redTask = fmt.Sprintf(
		"[ADVERSARIAL RED — TESTS ONLY]\n"+
			"You may create or edit ONLY *_test.go files within the claimed resources. Never modify non-test implementation files.\n"+
			"Write thorough failing/contract reproduction tests capturing every requirement below:\n\n%s",
		contract,
	)
	blueTask = fmt.Sprintf(
		"[ADVERSARIAL BLUE — IMPLEMENTATION ONLY]\n"+
			"You may modify ONLY non-test implementation files within the claimed resources. Never create or edit *_test.go files.\n"+
			"Implement the production change cleanly to satisfy this contract:\n\n%s",
		contract,
	)
	return redTask, blueTask
}

func launchTournament(
	waitCtx context.Context,
	tool *SubagentTool,
	coordinator agentcoord.Coordinator,
	runner *buckleySubagentRunner,
	batch *swarmOverlayBatch,
	ctrl *swarmController,
	workDir string,
	i int,
	attemptNum int,
	token uint64,
	w swarmWorker,
	baseParams map[string]any,
	depRunIDs []string,
	seedChanges []overlay.FileChange,
	partialChanges []overlay.FileChange,
	scratchDisabled bool,
	userInitiated bool,
	verifySem chan struct{},
	defaultVC string,
	verificationWrapper string,
	emitRecord func(int),
	completions chan<- swarmCompletion,
) bool {
	n := w.tournamentN
	if n <= 0 {
		n = 3
	}
	models := w.tournamentModels
	if len(models) == 0 {
		models = []string{w.model}
	}

	type spawnedCand struct {
		idx     int
		model   string
		taskID  string
		runID   string
		started time.Time
		extraID string
	}
	var spawned []spawnedCand
	var lastSpawnErr string
	dl, hasDL := waitCtx.Deadline()

	for cIdx := 0; cIdx < n; cIdx++ {
		candModel := strings.TrimSpace(models[cIdx%len(models)])
		if candModel == "" {
			candModel = w.model
		}
		if strings.EqualFold(w.verifyMode, "adversarial") {
			// Run an isolated Red/Blue pair per tournament candidate slot.
			redTaskID := fmt.Sprintf("swarm-%s-t%d-red", uuid.NewString(), cIdx)
			blueTaskID := fmt.Sprintf("swarm-%s-t%d-blue", uuid.NewString(), cIdx)
			redTask, blueTask := buildAdversarialTaskPrompts(w)
			redParams := copySwarmParams(baseParams)
			blueParams := copySwarmParams(baseParams)
			redParams["model"], blueParams["model"] = candModel, candModel
			redParams["task_id"], blueParams["task_id"] = redTaskID, blueTaskID
			redParams["initial_task"], blueParams["initial_task"] = redTask, blueTask
			if runner != nil {
				cw := w
				cw.model = candModel
				redEnv := buildWorkerEnvExtras(ctrl, cw, scratchDisabled, dl)
				blueEnv := buildWorkerEnvExtras(ctrl, cw, scratchDisabled, dl)
				if !hasDL {
					redEnv = buildWorkerEnvExtras(ctrl, cw, scratchDisabled, time.Time{})
					blueEnv = buildWorkerEnvExtras(ctrl, cw, scratchDisabled, time.Time{})
				}
				redEnv["BUCKLEY_ADVERSARIAL_ROLE"] = "red"
				blueEnv["BUCKLEY_ADVERSARIAL_ROLE"] = "blue"
				runner.registerWorkerEnv(redTaskID, redEnv)
				runner.registerWorkerEnv(blueTaskID, blueEnv)
			}
			if batch != nil {
				batch.registerWorkerLaunch(redTaskID, depRunIDs, seedChanges, partialChanges)
				batch.registerWorkerLaunch(blueTaskID, depRunIDs, seedChanges, partialChanges)
			}
			redRes, redErr := tool.spawnAdmitted(waitCtx, coordinator, redParams, userInitiated, true)
			blueRes, blueErr := tool.spawnAdmitted(waitCtx, coordinator, blueParams, userInitiated, true)
			var redRun, blueRun agentcoord.Run
			if redRes != nil {
				redRun, _ = redRes.Data["run"].(agentcoord.Run)
			}
			if blueRes != nil {
				blueRun, _ = blueRes.Data["run"].(agentcoord.Run)
			}
			if redErr != nil || blueErr != nil || redRun.ID == "" || blueRun.ID == "" {
				if redRun.ID != "" && coordinator != nil {
					_, _ = coordinator.Cancel(context.Background(), redRun.ID, "paired adversarial spawn failed")
				}
				if blueRun.ID != "" && coordinator != nil {
					_, _ = coordinator.Cancel(context.Background(), blueRun.ID, "paired adversarial spawn failed")
				}
				lastSpawnErr = firstNonEmptyStr(errString(redErr), errString(blueErr), "tournament adversarial candidate spawn failed")
				continue
			}
			spawned = append(spawned, spawnedCand{idx: cIdx, model: candModel, taskID: redTaskID, runID: redRun.ID, extraID: blueRun.ID, started: time.Now()})
			continue
		}

		candTaskID := fmt.Sprintf("swarm-%s-t%d", uuid.NewString(), cIdx)
		candParams := copySwarmParams(baseParams)
		candParams["model"] = candModel
		candParams["task_id"] = candTaskID
		if runner != nil {
			cw := w
			cw.model = candModel
			var deadline time.Time
			if hasDL {
				deadline = dl
			}
			runner.registerWorkerEnv(candTaskID, buildWorkerEnvExtras(ctrl, cw, scratchDisabled, deadline))
		}
		if batch != nil {
			batch.registerWorkerLaunch(candTaskID, depRunIDs, seedChanges, partialChanges)
		}
		res, err := tool.spawnAdmitted(waitCtx, coordinator, candParams, userInitiated, true)
		var run agentcoord.Run
		if res != nil {
			run, _ = res.Data["run"].(agentcoord.Run)
		}
		if err != nil || res == nil || !res.Success || run.ID == "" {
			if err != nil {
				lastSpawnErr = err.Error()
			} else if res != nil && res.Error != "" {
				lastSpawnErr = res.Error
			} else {
				lastSpawnErr = "tournament candidate spawn failed"
			}
			continue
		}
		spawned = append(spawned, spawnedCand{idx: cIdx, model: candModel, taskID: candTaskID, runID: run.ID, started: time.Now()})
	}

	if len(spawned) == 0 {
		if lastSpawnErr == "" {
			lastSpawnErr = "all tournament candidates failed to spawn"
		}
		ctrl.mu.Lock()
		if ctrl.activeAttemptToken[i] == token {
			ctrl.failed[i] = true
			ctrl.done[i] = true
			ctrl.records[i].Error = lastSpawnErr
			snap := ctrl.snapshotLocked()
			ctrl.mu.Unlock()
			ctrl.writeSnapshot(snap)
			emitRecord(i)
		} else {
			ctrl.mu.Unlock()
		}
		return false
	}

	ctrl.mu.Lock()
	if ctrl.activeAttemptToken[i] != token {
		ctrl.mu.Unlock()
		for _, sc := range spawned {
			if coordinator != nil {
				_, _ = coordinator.Cancel(context.Background(), sc.runID, "superseded by operator control")
				if sc.extraID != "" {
					_, _ = coordinator.Cancel(context.Background(), sc.extraID, "superseded by operator control")
				}
			}
			if batch != nil && batch.reconciler != nil {
				batch.reconciler.DiscardWorker(sc.runID)
				if sc.extraID != "" {
					batch.reconciler.DiscardWorker(sc.extraID)
				}
			}
		}
		return false
	}
	ctrl.records[i].RunID = spawned[0].runID
	ctrl.records[i].Model = spawned[0].model
	ctrl.workerTaskIDs[i] = spawned[0].taskID
	ctrl.launched[i] = true
	ctrl.running++
	snap := ctrl.snapshotLocked()
	label := ctrl.workerIDOrIndex(i)
	ctrl.mu.Unlock()

	ctrl.writeSnapshot(snap)
	ctrl.emitEvent("worker.launched", label, i, spawned[0].runID, fmt.Sprintf("attempt %d tournament=%d", attemptNum, len(spawned)), nil)

	go func(idx int, tok uint64, cands []spawnedCand) {
		ch := make(chan tournamentCandidateResult, len(cands))
		var observedUsages []*agentcoord.WorkerUsage
		for _, cand := range cands {
			go func(sc spawnedCand) {
				if sc.extraID != "" {
					rRun, rErr := coordinator.Wait(waitCtx, sc.runID)
					bRun, bErr := coordinator.Wait(waitCtx, sc.extraID)
					dur := time.Since(sc.started).Milliseconds()
					mergedUsage := mergeSpeculativeRaceUsage(rRun.Result.Usage, []*agentcoord.WorkerUsage{rRun.Result.Usage, bRun.Result.Usage})
					combinedRun := rRun
					combinedRun.Result.Usage = mergedUsage
					passed := rErr == nil && bErr == nil && rRun.State == agentcoord.RunCompleted && bRun.State == agentcoord.RunCompleted &&
						strings.TrimSpace(rRun.Result.Error) == "" && strings.TrimSpace(bRun.Result.Error) == ""
					var diffLines, diffFiles int
					var vErr error
					if passed && batch != nil && batch.reconciler != nil {
						diffLines, diffFiles, vErr = reconcileAndVerifyAdversarial(waitCtx, workDir, batch.reconciler, verifySem, defaultVC, verificationWrapper, w.verificationCommand, sc.runID, sc.extraID, depRunIDs)
						if vErr != nil {
							passed = false
							combinedRun.Result.Error = vErr.Error()
						}
					} else if !passed && batch != nil && batch.reconciler != nil {
						batch.reconciler.DiscardWorker(sc.runID)
						batch.reconciler.DiscardWorker(sc.extraID)
					}
					ch <- tournamentCandidateResult{
						idx: sc.idx, model: sc.model, taskID: sc.taskID, runID: sc.runID,
						run: combinedRun, err: firstNonEmptyErr(rErr, bErr, vErr), durationMS: dur,
						diffLines: diffLines, diffFiles: diffFiles, costUSD: candidateCostUSD(combinedRun), passed: passed,
					}
					return
				}
				run, werr := coordinator.Wait(waitCtx, sc.runID)
				dur := time.Since(sc.started).Milliseconds()
				passed := werr == nil && run.State == agentcoord.RunCompleted && strings.TrimSpace(run.Result.Error) == ""
				var diffLines, diffFiles int
				if passed && batch != nil && batch.reconciler != nil {
					if chg, cerr := batch.reconciler.ExportStagedChanges([]string{sc.runID}); cerr == nil {
						diffLines, diffFiles = countOverlayDiffMetrics(chg)
					}
				}
				ch <- tournamentCandidateResult{
					idx: sc.idx, model: sc.model, taskID: sc.taskID, runID: sc.runID,
					run: run, err: werr, durationMS: dur,
					diffLines: diffLines, diffFiles: diffFiles, costUSD: candidateCostUSD(run), passed: passed,
				}
			}(cand)
		}

		results := make([]tournamentCandidateResult, 0, len(cands))
		for k := 0; k < len(cands); k++ {
			res := <-ch
			results = append(results, res)
			if res.run.Result.Usage != nil {
				observedUsages = append(observedUsages, res.run.Result.Usage)
			}
		}

		winner, won := selectTournamentWinner(results)
		if !won {
			last := results[len(results)-1]
			if batch != nil && batch.reconciler != nil {
				for _, r := range results {
					batch.reconciler.DiscardWorker(r.runID)
				}
			}
			if merged := mergeSpeculativeRaceUsage(last.run.Result.Usage, observedUsages); merged != nil {
				last.run.Result.Usage = merged
			}
			sendSwarmCompletionPrioritized(waitCtx, completions, swarmCompletion{
				index: idx, token: tok, run: last.run, err: last.err,
				winnerModel: last.model, winnerTask: last.taskID, raced: true,
			})
			return
		}

		if batch != nil && batch.reconciler != nil {
			for _, r := range results {
				if r.runID != winner.runID {
					batch.reconciler.DiscardWorker(r.runID)
				}
			}
		}
		if merged := mergeSpeculativeRaceUsage(winner.run.Result.Usage, observedUsages); merged != nil {
			winner.run.Result.Usage = merged
		}
		sendSwarmCompletionPrioritized(waitCtx, completions, swarmCompletion{
			index: idx, token: tok, run: winner.run, err: winner.err,
			winnerModel: winner.model, winnerTask: winner.taskID, raced: true,
		})
	}(i, token, spawned)
	return true
}

func launchAdversarialPair(
	waitCtx context.Context,
	tool *SubagentTool,
	coordinator agentcoord.Coordinator,
	runner *buckleySubagentRunner,
	batch *swarmOverlayBatch,
	ctrl *swarmController,
	workDir string,
	i int,
	attemptNum int,
	token uint64,
	w swarmWorker,
	baseParams map[string]any,
	depRunIDs []string,
	seedChanges []overlay.FileChange,
	partialChanges []overlay.FileChange,
	scratchDisabled bool,
	userInitiated bool,
	verifySem chan struct{},
	defaultVC string,
	verificationWrapper string,
	emitRecord func(int),
	completions chan<- swarmCompletion,
) bool {
	redTaskID := fmt.Sprintf("swarm-%s-red", uuid.NewString())
	blueTaskID := fmt.Sprintf("swarm-%s-blue", uuid.NewString())
	redTask, blueTask := buildAdversarialTaskPrompts(w)
	redParams := copySwarmParams(baseParams)
	blueParams := copySwarmParams(baseParams)
	redParams["task_id"], blueParams["task_id"] = redTaskID, blueTaskID
	redParams["initial_task"], blueParams["initial_task"] = redTask, blueTask

	if runner != nil {
		var deadline time.Time
		if dl, ok := waitCtx.Deadline(); ok {
			deadline = dl
		}
		redEnv := buildWorkerEnvExtras(ctrl, w, scratchDisabled, deadline)
		blueEnv := buildWorkerEnvExtras(ctrl, w, scratchDisabled, deadline)
		redEnv["BUCKLEY_ADVERSARIAL_ROLE"] = "red"
		blueEnv["BUCKLEY_ADVERSARIAL_ROLE"] = "blue"
		runner.registerWorkerEnv(redTaskID, redEnv)
		runner.registerWorkerEnv(blueTaskID, blueEnv)
	}
	if batch != nil {
		batch.registerWorkerLaunch(redTaskID, depRunIDs, seedChanges, partialChanges)
		batch.registerWorkerLaunch(blueTaskID, depRunIDs, seedChanges, partialChanges)
	}

	redRes, redErr := tool.spawnAdmitted(waitCtx, coordinator, redParams, userInitiated, true)
	blueRes, blueErr := tool.spawnAdmitted(waitCtx, coordinator, blueParams, userInitiated, true)
	var redRun, blueRun agentcoord.Run
	if redRes != nil {
		redRun, _ = redRes.Data["run"].(agentcoord.Run)
	}
	if blueRes != nil {
		blueRun, _ = blueRes.Data["run"].(agentcoord.Run)
	}
	if redErr != nil || blueErr != nil || redRun.ID == "" || blueRun.ID == "" {
		if redRun.ID != "" && coordinator != nil {
			_, _ = coordinator.Cancel(context.Background(), redRun.ID, "adversarial sibling failed to spawn")
		}
		if blueRun.ID != "" && coordinator != nil {
			_, _ = coordinator.Cancel(context.Background(), blueRun.ID, "adversarial sibling failed to spawn")
		}
		ctrl.mu.Lock()
		if ctrl.activeAttemptToken[i] == token {
			ctrl.failed[i] = true
			ctrl.done[i] = true
			ctrl.records[i].Error = firstNonEmptyStr(errString(redErr), errString(blueErr), "adversarial pair spawn failed")
			snap := ctrl.snapshotLocked()
			ctrl.mu.Unlock()
			ctrl.writeSnapshot(snap)
			emitRecord(i)
		} else {
			ctrl.mu.Unlock()
		}
		return false
	}

	ctrl.mu.Lock()
	if ctrl.activeAttemptToken[i] != token {
		ctrl.mu.Unlock()
		if coordinator != nil {
			_, _ = coordinator.Cancel(context.Background(), redRun.ID, "superseded by operator control")
			_, _ = coordinator.Cancel(context.Background(), blueRun.ID, "superseded by operator control")
		}
		if batch != nil && batch.reconciler != nil {
			batch.reconciler.DiscardWorker(redRun.ID)
			batch.reconciler.DiscardWorker(blueRun.ID)
		}
		return false
	}
	ctrl.records[i].RunID = redRun.ID
	ctrl.records[i].Model = w.model
	ctrl.workerTaskIDs[i] = redTaskID
	ctrl.launched[i] = true
	ctrl.running++
	snap := ctrl.snapshotLocked()
	label := ctrl.workerIDOrIndex(i)
	ctrl.mu.Unlock()

	ctrl.writeSnapshot(snap)
	ctrl.emitEvent("worker.launched", label, i, redRun.ID, fmt.Sprintf("attempt %d adversarial pair", attemptNum), nil)

	go func(idx int, tok uint64) {
		rRun, rErr := coordinator.Wait(waitCtx, redRun.ID)
		bRun, bErr := coordinator.Wait(waitCtx, blueRun.ID)
		mergedUsage := mergeSpeculativeRaceUsage(rRun.Result.Usage, []*agentcoord.WorkerUsage{rRun.Result.Usage, bRun.Result.Usage})
		combinedRun := rRun
		combinedRun.Result.Usage = mergedUsage

		ok := rErr == nil && bErr == nil &&
			rRun.State == agentcoord.RunCompleted && bRun.State == agentcoord.RunCompleted &&
			strings.TrimSpace(rRun.Result.Error) == "" && strings.TrimSpace(bRun.Result.Error) == ""
		if !ok {
			if batch != nil && batch.reconciler != nil {
				batch.reconciler.DiscardWorker(redRun.ID)
				batch.reconciler.DiscardWorker(blueRun.ID)
			}
			if combinedRun.Result.Error == "" {
				combinedRun.Result.Error = firstNonEmptyStr(strings.TrimSpace(rRun.Result.Error), strings.TrimSpace(bRun.Result.Error), errString(rErr), errString(bErr))
			}
			if bRun.State != agentcoord.RunCompleted && combinedRun.State == agentcoord.RunCompleted {
				combinedRun.State = bRun.State
			}
			sendSwarmCompletionPrioritized(waitCtx, completions, swarmCompletion{
				index: idx, token: tok, run: combinedRun, err: firstNonEmptyErr(rErr, bErr),
				winnerModel: w.model, winnerTask: redTaskID, raced: true,
			})
			return
		}

		if batch != nil && batch.reconciler != nil {
			if _, _, vErr := reconcileAndVerifyAdversarial(waitCtx, workDir, batch.reconciler, verifySem, defaultVC, verificationWrapper, w.verificationCommand, redRun.ID, blueRun.ID, depRunIDs); vErr != nil {
				combinedRun.State = agentcoord.RunFailed
				combinedRun.Result.Error = vErr.Error()
				sendSwarmCompletionPrioritized(waitCtx, completions, swarmCompletion{
					index: idx, token: tok, run: combinedRun, err: vErr,
					winnerModel: w.model, winnerTask: redTaskID, raced: true,
				})
				return
			}
		}
		if bRun.Result.Summary != "" {
			if combinedRun.Result.Summary != "" {
				combinedRun.Result.Summary += "\n" + bRun.Result.Summary
			} else {
				combinedRun.Result.Summary = bRun.Result.Summary
			}
		}
		sendSwarmCompletionPrioritized(waitCtx, completions, swarmCompletion{
			index: idx, token: tok, run: combinedRun, err: nil,
			winnerModel: w.model, winnerTask: redTaskID, raced: true,
		})
	}(i, token)
	return true
}

func reconcileAndVerifyAdversarial(
	ctx context.Context,
	workDir string,
	reconciler *overlay.Reconciler,
	verifySem chan struct{},
	defaultVC, verificationWrapper, workerVC string,
	redRunID, blueRunID string,
	depRunIDs []string,
) (int, int, error) {
	redChanges, rErr := reconciler.ExportStagedChanges([]string{redRunID})
	if rErr != nil {
		return 0, 0, fmt.Errorf("adversarial export red changes: %w", rErr)
	}
	blueChanges, bErr := reconciler.ExportStagedChanges([]string{blueRunID})
	if bErr != nil {
		return 0, 0, fmt.Errorf("adversarial export blue changes: %w", bErr)
	}
	combinedChanges := mergeOverlayChanges(redChanges, blueChanges)
	vc := strings.TrimSpace(workerVC)
	if vc == "" || strings.EqualFold(vc, "auto") {
		vc = strings.TrimSpace(defaultVC)
	}
	if len(combinedChanges) > 0 && (vc == "" || strings.TrimSpace(workDir) == "") {
		reconciler.DiscardWorker(redRunID)
		reconciler.DiscardWorker(blueRunID)
		return 0, 0, fmt.Errorf("adversarial combined verification requires a non-empty verification command and workDir")
	}
	if vc != "" && len(combinedChanges) > 0 {
		combinedSess, err := overlay.PrepareCombinedSession(workDir, combinedChanges)
		if err != nil {
			reconciler.DiscardWorker(redRunID)
			reconciler.DiscardWorker(blueRunID)
			return 0, 0, fmt.Errorf("adversarial prepare combined session: %w", err)
		}
		verifyFn := wrapVerifyFnWithSemaphore(verifySem, buildCombinedVerifyFn(workDir, vc, verificationWrapper, 2, verifierCPUShare(cap(verifySem))))
		verr := func() error {
			defer func() { _ = combinedSess.Close() }()
			return verifyFn(ctx, combinedSess, overlay.StructuralDelta{})
		}()
		if verr != nil {
			reconciler.DiscardWorker(redRunID)
			reconciler.DiscardWorker(blueRunID)
			return 0, 0, fmt.Errorf("adversarial combined verification failed: %w", verr)
		}
	}
	reconciler.DiscardWorker(blueRunID)
	reconciler.DiscardWorker(redRunID)
	if len(combinedChanges) > 0 {
		if err := reconciler.ImportStagedChanges(redRunID, depRunIDs, combinedChanges); err != nil {
			return 0, 0, fmt.Errorf("adversarial stage combined changes: %w", err)
		}
	}
	diffLines, diffFiles := countOverlayDiffMetrics(combinedChanges)
	return diffLines, diffFiles, nil
}

func copySwarmParams(base map[string]any) map[string]any {
	out := make(map[string]any, len(base)+2)
	for k, v := range base {
		out[k] = v
	}
	return out
}

func firstNonEmptyStr(vals ...string) string {
	for _, s := range vals {
		if strings.TrimSpace(s) != "" {
			return s
		}
	}
	return ""
}

func firstNonEmptyErr(errs ...error) error {
	for _, e := range errs {
		if e != nil {
			return e
		}
	}
	return nil
}
