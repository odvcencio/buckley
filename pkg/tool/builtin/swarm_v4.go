package builtin

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"m31labs.dev/buckley/pkg/agentcoord"
	"m31labs.dev/buckley/pkg/overlay"
)

type modelHealthStats struct {
	successes    int
	failures     int
	consecFail   int
	cooldownEnd  time.Time
	avgLatencyMS float64
}

// swarmModelPool performs adaptive health-aware model selection across a
// configured model pool, applying bounded cooldowns after rate limits or
// repeated failures.
type swarmModelPool struct {
	mu     sync.Mutex
	models []string
	health map[string]*modelHealthStats
	cursor int
	nowFn  func() time.Time
}

func newSwarmModelPool(models []string) *swarmModelPool {
	if len(models) == 0 {
		return nil
	}
	health := make(map[string]*modelHealthStats, len(models))
	uniq := make([]string, 0, len(models))
	for _, raw := range models {
		m := strings.TrimSpace(raw)
		if m == "" || health[m] != nil {
			continue
		}
		health[m] = &modelHealthStats{}
		uniq = append(uniq, m)
	}
	if len(uniq) == 0 {
		return nil
	}
	return &swarmModelPool{
		models: uniq,
		health: health,
		nowFn:  time.Now,
	}
}

func (p *swarmModelPool) Select(preferred string) string {
	if p == nil || len(p.models) == 0 {
		return strings.TrimSpace(preferred)
	}
	p.mu.Lock()
	defer p.mu.Unlock()

	now := p.nowTime()
	pref := strings.TrimSpace(preferred)
	if pref != "" {
		if st, ok := p.health[pref]; ok && !now.Before(st.cooldownEnd) && st.consecFail == 0 {
			return pref
		}
	}

	bestIdx := -1
	bestScore := math.Inf(1)
	for offset := 0; offset < len(p.models); offset++ {
		idx := (p.cursor + offset) % len(p.models)
		m := p.models[idx]
		st := p.health[m]
		if now.Before(st.cooldownEnd) {
			continue
		}
		total := st.successes + st.failures
		failRate := 0.0
		if total > 0 {
			failRate = float64(st.failures) / float64(total)
		}
		score := float64(st.consecFail)*10.0 + failRate*5.0 + st.avgLatencyMS/60000.0
		if score < bestScore {
			bestScore = score
			bestIdx = idx
		}
	}
	if bestIdx >= 0 {
		p.cursor = (bestIdx + 1) % len(p.models)
		return p.models[bestIdx]
	}

	// All models are in cooldown; choose the one whose cooldown expires earliest.
	earliestIdx := 0
	earliest := p.health[p.models[0]].cooldownEnd
	for i := 1; i < len(p.models); i++ {
		if cd := p.health[p.models[i]].cooldownEnd; cd.Before(earliest) {
			earliest = cd
			earliestIdx = i
		}
	}
	p.cursor = (earliestIdx + 1) % len(p.models)
	return p.models[earliestIdx]
}

func (p *swarmModelPool) RecordSuccess(model string, dur time.Duration) {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	st, ok := p.health[strings.TrimSpace(model)]
	if !ok {
		return
	}
	st.successes++
	st.consecFail = 0
	st.cooldownEnd = time.Time{}
	ms := float64(max(dur.Milliseconds(), 1))
	if st.avgLatencyMS == 0 {
		st.avgLatencyMS = ms
	} else {
		st.avgLatencyMS = 0.7*st.avgLatencyMS + 0.3*ms
	}
}

func (p *swarmModelPool) RecordFailure(model string, rateLimited bool) {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	st, ok := p.health[strings.TrimSpace(model)]
	if !ok {
		return
	}
	st.failures++
	st.consecFail++
	now := p.nowTime()
	if rateLimited {
		st.cooldownEnd = now.Add(30 * time.Second)
	} else if st.consecFail >= 2 {
		st.cooldownEnd = now.Add(10 * time.Second)
	}
}

func (p *swarmModelPool) nowTime() time.Time {
	if p.nowFn != nil {
		return p.nowFn()
	}
	return time.Now()
}

func isSwarmRateLimitError(msg string) bool {
	lower := strings.ToLower(msg)
	return strings.Contains(lower, "429") ||
		strings.Contains(lower, "rate limit") ||
		strings.Contains(lower, "rate_limit") ||
		strings.Contains(lower, "too many requests") ||
		strings.Contains(lower, "quota")
}

func parseQualityGates(params map[string]any) ([]overlay.QualityGate, error) {
	if params == nil {
		return nil, nil
	}
	raw, present := params["quality_gates"]
	if !present || raw == nil {
		return nil, nil
	}
	if existing, ok := raw.([]overlay.QualityGate); ok {
		return slices.Clone(existing), nil
	}
	items, ok := raw.([]any)
	if !ok {
		return nil, fmt.Errorf("quality_gates must be an array of gate objects")
	}
	gates := make([]overlay.QualityGate, 0, len(items))
	for i, item := range items {
		m, ok := item.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("quality_gates[%d] must be an object", i)
		}
		cmd, _ := m["command"].(string)
		if strings.TrimSpace(cmd) == "" {
			return nil, fmt.Errorf("quality_gates[%d].command must be a non-empty string", i)
		}
		name, _ := m["name"].(string)
		name = strings.TrimSpace(name)
		if name == "" {
			name = fmt.Sprintf("gate-%d", i+1)
		}
		required := true
		if reqVal, hasReq := m["required"]; hasReq {
			b, ok := reqVal.(bool)
			if !ok {
				return nil, fmt.Errorf("quality_gates[%d].required must be a boolean", i)
			}
			required = b
		}
		timeoutSec := 0
		if toVal, hasTO := m["timeout_seconds"]; hasTO && toVal != nil {
			n, _, err := swarmIntValue(toVal, fmt.Sprintf("quality_gates[%d].timeout_seconds", i))
			if err != nil || n < 0 {
				return nil, fmt.Errorf("quality_gates[%d].timeout_seconds must be a non-negative integer", i)
			}
			timeoutSec = n
		}
		gates = append(gates, overlay.QualityGate{
			Name:           name,
			Command:        strings.TrimSpace(cmd),
			TimeoutSeconds: timeoutSec,
			Required:       required,
		})
	}
	return gates, nil
}

// loadPersistedPartialOverlays reloads serialized per-worker partial overlays
// from <controlDir>/partials/*.json so cross-process --resume restores
// interrupted edits before relaunch.
func loadPersistedPartialOverlays(controlDir string, workers []swarmWorker) map[int][]overlay.FileChange {
	if strings.TrimSpace(controlDir) == "" || len(workers) == 0 {
		return nil
	}
	dir := filepath.Join(controlDir, "partials")
	out := map[int][]overlay.FileChange{}
	for idx, w := range workers {
		label := strings.TrimSpace(w.id)
		if label == "" {
			label = fmt.Sprintf("w%d", idx)
		}
		safeLabel := sanitizePartialLabel(label)
		var changes []overlay.FileChange
		if raw, err := os.ReadFile(filepath.Join(dir, safeLabel+".json.zst")); err == nil {
			if decodeJSONZstd(raw, &changes) == nil && len(changes) > 0 {
				out[idx] = changes
			}
			continue
		}
		raw, err := os.ReadFile(filepath.Join(dir, safeLabel+".json"))
		if err != nil {
			continue
		}
		if err := json.Unmarshal(raw, &changes); err != nil || len(changes) == 0 {
			continue
		}
		out[idx] = changes
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func applySelfSpawnTools(w *swarmWorker, allowSelfSpawn bool) {
	if !allowSelfSpawn || w == nil || w.allowedTools == nil {
		return
	}
	for _, toolName := range []string{"invoke_buckley", "spawn_subagent", "spawn_worker"} {
		if !slices.Contains(w.allowedTools, toolName) {
			w.allowedTools = append(w.allowedTools, toolName)
		}
	}
}

func wrapVerifyWithQualityGates(
	base func(context.Context, *overlay.Session, overlay.StructuralDelta) error,
	gates []overlay.QualityGate,
	mu *sync.Mutex,
	out *[]overlay.QualityGateResult,
	ran *bool,
) func(context.Context, *overlay.Session, overlay.StructuralDelta) error {
	if len(gates) == 0 {
		return base
	}
	return func(vCtx context.Context, combined *overlay.Session, delta overlay.StructuralDelta) error {
		if base != nil {
			if err := base(vCtx, combined, delta); err != nil {
				return err
			}
		}
		res, gerr := overlay.EvaluateQualityGatesInSession(vCtx, combined, gates)
		if mu != nil {
			mu.Lock()
			if out != nil {
				*out = res
			}
			if ran != nil {
				*ran = true
			}
			mu.Unlock()
		}
		return gerr
	}
}

type swarmCompletion struct {
	index       int
	token       uint64
	run         agentcoord.Run
	err         error
	winnerModel string
	winnerTask  string
	raced       bool
}

type swarmRaceCandidate struct {
	model  string
	taskID string
	runID  string
	run    agentcoord.Run
	err    error
}

func launchSpeculativeRace(
	waitCtx context.Context,
	tool *SubagentTool,
	coordinator agentcoord.Coordinator,
	runner *buckleySubagentRunner,
	batch *swarmOverlayBatch,
	ctrl *swarmController,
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
	adaptivePool *swarmModelPool,
	emitRecord func(int),
	completions chan<- swarmCompletion,
) bool {
	raceCtx, raceCancel := context.WithCancel(waitCtx)
	var workerDeadline time.Time
	if dl, ok := raceCtx.Deadline(); ok {
		workerDeadline = dl
	}

	type spawnedCand struct {
		model  string
		taskID string
		runID  string
	}
	var spawned []spawnedCand
	var lastSpawnErr string

	for cIdx, rawModel := range w.raceModels {
		candModel := strings.TrimSpace(rawModel)
		if candModel == "" {
			continue
		}
		candTaskID := fmt.Sprintf("swarm-%s-r%d", uuid.NewString(), cIdx)
		candParams := make(map[string]any, len(baseParams)+2)
		for k, v := range baseParams {
			candParams[k] = v
		}
		candParams["model"] = candModel
		candParams["task_id"] = candTaskID
		if runner != nil {
			cw := w
			cw.model = candModel
			runner.registerWorkerEnv(candTaskID, buildWorkerEnvExtras(ctrl, cw, scratchDisabled, workerDeadline))
		}
		if batch != nil {
			batch.registerWorkerLaunch(candTaskID, depRunIDs, seedChanges, partialChanges)
		}
		res, err := tool.spawnAdmitted(raceCtx, coordinator, candParams, userInitiated, true)
		if err != nil {
			lastSpawnErr = err.Error()
			continue
		}
		var run agentcoord.Run
		if res != nil {
			run, _ = res.Data["run"].(agentcoord.Run)
		}
		if res == nil || !res.Success || run.ID == "" {
			if res != nil && res.Error != "" {
				lastSpawnErr = res.Error
			} else if lastSpawnErr == "" {
				lastSpawnErr = "speculative candidate spawn failed"
			}
			continue
		}
		spawned = append(spawned, spawnedCand{model: candModel, taskID: candTaskID, runID: run.ID})
	}

	if len(spawned) == 0 {
		raceCancel()
		if lastSpawnErr == "" {
			lastSpawnErr = "all speculative race candidates failed to spawn"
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
		raceCancel()
		for _, sc := range spawned {
			if coordinator != nil {
				_, _ = coordinator.Cancel(context.Background(), sc.runID, "superseded by operator control")
			}
			if batch != nil && batch.reconciler != nil {
				batch.reconciler.DiscardWorker(sc.runID)
			}
		}
		return false
	}
	ctrl.records[i].RunID = spawned[0].runID
	ctrl.records[i].Model = spawned[0].model
	ctrl.workerTaskIDs[i] = spawned[0].taskID
	ctrl.launched[i] = true
	midSpawnQueued := append([]string(nil), ctrl.queuedUpdates[i]...)
	ctrl.queuedUpdates[i] = nil
	ctrl.running++
	snap := ctrl.snapshotLocked()
	label := ctrl.workerIDOrIndex(i)
	ctrl.mu.Unlock()

	ctrl.writeSnapshot(snap)
	ctrl.emitEvent("worker.launched", label, i, spawned[0].runID, fmt.Sprintf("attempt %d race=%v", attemptNum, w.raceModels), nil)
	for _, queuedMsg := range midSpawnQueued {
		if coordinator != nil {
			for _, sc := range spawned {
				_, _ = coordinator.Steer(raceCtx, sc.runID, queuedMsg)
			}
		}
	}

	go func(idx int, tok uint64, cands []spawnedCand) {
		defer raceCancel()
		ch := make(chan swarmRaceCandidate, len(cands))
		for _, cand := range cands {
			go func(sc spawnedCand) {
				run, werr := coordinator.Wait(raceCtx, sc.runID)
				ch <- swarmRaceCandidate{
					model:  sc.model,
					taskID: sc.taskID,
					runID:  sc.runID,
					run:    run,
					err:    werr,
				}
			}(cand)
		}
		var (
			winner         *swarmRaceCandidate
			lastFail       swarmRaceCandidate
			seenCandidates = make(map[string]bool, len(cands))
			observedUsages []*agentcoord.WorkerUsage
		)
		for completed := 0; completed < len(cands); completed++ {
			res := <-ch
			seenCandidates[res.runID] = true
			if res.run.Result.Usage != nil {
				observedUsages = append(observedUsages, res.run.Result.Usage)
			}
			ok := res.run.State == agentcoord.RunCompleted && res.err == nil && strings.TrimSpace(res.run.Result.Error) == ""
			if ok {
				if adaptivePool != nil {
					adaptivePool.RecordSuccess(res.model, 0)
				}
				winner = &res
				for _, other := range cands {
					if other.runID != res.runID {
						if coordinator != nil {
							_, _ = coordinator.Cancel(context.Background(), other.runID, "lost speculative race")
						}
						if batch != nil && batch.reconciler != nil {
							batch.reconciler.DiscardWorker(other.runID)
						}
					}
				}
				break
			}
			if adaptivePool != nil {
				errText := res.run.Result.Error
				if errText == "" && res.err != nil {
					errText = res.err.Error()
				}
				adaptivePool.RecordFailure(res.model, isSwarmRateLimitError(errText))
			}
			if batch != nil && batch.reconciler != nil {
				batch.reconciler.DiscardWorker(res.runID)
			}
			lastFail = res
		}
		if winner != nil && len(seenCandidates) < len(cands) {
			drainTimer := time.NewTimer(2 * time.Second)
			defer drainTimer.Stop()
			remaining := len(cands) - len(seenCandidates)
			for remaining > 0 {
				select {
				case loser := <-ch:
					if !seenCandidates[loser.runID] {
						seenCandidates[loser.runID] = true
						remaining--
						if loser.run.Result.Usage != nil {
							observedUsages = append(observedUsages, loser.run.Result.Usage)
						}
					}
				case <-drainTimer.C:
					remaining = 0
				}
			}
		}
		if winner != nil {
			if merged := mergeSpeculativeRaceUsage(winner.run.Result.Usage, observedUsages); merged != nil {
				winner.run.Result.Usage = merged
			}
			sendSwarmCompletionPrioritized(waitCtx, completions, swarmCompletion{
				index:       idx,
				token:       tok,
				run:         winner.run,
				err:         winner.err,
				winnerModel: winner.model,
				winnerTask:  winner.taskID,
				raced:       true,
			})
			return
		}
		if merged := mergeSpeculativeRaceUsage(lastFail.run.Result.Usage, observedUsages); merged != nil {
			lastFail.run.Result.Usage = merged
		}
		sendSwarmCompletionPrioritized(waitCtx, completions, swarmCompletion{
			index:       idx,
			token:       tok,
			run:         lastFail.run,
			err:         lastFail.err,
			winnerModel: lastFail.model,
			winnerTask:  lastFail.taskID,
			raced:       true,
		})
	}(i, token, spawned)
	return true
}

func mergeSpeculativeRaceUsage(primary *agentcoord.WorkerUsage, all []*agentcoord.WorkerUsage) *agentcoord.WorkerUsage {
	if len(all) == 0 {
		return primary
	}
	summed := agentcoord.SumWorkerUsage(all)
	if summed.Missing && primary != nil && !primary.Missing {
		summed.Missing = false
	}
	return &summed
}

func sendSwarmCompletionPrioritized(ctx context.Context, completions chan<- swarmCompletion, comp swarmCompletion) {
	select {
	case completions <- comp:
	default:
		select {
		case completions <- comp:
		case <-ctx.Done():
		}
	}
}
