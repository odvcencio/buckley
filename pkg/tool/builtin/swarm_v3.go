package builtin

import (
	"bytes"
	"context"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	pkgeusocia "m31labs.dev/buckley/pkg/eusocia"
	"m31labs.dev/buckley/pkg/overlay"
	"m31labs.dev/buckley/pkg/scratch"
	"m31labs.dev/buckley/pkg/subagent"
)

func mergeSwarmWorkerDefaults(params map[string]any, rawWorkers []any) ([]any, error) {
	if params == nil {
		return rawWorkers, nil
	}
	v, present := params["worker_defaults"]
	if !present || v == nil {
		return rawWorkers, nil
	}
	defaultsMap, ok := v.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("worker_defaults must be an object")
	}
	for k := range defaultsMap {
		if !swarmWorkerFields[k] {
			return nil, fmt.Errorf("worker_defaults contains unknown field %q", k)
		}
	}
	out := make([]any, len(rawWorkers))
	for i, raw := range rawWorkers {
		m, ok := raw.(map[string]any)
		if !ok {
			out[i] = raw
			continue
		}
		cloned := make(map[string]any, len(m)+len(defaultsMap))
		for k, dv := range defaultsMap {
			cloned[k] = dv
		}
		for k, wv := range m {
			cloned[k] = wv
		}
		out[i] = cloned
	}
	return out, nil
}

func parseSwarmModelPool(params map[string]any) ([]string, error) {
	if params == nil {
		return nil, nil
	}
	v, present := params["model_pool"]
	if !present || v == nil {
		return nil, nil
	}
	pool, err := swarmStringSlice(v, "model_pool")
	if err != nil {
		return nil, err
	}
	var out []string
	for _, m := range pool {
		trimmed := strings.TrimSpace(m)
		if trimmed == "" {
			return nil, fmt.Errorf("model_pool must not contain empty model strings")
		}
		out = append(out, trimmed)
	}
	return out, nil
}

func applySwarmRolePreset(w *swarmWorker) {
	if w == nil {
		return
	}
	target := strings.TrimSpace(w.profile)
	if target == "" {
		target = strings.TrimSpace(w.role)
	}
	prof, ok := pkgeusocia.ResolveWorkerProfile(target)
	if ok && w.profile == "" && w.role != "" {
		w.profile = prof.Name
	}

	if w.allowedTools == nil {
		if (w.role == "" || w.role == "implementer") && (w.profile == "" || w.profile == "implementer") && allResourcesAreDecls(w.resources) {
			w.allowedTools = entityEditorAllowedTools(w.resources)
		} else if ok && prof.Name == "entity_editor" {
			w.allowedTools = entityEditorAllowedTools(w.resources)
		} else if ok && len(prof.AllowedTools) > 0 {
			w.allowedTools = slices.Clone(prof.AllowedTools)
		}
	}

	if !ok {
		return
	}
	if prof.DefaultGate && w.gate == nil {
		tr := true
		w.gate = &tr
	}
	if w.profile != "" && w.contextFoldToolCalls == nil && prof.DefaultContextFoldToolCalls > 0 {
		cf := prof.DefaultContextFoldToolCalls
		w.contextFoldToolCalls = &cf
	}
	if w.profile != "" && w.onScopeFault == "" && prof.DefaultOnScopeFault != "" {
		w.onScopeFault = prof.DefaultOnScopeFault
	}
	// Profile effort is only a fallback: an explicit worker-level effort
	// (w.effort, populated from the worker field or the swarm-level
	// defaults.effort in parseSwarmWorker) always wins.
	if w.effort == "" && !w.effortExplicit && prof.DefaultEffort != "" {
		w.effort = prof.DefaultEffort
	}
	if w.autoContext == nil && prof.DefaultAutoContext {
		ac := true
		w.autoContext = &ac
	}
}

func buildSwarmDryRunPreview(
	workDir string,
	workers []swarmWorker,
	depIndices [][]int,
	concurrency int,
	verifyConcurrency int,
	overlayEnabled bool,
	scratchEnabled bool,
	autoContextDefault bool,
	promoteByInitiative bool,
	executionMode string,
	customCommand string,
) map[string]any {
	n := len(workers)
	waveOf := make([]int, n)
	maxWave := 0
	var resolveWave func(int) int
	resolveWave = func(idx int) int {
		if waveOf[idx] > 0 {
			return waveOf[idx]
		}
		wNum := 1
		if idx < len(depIndices) {
			for _, dep := range depIndices[idx] {
				if dw := resolveWave(dep) + 1; dw > wNum {
					wNum = dw
				}
			}
		}
		waveOf[idx] = wNum
		if wNum > maxWave {
			maxWave = wNum
		}
		return wNum
	}
	for i := range workers {
		resolveWave(i)
	}

	waves := make([][]string, maxWave)
	initiatives := map[string][]string{}
	workerPreviews := make([]map[string]any, 0, n)
	var warnings []string
	for i, w := range workers {
		label := w.id
		if label == "" {
			label = fmt.Sprintf("#%d", w.index)
		}
		wIdx := waveOf[i] - 1
		if wIdx >= 0 && wIdx < len(waves) {
			waves[wIdx] = append(waves[wIdx], label)
		}
		if w.initiative != "" {
			initiatives[w.initiative] = append(initiatives[w.initiative], label)
		}
		resolvedVC := w.verificationCommand
		if resolvedVC == "auto" && strings.TrimSpace(workDir) != "" {
			if suggested := overlay.SuggestVerificationCommand(workDir, w.resources, nil); suggested != "" {
				resolvedVC = suggested
			}
		}
		pkgs, verifies := workerBuildPackageConflicts(w, false)
		workerExecMode := executionModeProcess
		reqPreview := subagent.Request{
			AllowedTools:        w.allowedTools,
			VerificationCommand: resolvedVC,
			WorkspaceClaims:     w.resources,
		}
		if shouldRunInProcess(executionMode, reqPreview, customCommand) {
			workerExecMode = executionModeInProc
		}
		writeScope := string(pkgeusocia.ProfileWriteCode)
		if prof, ok := resolvedWorkerProfile(w); ok {
			writeScope = string(prof.WriteScope)
		}
		claimedLOC, claimedFiles := measureClaimedResources(workDir, w.resources)
		if warn := claimedLOCWarning(label, writeScope, claimedLOC, claimedFiles); warn != "" {
			warnings = append(warnings, warn)
		}
		workerPreviews = append(workerPreviews, map[string]any{
			"index":                w.index,
			"id":                   label,
			"model":                w.model,
			"profile":              w.profile,
			"role":                 w.role,
			"write_scope":          writeScope,
			"execution_mode":       workerExecMode,
			"allowed_tools":        w.allowedTools,
			"initiative":           w.initiative,
			"wave":                 waveOf[i],
			"depends_on":           w.dependsOn,
			"resources":            w.resources,
			"claimed_loc":          claimedLOC,
			"claimed_files":        claimedFiles,
			"verification_command": resolvedVC,
			"go_packages":          pkgs,
			"verifies":             verifies,
		})
	}
	initNames := make([]string, 0, len(initiatives))
	for k := range initiatives {
		initNames = append(initNames, k)
	}
	sort.Strings(initNames)
	sortedInitiatives := make(map[string][]string, len(initiatives))
	for _, k := range initNames {
		sortedInitiatives[k] = initiatives[k]
	}

	preview := map[string]any{
		"dry_run":                true,
		"execution_mode":         executionMode,
		"worker_count":           n,
		"max_concurrency":        concurrency,
		"max_verify_concurrency": verifyConcurrency,
		"overlay_enabled":        overlayEnabled,
		"scratch_enabled":        scratchEnabled,
		"auto_context":           autoContextDefault,
		"promote_by_initiative":  promoteByInitiative,
		"waves":                  waves,
		"initiatives":            sortedInitiatives,
		"workers":                workerPreviews,
	}
	if len(warnings) > 0 {
		preview["warnings"] = warnings
	}
	return preview
}

const (
	maxMeasuredClaimFiles      = 256
	maxMeasuredClaimFileBytes  = 4 << 20
	writableClaimLOCWarnCutoff = 1800
)

func claimedLOCWarning(workerLabel, writeScope string, claimedLOC, claimedFiles int) string {
	if writeScope == string(pkgeusocia.ProfileWriteNone) || claimedLOC <= writableClaimLOCWarnCutoff {
		return ""
	}
	return fmt.Sprintf("worker %q claims %d LOC across %d files (>%d LOC target for cheap models; consider slicing)", workerLabel, claimedLOC, claimedFiles, writableClaimLOCWarnCutoff)
}

func measureClaimedResources(workDir string, resources []string) (int, int) {
	if len(resources) == 0 || strings.TrimSpace(workDir) == "" {
		return 0, 0
	}
	absBase, err := filepath.Abs(strings.TrimSpace(workDir))
	if err != nil {
		return 0, 0
	}
	seen := make(map[string]struct{})
	var claimedLOC, claimedFiles int

	addFile := func(path string) {
		if claimedFiles >= maxMeasuredClaimFiles {
			return
		}
		if _, dup := seen[path]; dup {
			return
		}
		info, err := os.Stat(path)
		if err != nil || !info.Mode().IsRegular() || info.Size() > maxMeasuredClaimFileBytes {
			return
		}
		data, err := os.ReadFile(path)
		if err != nil || bytes.IndexByte(data, 0) >= 0 {
			return
		}
		seen[path] = struct{}{}
		claimedFiles++
		if len(data) == 0 {
			return
		}
		lines := bytes.Count(data, []byte{'\n'})
		if data[len(data)-1] != '\n' {
			lines++
		}
		claimedLOC += lines
	}

	addTarget := func(target string) {
		if claimedFiles >= maxMeasuredClaimFiles {
			return
		}
		info, err := os.Lstat(target)
		if err != nil {
			return
		}
		if info.Mode()&os.ModeSymlink != 0 {
			resolved, err := resolvePath(absBase, target)
			if err != nil {
				return
			}
			target = resolved
			info, err = os.Stat(target)
			if err != nil {
				return
			}
		}
		if info.IsDir() {
			_ = filepath.WalkDir(target, func(p string, d fs.DirEntry, werr error) error {
				if werr != nil {
					return nil
				}
				if d.IsDir() {
					name := d.Name()
					if name == ".git" || name == "vendor" || name == "node_modules" {
						return filepath.SkipDir
					}
					return nil
				}
				if !d.Type().IsRegular() {
					return nil
				}
				addFile(p)
				if claimedFiles >= maxMeasuredClaimFiles {
					return filepath.SkipAll
				}
				return nil
			})
			return
		}
		addFile(target)
	}

	for _, raw := range resources {
		if claimedFiles >= maxMeasuredClaimFiles {
			break
		}
		res := strings.TrimSpace(raw)
		if idx := strings.Index(res, "::decl:"); idx >= 0 {
			res = strings.TrimSpace(res[:idx])
		}
		if res == "" {
			continue
		}
		if res == "..." {
			res = "."
		} else if strings.HasSuffix(res, "/...") {
			res = strings.TrimSuffix(res, "/...")
			if res == "" {
				res = "."
			}
		}
		if strings.ContainsAny(res, "*?[") {
			if filepath.IsAbs(res) {
				continue
			}
			matches, gerr := filepath.Glob(filepath.Join(absBase, filepath.FromSlash(res)))
			if gerr != nil {
				continue
			}
			sort.Strings(matches)
			for _, m := range matches {
				resolved, rerr := resolvePath(absBase, m)
				if rerr != nil {
					continue
				}
				addTarget(resolved)
			}
			continue
		}
		resolved, rerr := resolvePath(absBase, filepath.FromSlash(res))
		if rerr != nil {
			continue
		}
		addTarget(resolved)
	}
	return claimedLOC, claimedFiles
}

func buildWorkerEnvExtras(
	ctrl *swarmController,
	w swarmWorker,
	scratchDisabled bool,
	deadline time.Time,
) map[string]string {
	env := make(map[string]string, 6)
	workerID := w.id
	if workerID == "" {
		workerID = fmt.Sprintf("#%d", w.index)
	}
	env["BUCKLEY_WORKER_ID"] = workerID
	if ctrl != nil {
		if ctrl.swarmID != "" {
			env["BUCKLEY_SWARM_ID"] = ctrl.swarmID
		}
		if ctrl.socketPath != "" {
			env["BUCKLEY_SWARM_CONTROL_SOCKET"] = ctrl.socketPath
		}
		if !scratchDisabled {
			if dbPath := ctrl.scratchDBPath(); dbPath != "" {
				env["BUCKLEY_SCRATCH_DIR"] = dbPath
			}
			if ns := ctrl.scratchNamespace(); ns != "" {
				env["BUCKLEY_SCRATCH_NAMESPACE"] = ns
			}
		}
		if grpcAddr := ctrl.scratchGRPCAddress(); grpcAddr != "" && !scratchDisabled {
			env["BUCKLEY_SCRATCH_GRPC_ADDR"] = grpcAddr
		}
	}
	if scratchDisabled {
		env["BUCKLEY_SCRATCH_DISABLED"] = "1"
	}
	if w.profile != "" {
		env["BUCKLEY_WORKER_PROFILE"] = w.profile
	}
	if w.role != "" {
		env["BUCKLEY_WORKER_ROLE"] = w.role
	}
	if w.contextFoldToolCalls != nil {
		env["BUCKLEY_CONTEXT_FOLD_TOOL_CALLS"] = fmt.Sprintf("%d", *w.contextFoldToolCalls)
	}
	if w.turnWindow > 0 {
		env["BUCKLEY_TURN_WINDOW"] = fmt.Sprintf("%d", w.turnWindow)
	}
	if w.onScopeFault != "" {
		env["BUCKLEY_ON_SCOPE_FAULT"] = w.onScopeFault
	}
	if w.verifyMode != "" {
		env["BUCKLEY_VERIFY_MODE"] = w.verifyMode
	}
	fallbackModel := strings.TrimSpace(w.fallbackModel)
	if fallbackModel == "" && ctrl != nil {
		fallbackModel = strings.TrimSpace(ctrl.defaultFallbackModel)
	}
	if fallbackModel == "" {
		fallbackModel = strings.TrimSpace(os.Getenv("BUCKLEY_FALLBACK_MODEL"))
	}
	if fallbackModel != "" {
		env["BUCKLEY_FALLBACK_MODEL"] = fallbackModel
	}

	var childEnv subagent.DelegationEnvelope
	if parentEnv, ok, err := subagent.EnvelopeFromEnv(); err == nil && ok {
		if next, aerr := parentEnv.Attenuate(w.maxModelRequests, w.maxCostUSD, deadline, w.resources); aerr == nil {
			childEnv = next
		} else {
			childEnv = parentEnv
			childEnv.Depth++
		}
	} else {
		var deadlineUnix int64
		if !deadline.IsZero() {
			deadlineUnix = deadline.Unix()
		}
		childEnv = subagent.DelegationEnvelope{
			Depth:             1,
			MaxDepth:          MaxDelegationDepth,
			RemainingRequests: w.maxModelRequests,
			RemainingCostUSD:  w.maxCostUSD,
			DeadlineUnix:      deadlineUnix,
			AllowedRoots:      append([]string(nil), w.resources...),
		}
	}
	if ctrl != nil {
		if ctrl.swarmID != "" {
			childEnv.ParentSwarmID = ctrl.swarmID
		}
		if ctrl.socketPath != "" {
			childEnv.ParentSocket = ctrl.socketPath
		}
		if ctrl.controlDir != "" && !scratchDisabled {
			childEnv.ScratchDir = ctrl.controlDir + "/scratch.csdb"
		}
	}
	childEnv.WorkerID = workerID
	childEnv.ScratchDisabled = scratchDisabled
	if encoded, err := subagent.EncodeEnvelope(childEnv); err == nil && encoded != "" {
		env[subagent.ChildEnvelopeEnv] = encoded
	}
	return env
}

func withVerifySemaphore(ctx context.Context, sem chan struct{}, fn func() error) error {
	if sem == nil {
		return fn()
	}
	select {
	case sem <- struct{}{}:
		defer func() { <-sem }()
		return fn()
	case <-ctx.Done():
		return ctx.Err()
	}
}

func wrapVerifyFnWithSemaphore(sem chan struct{}, verifyFn func(context.Context, *overlay.Session, overlay.StructuralDelta) error) func(context.Context, *overlay.Session, overlay.StructuralDelta) error {
	if sem == nil || verifyFn == nil {
		return verifyFn
	}
	return func(ctx context.Context, combined *overlay.Session, delta overlay.StructuralDelta) error {
		return withVerifySemaphore(ctx, sem, func() error {
			return verifyFn(ctx, combined, delta)
		})
	}
}

func mergeOverlayReceipts(dst *overlay.OverlayReceipt, src overlay.OverlayReceipt) *overlay.OverlayReceipt {
	if src.Backend == "" && len(src.PromotedFiles) == 0 && len(src.MergedFiles) == 0 && len(src.ConflictFiles) == 0 && src.Patch == "" {
		return dst
	}
	if dst == nil {
		cp := src
		return &cp
	}
	if dst.Backend == "" {
		dst.Backend = src.Backend
	}
	for _, f := range src.PromotedFiles {
		if !containsString(dst.PromotedFiles, f) {
			dst.PromotedFiles = append(dst.PromotedFiles, f)
		}
	}
	for _, f := range src.MergedFiles {
		if !containsString(dst.MergedFiles, f) {
			dst.MergedFiles = append(dst.MergedFiles, f)
		}
	}
	for _, f := range src.ConflictFiles {
		if !containsString(dst.ConflictFiles, f) {
			dst.ConflictFiles = append(dst.ConflictFiles, f)
		}
	}
	for _, f := range src.SuggestedTests {
		if !containsString(dst.SuggestedTests, f) {
			dst.SuggestedTests = append(dst.SuggestedTests, f)
		}
	}
	if len(src.Patch) > 0 {
		if dst.Patch != "" {
			dst.Patch += "\n"
		}
		dst.Patch += src.Patch
	}
	if src.SignatureChanged {
		dst.SignatureChanged = true
	}
	return dst
}

func containsString(list []string, target string) bool {
	for _, item := range list {
		if item == target {
			return true
		}
	}
	return false
}

func (t *SubagentTool) executeSwarmControlActionV3(ctx context.Context, action string, params map[string]any) (*Result, error) {
	t.mu.Lock()
	workDir := t.workDir
	t.mu.Unlock()

	swarmID := delegateStringParam(params, "swarm_id")
	var cli *SwarmControlClient
	var err error
	if controlDir := delegateStringParam(params, "control_dir"); controlDir != "" {
		cli, err = NewSwarmControlClient(controlDir)
	} else {
		cli, _, err = NewSwarmControlClientForSwarm(workDir, swarmID)
	}
	if err != nil {
		return &Result{Success: false, Error: err.Error()}, nil
	}

	switch action {
	case "swarm_diff":
		res, err := cli.Diff(ctx, delegateStringParam(params, "target"))
		if err != nil {
			return &Result{Success: false, Error: err.Error()}, nil
		}
		return &Result{Success: true, Data: map[string]any{"diff": res}}, nil
	case "swarm_scratch_put":
		entry := scratch.Entry{
			ID:       delegateStringParam(params, "id"),
			SwarmID:  swarmID,
			WorkerID: delegateStringParam(params, "worker_id"),
			Kind:     delegateStringParam(params, "kind"),
			Symbol:   delegateStringParam(params, "symbol"),
			File:     delegateStringParam(params, "file"),
			Text:     delegateStringParam(params, "text"),
		}
		if rawMeta, ok := params["metadata"].(map[string]any); ok && len(rawMeta) > 0 {
			entry.Metadata = make(map[string]string, len(rawMeta))
			for k, v := range rawMeta {
				entry.Metadata[k] = fmt.Sprint(v)
			}
		}
		res, err := cli.ScratchPut(ctx, entry)
		if err != nil {
			return &Result{Success: false, Error: err.Error()}, nil
		}
		return &Result{Success: true, Data: map[string]any{"entry": res.Entry, "backend": res.Backend}}, nil
	case "swarm_scratch_query":
		q := scratch.QueryOptions{
			Query:       delegateStringParam(params, "query"),
			SwarmID:     swarmID,
			WorkerID:    delegateStringParam(params, "worker_id"),
			Kind:        delegateStringParam(params, "kind"),
			Symbol:      delegateStringParam(params, "symbol"),
			File:        delegateStringParam(params, "file"),
			Limit:       parseInt(params["limit"], 0),
			LexicalOnly: parseBoolParam(params["lexical_only"], false),
		}
		res, err := cli.ScratchQuery(ctx, q)
		if err != nil {
			return &Result{Success: false, Error: err.Error()}, nil
		}
		return &Result{Success: true, Data: map[string]any{"hits": res.Hits, "count": res.Count, "backend": res.Backend}}, nil
	case "swarm_grant_scope":
		resources := delegateStringSliceParam(params, "resources")
		res, err := cli.GrantScope(ctx, SwarmGrantScopeRequest{
			Target:    delegateStringParam(params, "target"),
			Resources: resources,
			Message:   delegateStringParam(params, "message"),
		})
		if err != nil {
			return &Result{Success: false, Error: err.Error()}, nil
		}
		return &Result{Success: true, Data: map[string]any{"control": res}}, nil
	case "swarm_wait_until":
		events := delegateStringSliceParam(params, "events")
		res, err := cli.WaitUntil(ctx, events)
		if err != nil {
			return &Result{Success: false, Error: err.Error()}, nil
		}
		return &Result{Success: true, Data: map[string]any{"wait": res}}, nil
	default:
		return &Result{Success: false, Error: fmt.Sprintf("unknown swarm v3 action: %s", action)}, nil
	}
}

func maybePromoteReadyWorker(
	ctx context.Context,
	workDir string,
	ctrl *swarmController,
	batch *swarmOverlayBatch,
	verifySem chan struct{},
	economy bool,
	defaultVC string,
	verificationWrapper string,
	idx int,
	batchOverlay *overlay.OverlayReceipt,
) *overlay.OverlayReceipt {
	if ctrl == nil || batch == nil || batch.reconciler == nil {
		return batchOverlay
	}
	ctrl.mu.Lock()
	if idx < 0 || idx >= len(ctrl.workers) || idx >= len(ctrl.records) || idx >= len(ctrl.done) || idx >= len(ctrl.succeeded) {
		ctrl.mu.Unlock()
		return batchOverlay
	}
	w := ctrl.workers[idx]
	if !workerIsWritable(w, economy) || ctrl.recalled[idx] || !ctrl.done[idx] || !ctrl.succeeded[idx] || ctrl.records[idx].Promoted {
		ctrl.mu.Unlock()
		return batchOverlay
	}
	runID := ctrl.records[idx].RunID
	if runID == "" {
		ctrl.mu.Unlock()
		return batchOverlay
	}
	if idx < len(ctrl.depIndices) {
		for _, dep := range ctrl.depIndices[idx] {
			if dep < 0 || dep >= len(ctrl.done) || !ctrl.done[dep] || !ctrl.succeeded[dep] {
				ctrl.mu.Unlock()
				return batchOverlay
			}
		}
	}
	myPaths := make(map[string]bool, len(w.resources))
	for _, r := range w.resources {
		rel := strings.TrimSpace(r)
		if cut := strings.Index(rel, "::decl:"); cut >= 0 {
			rel = rel[:cut]
		}
		if rel != "" {
			myPaths[filepath.ToSlash(rel)] = true
		}
	}
	for otherIdx, other := range ctrl.workers {
		if otherIdx == idx || ctrl.recalled[otherIdx] || ctrl.done[otherIdx] || !workerIsWritable(other, economy) {
			continue
		}
		for _, r := range other.resources {
			rel := strings.TrimSpace(r)
			if cut := strings.Index(rel, "::decl:"); cut >= 0 {
				rel = rel[:cut]
			}
			if myPaths[filepath.ToSlash(rel)] {
				ctrl.mu.Unlock()
				return batchOverlay
			}
		}
	}
	label := w.id
	if label == "" {
		label = fmt.Sprintf("worker-%d", idx)
	}
	verifyCmd := strings.TrimSpace(w.verificationCommand)
	if verifyCmd == "" {
		verifyCmd = batch.resolvedCombinedVerifyCommand(defaultVC)
	}
	ctrl.mu.Unlock()

	verifyFn := wrapVerifyFnWithSemaphore(verifySem, buildCombinedVerifyFn(workDir, verifyCmd, verificationWrapper, 1, batch.verifyChildGOMAXPROCS))
	receiptVal, err := batch.reconciler.CommitSelected(ctx, map[string]bool{runID: true}, verifyFn)
	batchOverlay = mergeOverlayReceipts(batchOverlay, receiptVal)
	if err != nil {
		ctrl.emitEvent("worker.promote_failed", label, idx, runID, err.Error(), nil)
		return batchOverlay
	}
	batch.reconciler.DiscardWorker(runID)
	ctrl.mu.Lock()
	ctrl.records[idx].Promoted = true
	snap := ctrl.snapshotLocked()
	ctrl.mu.Unlock()
	ctrl.emitEvent("worker.promoted", label, idx, runID, fmt.Sprintf("promoted %d files", len(receiptVal.PromotedFiles)), map[string]any{"files": receiptVal.PromotedFiles})
	ctrl.writeSnapshot(snap)
	return batchOverlay
}

func maybePromoteReadyInitiative(
	ctx context.Context,
	workDir string,
	ctrl *swarmController,
	batch *swarmOverlayBatch,
	verifySem chan struct{},
	economy bool,
	defaultVC string,
	verificationWrapper string,
	initiative string,
	batchOverlay *overlay.OverlayReceipt,
) *overlay.OverlayReceipt {
	if ctrl == nil || batch == nil || batch.reconciler == nil || strings.TrimSpace(initiative) == "" {
		return batchOverlay
	}
	ctrl.mu.Lock()
	var indices []int
	allowed := make(map[string]bool)
	for idx, w := range ctrl.workers {
		if w.initiative != initiative || ctrl.recalled[idx] {
			continue
		}
		if !ctrl.done[idx] || !ctrl.succeeded[idx] || ctrl.records[idx].Promoted {
			ctrl.mu.Unlock()
			return batchOverlay
		}
		indices = append(indices, idx)
		if workerIsWritable(w, economy) && ctrl.records[idx].RunID != "" {
			allowed[ctrl.records[idx].RunID] = true
		}
	}
	ctrl.mu.Unlock()

	if len(allowed) > 0 {
		verifyCmd := batch.resolvedCombinedVerifyCommand(defaultVC)
		verifyFn := wrapVerifyFnWithSemaphore(verifySem, buildCombinedVerifyFn(workDir, verifyCmd, verificationWrapper, len(allowed), batch.verifyChildGOMAXPROCS))
		receiptVal, err := batch.reconciler.CommitSelected(ctx, allowed, verifyFn)
		batchOverlay = mergeOverlayReceipts(batchOverlay, receiptVal)
		if err != nil {
			ctrl.emitEvent("initiative.promote_failed", initiative, -1, "", err.Error(), map[string]any{"workers": len(indices)})
			return batchOverlay
		}
		for runID := range allowed {
			batch.reconciler.DiscardWorker(runID)
		}
		ctrl.emitEvent("initiative.promoted", initiative, -1, "", fmt.Sprintf("promoted %d files", len(receiptVal.PromotedFiles)), map[string]any{"files": receiptVal.PromotedFiles})
	}
	ctrl.mu.Lock()
	for _, idx := range indices {
		ctrl.records[idx].Promoted = true
	}
	snap := ctrl.snapshotLocked()
	ctrl.mu.Unlock()
	ctrl.writeSnapshot(snap)
	return batchOverlay
}

func mapsCloneOrNil(m map[string]string) map[string]string {
	if len(m) == 0 {
		return nil
	}
	return maps.Clone(m)
}

func mergeOverlayChanges(base, extra []overlay.FileChange) []overlay.FileChange {
	if len(base) == 0 && len(extra) == 0 {
		return nil
	}
	merged := cloneOverlayChanges(base)
	indexByPath := make(map[string]int, len(merged))
	for i, ch := range merged {
		indexByPath[ch.RelPath] = i
	}
	for _, ch := range cloneOverlayChanges(extra) {
		if idx, exists := indexByPath[ch.RelPath]; exists {
			prev := merged[idx]
			ch.Base = prev.Base
			ch.BaseExists = prev.BaseExists
			ch.BaseMode = prev.BaseMode
			merged[idx] = ch
			continue
		}
		indexByPath[ch.RelPath] = len(merged)
		merged = append(merged, ch)
	}
	out := make([]overlay.FileChange, 0, len(merged))
	for _, ch := range merged {
		if !ch.BaseExists && ch.Deleted {
			continue
		}
		if ch.BaseExists && !ch.Deleted && bytes.Equal(ch.Base, ch.After) && (ch.AfterMode == 0 || ch.BaseMode.Perm() == ch.AfterMode.Perm()) {
			continue
		}
		out = append(out, ch)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func overlayChangePaths(changes []overlay.FileChange) []string {
	if len(changes) == 0 {
		return nil
	}
	paths := make([]string, 0, len(changes))
	for _, ch := range changes {
		if strings.TrimSpace(ch.RelPath) != "" {
			paths = append(paths, ch.RelPath)
		}
	}
	if len(paths) == 0 {
		return nil
	}
	return paths
}

const maxResumedPartialPreviewBytes = 4096

func countLines(b []byte) int {
	if len(b) == 0 {
		return 0
	}
	n := bytes.Count(b, []byte{'\n'})
	if b[len(b)-1] != '\n' {
		n++
	}
	return n
}

func describePartialChange(ch overlay.FileChange) string {
	switch {
	case len(ch.Base) == 0 && len(ch.After) > 0:
		return fmt.Sprintf("created, +%d lines, %d bytes", countLines(ch.After), len(ch.After))
	case len(ch.Base) > 0 && len(ch.After) == 0 && ch.Deleted:
		return fmt.Sprintf("deleted, -%d lines", countLines(ch.Base))
	case ch.Deleted:
		return "deleted"
	default:
		return fmt.Sprintf("modified, +%d/-%d lines, %d bytes", countLines(ch.After), countLines(ch.Base), len(ch.After))
	}
}

func buildResumedPartialBlock(changes []overlay.FileChange) string {
	if len(changes) == 0 {
		return ""
	}
	ordered := make([]overlay.FileChange, 0, len(changes))
	seen := make(map[string]bool, len(changes))
	for _, ch := range changes {
		p := strings.TrimSpace(ch.RelPath)
		if p == "" || seen[p] {
			continue
		}
		seen[p] = true
		ch.RelPath = p
		ordered = append(ordered, ch)
	}
	if len(ordered) == 0 {
		return ""
	}
	slices.SortFunc(ordered, func(a, b overlay.FileChange) int {
		return strings.Compare(a.RelPath, b.RelPath)
	})
	var b strings.Builder
	b.WriteString("## Resumed Partial Overlay\n")
	b.WriteString("Your workspace already contains partial edits preserved from the previous attempt:\n")
	for _, ch := range ordered {
		fmt.Fprintf(&b, "- `%s` (%s)\n", ch.RelPath, describePartialChange(ch))
	}
	remaining := maxResumedPartialPreviewBytes
	wrotePreviewHeader := false
	for _, ch := range ordered {
		if remaining <= 0 || ch.Deleted || len(ch.After) == 0 {
			continue
		}
		snippet := string(ch.After)
		if len(snippet) > remaining {
			cut := remaining
			for cut > 0 && !utf8.ValidString(snippet[:cut]) {
				cut--
			}
			snippet = snippet[:cut]
		}
		if snippet == "" {
			continue
		}
		if !wrotePreviewHeader {
			b.WriteString("\nPreserved edit previews (bounded):\n")
			wrotePreviewHeader = true
		}
		fmt.Fprintf(&b, "### `%s`\n```\n%s", ch.RelPath, snippet)
		if !strings.HasSuffix(snippet, "\n") {
			b.WriteByte('\n')
		}
		b.WriteString("```\n")
		remaining -= len(snippet)
	}
	b.WriteString("Continue from these edits rather than starting over, finish remaining work, and run verification.")
	return b.String()
}

func sanitizePartialLabel(workerLabel string) string {
	safeLabel := strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_':
			return r
		default:
			return '_'
		}
	}, strings.TrimSpace(workerLabel))
	if safeLabel == "" {
		return "worker"
	}
	return safeLabel
}

func persistPartialOverlay(controlDir, workerLabel string, changes []overlay.FileChange) {
	if strings.TrimSpace(controlDir) == "" || len(changes) == 0 {
		return
	}
	safeLabel := sanitizePartialLabel(workerLabel)
	dir := filepath.Join(controlDir, "partials")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return
	}
	data, err := encodeJSONZstd(changes)
	if err != nil {
		return
	}
	zstPath := filepath.Join(dir, safeLabel+".json.zst")
	tmp := filepath.Join(dir, fmt.Sprintf("%s.json.zst.tmp-%d", safeLabel, time.Now().UnixNano()))
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return
	}
	if err := os.Rename(tmp, zstPath); err == nil {
		_ = os.Remove(filepath.Join(dir, safeLabel+".json"))
	} else {
		_ = os.Remove(tmp)
	}
}

func buildScratchHydrationBlock(ctx context.Context, store scratch.Store, swarmID, workerID, task string, resources []string, maxBytes int) string {
	if store == nil {
		return ""
	}
	if maxBytes <= 0 {
		maxBytes = 4096
	}
	queryParts := make([]string, 0, len(resources)+1)
	if trimmed := strings.TrimSpace(task); trimmed != "" {
		queryParts = append(queryParts, trimmed)
	}
	for _, res := range resources {
		if trimmed := strings.TrimSpace(res); trimmed != "" {
			queryParts = append(queryParts, trimmed)
		}
	}
	query := strings.Join(queryParts, " ")
	if strings.TrimSpace(query) == "" {
		return ""
	}
	if len(query) > 512 {
		query = query[:512]
	}
	hits, err := store.Query(ctx, scratch.QueryOptions{
		Query:   query,
		SwarmID: swarmID,
		Limit:   5,
	})
	if err != nil || len(hits) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("## Shared Swarm Scratchpad (Relevant Notes)\n")
	if strings.TrimSpace(workerID) != "" {
		fmt.Fprintf(&b, "Auto-retrieved before launch for `%s`:\n", workerID)
	}
	used := b.Len()
	added := 0
	for _, h := range hits {
		var meta []string
		if h.Entry.WorkerID != "" {
			meta = append(meta, "worker="+h.Entry.WorkerID)
		}
		if h.Entry.Kind != "" {
			meta = append(meta, "kind="+h.Entry.Kind)
		}
		if h.Entry.Symbol != "" {
			meta = append(meta, "symbol="+h.Entry.Symbol)
		}
		if h.Entry.File != "" {
			meta = append(meta, "file="+h.Entry.File)
		}
		text := strings.TrimSpace(h.Entry.Text)
		if text == "" {
			continue
		}
		if len(text) > 512 {
			text = text[:512] + "..."
		}
		line := "- "
		if len(meta) > 0 {
			line += "[" + strings.Join(meta, ", ") + "] "
		}
		line += text + "\n"
		if used+len(line) > maxBytes {
			break
		}
		b.WriteString(line)
		used += len(line)
		added++
	}
	if added == 0 {
		return ""
	}
	return strings.TrimRight(b.String(), "\n")
}

func buildRepoGotchaHydrationBlock(ctx context.Context, workDir string, resources []string, maxBytes int) string {
	if strings.TrimSpace(workDir) == "" || !scratch.RepoMemoryExists(workDir) {
		return ""
	}
	if maxBytes <= 0 {
		maxBytes = 4096
	}
	store, err := scratch.OpenRepoMemory(workDir, configuredScratchOptions())
	if err != nil {
		// Fall back to default options (e.g. configured embedder unavailable
		// or dimension-mismatched against the stored entries).
		store, err = scratch.OpenRepoMemory(workDir, scratch.Options{})
		if err != nil {
			return ""
		}
	}
	defer store.Close()

	hits, err := scratch.RecallGotchas(ctx, store, resources, 5)
	if err != nil || len(hits) == 0 {
		// The configured embedder may be unable to score entries written
		// without one (or scratch may be disabled in config while entries
		// exist on disk); retry with default options and lexical matching.
		fallback, ferr := scratch.OpenRepoMemory(workDir, scratch.Options{})
		if ferr == nil {
			defer fallback.Close()
			if fhits, ferr2 := scratch.RecallGotchas(ctx, fallback, resources, 5); ferr2 == nil && len(fhits) > 0 {
				hits = fhits
			} else if lhits, lerr := fallback.Query(ctx, scratch.QueryOptions{Query: strings.Join(resources, " "), Kind: "gotcha", Limit: 5, LexicalOnly: true}); lerr == nil {
				hits = lhits
			}
		}
	}
	if len(hits) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("[repo-gotchas]\n## Persistent Repository Gotchas (Auto-Retrieved)\n")
	used := b.Len()
	added := 0
	for _, h := range hits {
		text := strings.TrimSpace(h.Entry.Text)
		if text == "" {
			continue
		}
		if len(text) > 512 {
			text = text[:512] + "..."
		}
		var meta []string
		if h.Entry.File != "" {
			meta = append(meta, "file="+h.Entry.File)
		}
		if h.Entry.Symbol != "" {
			meta = append(meta, "symbol="+h.Entry.Symbol)
		}
		line := "- "
		if len(meta) > 0 {
			line += "[" + strings.Join(meta, ", ") + "] "
		}
		line += text + "\n"
		if used+len(line) > maxBytes {
			break
		}
		b.WriteString(line)
		used += len(line)
		added++
	}
	if added == 0 {
		return ""
	}
	return strings.TrimRight(b.String(), "\n")
}
