package builtin

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"m31labs.dev/buckley/pkg/agentcoord"
	"m31labs.dev/buckley/pkg/overlay"
	"m31labs.dev/buckley/pkg/scratch"
	"m31labs.dev/buckley/pkg/subagent"
)

func TestSwarmV3_WorkerDefaultsModelPoolDryRunAndAutoContext(t *testing.T) {
	installDelegationGuardForTest(t)
	t.Setenv(DelegationDepthEnvVar, "0")

	workDir := t.TempDir()
	sample := "package sample\n\nfunc Hello() string { return \"hi\" }\n\nfunc World() string { return \"earth\" }\n"
	if err := os.WriteFile(filepath.Join(workDir, "sample.go"), []byte(sample), 0o644); err != nil {
		t.Fatal(err)
	}

	fake := newSwarmQueueFake(2)
	tool := &SubagentTool{workDir: workDir}

	dryRes, err := tool.swarm(context.Background(), fake, map[string]any{
		"dry_run":                true,
		"max_concurrency":        12,
		"max_verify_concurrency": 3,
		"promote_by_initiative":  true,
		"auto_context":           true,
		"model_pool":             []any{"m-fast-1", "m-fast-2"},
		"worker_defaults": map[string]any{
			"role":               "scout",
			"max_model_requests": 8,
		},
		"workers": []any{
			map[string]any{"id": "w1", "initiative": "alpha", "resources": []any{"sample.go::decl:Hello"}, "initial_task": "inspect 1"},
			map[string]any{"id": "w2", "initiative": "beta", "depends_on": []any{"w1"}, "initial_task": "inspect 2"},
		},
	}, false)
	if err != nil {
		t.Fatalf("dry_run swarm: %v", err)
	}
	if !dryRes.Success {
		t.Fatalf("dry_run failed: %+v", dryRes)
	}
	if dry, _ := dryRes.Data["dry_run"].(bool); !dry {
		t.Fatalf("expected dry_run=true in %+v", dryRes.Data)
	}
	if waves, ok := dryRes.Data["waves"].([][]string); !ok || len(waves) != 2 {
		t.Fatalf("unexpected dry_run waves: %#v", dryRes.Data["waves"])
	}
	if len(fake.snapshot()) != 0 {
		t.Fatalf("dry_run spawned %d workers, want 0", len(fake.snapshot()))
	}

	// Execute live with worker_defaults + model_pool + auto_context + max_concurrency=12
	var seenModels sync.Map
	mgr := subagent.NewManager(builtinSubagentRunnerFunc(func(_ context.Context, req subagent.Request, _ func(int)) (string, error) {
		seenModels.Store(req.Task, req.Model)
		if !strings.Contains(req.Task, "func Hello()") && !strings.Contains(req.Task, "func World()") {
			return "", nil
		}
		return "verified " + req.Model, nil
	}), 16)
	t.Cleanup(func() { _ = mgr.Close() })
	coord := subagent.NewCoordinator(mgr)

	res, err := (&SubagentTool{workDir: workDir, coordinator: coord, manager: mgr}).swarm(context.Background(), coord, map[string]any{
		"max_concurrency": 12,
		"auto_context":    true,
		"model_pool":      []any{"pool-a", "pool-b"},
		"worker_defaults": map[string]any{
			"role":               "scout",
			"max_model_requests": 6,
		},
		"workers": []any{
			map[string]any{"id": "w1", "resources": []any{"sample.go::decl:Hello"}, "initial_task": "task-one"},
			map[string]any{"id": "w2", "resources": []any{"sample.go::decl:World"}, "initial_task": "task-two"},
		},
	}, false)
	if err != nil {
		t.Fatalf("live swarm: %v", err)
	}
	if !res.Success {
		t.Fatalf("live swarm failed: %+v", res)
	}
	workersOut := res.Data["workers"].([]swarmRecord)
	if workersOut[0].Model != "pool-a" || workersOut[1].Model != "pool-b" {
		t.Fatalf("model_pool assignment = [%s, %s], want [pool-a, pool-b]", workersOut[0].Model, workersOut[1].Model)
	}
}

func TestSwarmV3_HighConcurrencyTwelveWorkers(t *testing.T) {
	installDelegationGuardForTest(t)
	t.Setenv(DelegationDepthEnvVar, "0")

	var inFlight atomic.Int32
	var maxSeen atomic.Int32
	gate := make(chan struct{})
	var closeGate sync.Once
	deadlineCtx, cancelDeadline := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancelDeadline()

	mgr := subagent.NewManager(builtinSubagentRunnerFunc(func(ctx context.Context, _ subagent.Request, _ func(int)) (string, error) {
		cur := inFlight.Add(1)
		for {
			prev := maxSeen.Load()
			if cur <= prev || maxSeen.CompareAndSwap(prev, cur) {
				break
			}
		}
		if cur >= 10 {
			closeGate.Do(func() { close(gate) })
		}
		select {
		case <-gate:
		case <-deadlineCtx.Done():
		case <-ctx.Done():
			inFlight.Add(-1)
			return "", ctx.Err()
		}
		inFlight.Add(-1)
		return "ok", nil
	}), 32)
	t.Cleanup(func() { _ = mgr.Close() })
	coord := subagent.NewCoordinator(mgr)

	workers := make([]any, 12)
	for i := range workers {
		workers[i] = map[string]any{
			"id":           string(rune('a' + i)),
			"model":        "m1",
			"initial_task": "parallel work",
		}
	}
	res, err := (&SubagentTool{workDir: t.TempDir(), coordinator: coord, manager: mgr}).swarm(context.Background(), coord, map[string]any{
		"max_concurrency": 12,
		"workers":         workers,
	}, false)
	if err != nil {
		t.Fatalf("swarm: %v", err)
	}
	if !res.Success {
		t.Fatalf("swarm failed: %+v", res)
	}
	if maxSeen.Load() < 10 {
		t.Fatalf("max concurrent workers observed = %d, want >= 10 (maxSwarmConcurrency >= 12)", maxSeen.Load())
	}
}

func TestSwarmV3_WorkerEnvExtrasAndRunnerPropagation(t *testing.T) {
	// Hermetic against a parent environment that disables scratch
	// (BUCKLEY_SCRATCH_DISABLED=1 in worker shells): the gotcha round-trip
	// below needs a real store.
	t.Setenv("BUCKLEY_SCRATCH_DISABLED", "")
	t.Setenv("BUCKLEY_SCRATCH", "")
	// Likewise clear any parent delegation envelope inherited from a
	// worker shell so buildWorkerEnvExtras builds a fresh Depth=1 envelope.
	t.Setenv(subagent.ChildEnvelopeEnv, "")
	t.Setenv("BUCKLEY_SWARM_CONTROL_DIR", shortControlDirForTest(t))

	ctrl := &swarmController{
		swarmID:         "sw_env_test",
		controlDir:      "/tmp/ctrl-env",
		socketPath:      "/tmp/ctrl-env/ctl.sock",
		scratchGRPCAddr: "127.0.0.1:43210",
	}
	w := swarmWorker{
		index:            0,
		id:               "worker-alpha",
		maxModelRequests: 9,
		maxCostUSD:       1.5,
		resources:        []string{"pkg/scratch/store.go"},
	}
	env := buildWorkerEnvExtras(ctrl, w, false, time.Now().Add(time.Minute))
	if env["BUCKLEY_SWARM_ID"] != "sw_env_test" ||
		env["BUCKLEY_WORKER_ID"] != "worker-alpha" ||
		env["BUCKLEY_SWARM_CONTROL_SOCKET"] != "/tmp/ctrl-env/ctl.sock" ||
		env["BUCKLEY_SCRATCH_GRPC_ADDR"] != "127.0.0.1:43210" {
		t.Fatalf("unexpected env extras: %+v", env)
	}
	// Disabled scratch omits BUCKLEY_SCRATCH_GRPC_ADDR.
	disabledEnv := buildWorkerEnvExtras(ctrl, w, true, time.Now().Add(time.Minute))
	if disabledEnv["BUCKLEY_SCRATCH_GRPC_ADDR"] != "" || disabledEnv["BUCKLEY_SCRATCH_DISABLED"] != "1" {
		t.Fatalf("unexpected disabled env: %+v", disabledEnv)
	}

	gotchaDir := t.TempDir()
	if got := buildRepoGotchaHydrationBlock(context.Background(), gotchaDir, []string{"pkg/overlay/reconcile.go"}, 4096); got != "" {
		t.Fatalf("expected empty hydration when repo memory missing, got %q", got)
	}
	repoStore, err := scratch.OpenRepoMemory(gotchaDir, scratch.Options{})
	if err != nil {
		t.Fatalf("OpenRepoMemory: %v", err)
	}
	if _, err := scratch.PutGotcha(context.Background(), repoStore, "pkg/overlay/reconcile.go", "Reconciler.CommitBatch", "sort target files before locking", nil); err != nil {
		repoStore.Close()
		t.Fatalf("PutGotcha: %v", err)
	}
	repoStore.Close()
	if got := buildRepoGotchaHydrationBlock(context.Background(), gotchaDir, []string{"pkg/overlay/reconcile.go::decl:Reconciler.CommitBatch"}, 4096); !strings.Contains(got, "sort target files before locking") {
		t.Fatalf("expected gotcha hydration block, got %q", got)
	}
	t.Setenv(subagent.ChildEnvelopeEnv, env[subagent.ChildEnvelopeEnv])
	decoded, ok, err := subagent.EnvelopeFromEnv()
	if err != nil || !ok {
		t.Fatalf("EnvelopeFromEnv: ok=%v err=%v", ok, err)
	}
	if decoded.ParentSwarmID != "sw_env_test" || decoded.RemainingRequests != 9 || decoded.Depth != 1 {
		t.Fatalf("unexpected decoded envelope: %+v", decoded)
	}

	runner := &buckleySubagentRunner{}
	runner.registerWorkerEnv("task-1", env)
	got := runner.takeWorkerEnv("task-1")
	if got["BUCKLEY_WORKER_ID"] != "worker-alpha" {
		t.Fatalf("takeWorkerEnv = %+v", got)
	}
	if second := runner.takeWorkerEnv("task-1"); second != nil {
		t.Fatalf("expected second takeWorkerEnv to be nil, got %+v", second)
	}
}

func TestSwarmV3_InitiativePromotionHelperAndActions(t *testing.T) {
	workDir := t.TempDir()
	aPath := filepath.Join(workDir, "a.txt")
	bPath := filepath.Join(workDir, "b.txt")
	_ = os.WriteFile(aPath, []byte("base-a\n"), 0o644)
	_ = os.WriteFile(bPath, []byte("base-b\n"), 0o644)

	rec, err := overlay.NewReconciler(workDir)
	if err != nil {
		t.Fatalf("NewReconciler: %v", err)
	}
	_ = rec.Stage("run-a", overlay.BackendSnapshotDir, []overlay.FileChange{{
		RelPath: "a.txt", Base: []byte("base-a\n"), BaseExists: true, BaseMode: 0o644,
		After: []byte("init-a\n"), AfterMode: 0o644,
	}})
	_ = rec.Stage("run-b", overlay.BackendSnapshotDir, []overlay.FileChange{{
		RelPath: "b.txt", Base: []byte("base-b\n"), BaseExists: true, BaseMode: 0o644,
		After: []byte("init-b\n"), AfterMode: 0o644,
	}})

	ctrlDir := shortControlDirForTest(t)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	batch := &swarmOverlayBatch{reconciler: rec}
	ctrl, err := newSwarmController(
		"sw_init", workDir, ctrlDir, nil, batch, ctx, cancel, nil,
		map[string]any{}, swarmDefaults{}, true, true, true, false,
		0, "", "", swarmElasticConfig{MaxConcurrency: 2}, false, false, "all", nil,
		[]swarmWorker{
			{index: 0, id: "wa", initiative: "init-alpha", resources: []string{"a.txt"}},
			{index: 1, id: "wb", initiative: "init-beta", resources: []string{"b.txt"}},
		}, nil,
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(ctrl.close)

	ctrl.mu.Lock()
	ctrl.records[0].RunID = "run-a"
	ctrl.records[0].State = string(agentcoord.RunCompleted)
	ctrl.done[0] = true
	ctrl.succeeded[0] = true
	ctrl.records[1].RunID = "run-b"
	ctrl.mu.Unlock()

	sem := make(chan struct{}, 1)
	merged := maybePromoteReadyInitiative(ctx, workDir, ctrl, batch, sem, false, "", "", "init-alpha", nil)
	if merged == nil || len(merged.PromotedFiles) != 1 || merged.PromotedFiles[0] != "a.txt" {
		t.Fatalf("expected a.txt promoted, got %+v", merged)
	}
	if rec.StagedWorkerCount() != 1 {
		t.Fatalf("remaining staged worker count = %d, want 1 (only run-b)", rec.StagedWorkerCount())
	}
	gotA, _ := os.ReadFile(aPath)
	if string(gotA) != "init-a\n" {
		t.Fatalf("a.txt = %q, want init-a", string(gotA))
	}
	gotB, _ := os.ReadFile(bPath)
	if string(gotB) != "base-b\n" {
		t.Fatalf("b.txt was promoted prematurely: %q", string(gotB))
	}

	tool := &SubagentTool{workDir: workDir}
	if res, err := tool.executeSwarmControlActionV3(ctx, "swarm_scratch_put", map[string]any{
		"control_dir": ctrlDir,
		"text":        "initiative alpha promoted",
	}); err != nil || !res.Success {
		t.Fatalf("swarm_scratch_put = %+v, err=%v", res, err)
	}
	if res, err := tool.executeSwarmControlActionV3(ctx, "swarm_diff", map[string]any{
		"control_dir": ctrlDir,
		"target":      "wb",
	}); err != nil || !res.Success {
		t.Fatalf("swarm_diff = %+v, err=%v", res, err)
	}
}

func TestMergeOverlayChanges_AndResumedPartialBlock(t *testing.T) {
	base := []overlay.FileChange{
		{RelPath: "a.go", Base: []byte("v0"), BaseExists: true, BaseMode: 0o644, After: []byte("v1"), AfterMode: 0o644},
		{RelPath: "b.go", After: []byte("b1"), AfterMode: 0o644},
	}
	extra := []overlay.FileChange{
		{RelPath: "a.go", Base: []byte("stale-base"), BaseExists: true, BaseMode: 0o644, After: []byte("v2"), AfterMode: 0o644},
		{RelPath: "c.go", After: []byte("c1"), AfterMode: 0o644},
	}
	merged := mergeOverlayChanges(base, extra)
	if len(merged) != 3 {
		t.Fatalf("merged len = %d, want 3", len(merged))
	}
	if string(merged[0].Base) != "v0" || string(merged[0].After) != "v2" {
		t.Fatalf("merged[0] = %+v, want base v0 and after v2", merged[0])
	}
	if merged[2].RelPath != "c.go" || string(merged[2].After) != "c1" {
		t.Fatalf("merged[2] = %+v, want c.go", merged[2])
	}

	block := buildResumedPartialBlock(extra)
	if !strings.Contains(block, "## Resumed Partial Overlay") || !strings.Contains(block, "`a.go`") || !strings.Contains(block, "`c.go`") {
		t.Fatalf("unexpected resumed partial block:\n%s", block)
	}
	if buildResumedPartialBlock(nil) != "" {
		t.Fatal("expected empty block for nil changes")
	}
}

func TestBuildScratchHydrationBlock_RetrievesRelevantNotes(t *testing.T) {
	t.Setenv("BUCKLEY_SCRATCH_DISABLED", "")
	t.Setenv("BUCKLEY_SCRATCH", "")
	store, err := scratch.Open(filepath.Join(t.TempDir(), "scratch.csdb"), scratch.Options{})
	if err != nil {
		t.Fatalf("scratch.Open: %v", err)
	}
	defer store.Close()

	ctx := context.Background()
	if _, err := store.Put(ctx, scratch.Entry{
		SwarmID:  "sw-hyd",
		WorkerID: "scout-1",
		Kind:     "finding",
		Symbol:   "TokenRefresh",
		File:     "pkg/auth/refresh.go",
		Text:     "TokenRefresh holds mutex mu before calling renewSessionToken",
	}); err != nil {
		t.Fatalf("store.Put: %v", err)
	}

	block := buildScratchHydrationBlock(ctx, store, "sw-hyd", "impl-1", "Fix TokenRefresh renewSessionToken race", []string{"pkg/auth/refresh.go"}, 4096)
	if !strings.Contains(block, "## Shared Swarm Scratchpad (Relevant Notes)") || !strings.Contains(block, "renewSessionToken") {
		t.Fatalf("expected hydrated scratch block to include relevant note, got:\n%s", block)
	}
	if got := buildScratchHydrationBlock(ctx, nil, "sw-hyd", "impl-1", "task", nil, 4096); got != "" {
		t.Fatalf("expected empty block for nil store, got %q", got)
	}
}

func TestSwarmV3_ResumesPartialOverlayOnRetry(t *testing.T) {
	installDelegationGuardForTest(t)
	t.Setenv(DelegationDepthEnvVar, "0")

	workDir := t.TempDir()
	targetPath := filepath.Join(workDir, "target.txt")
	if err := os.WriteFile(targetPath, []byte("initial\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	ctrl, err := newSwarmController(
		"sw-partial", workDir, shortControlDirForTest(t), nil, &swarmOverlayBatch{launches: map[string]swarmWorkerLaunch{}},
		context.Background(), func() {}, nil, map[string]any{}, swarmDefaults{},
		true, true, true, false, 1, "", overlay.ModeOverlay, swarmElasticConfig{MaxConcurrency: 1}, false, false, "completed", nil,
		[]swarmWorker{{index: 0, id: "w0", task: "finish target", resources: []string{"target.txt"}}},
		[][]int{{}},
	)
	if err != nil {
		t.Fatalf("newSwarmController: %v", err)
	}
	defer ctrl.close()

	ctrl.batch.recordPartialChanges("task-1", []overlay.FileChange{
		{RelPath: "target.txt", Base: []byte("initial\n"), BaseExists: true, BaseMode: 0o644, After: []byte("partial-step\n"), AfterMode: 0o644},
	})
	partial := ctrl.batch.takePartialChanges("task-1")
	if len(partial) != 1 {
		t.Fatalf("takePartialChanges = %d, want 1", len(partial))
	}
	if second := ctrl.batch.takePartialChanges("task-1"); len(second) != 0 {
		t.Fatalf("second takePartialChanges = %d, want 0", len(second))
	}
	ctrl.mu.Lock()
	ctrl.workerPartialChanges[0] = partial
	ctrl.records[0].PartialFiles = overlayChangePaths(partial)
	ctrl.mu.Unlock()
	persistPartialOverlay(ctrl.controlDir, "w0", partial)

	if _, err := os.Stat(filepath.Join(ctrl.controlDir, "partials", "w0.json.zst")); err != nil {
		t.Fatalf("persisted partial overlay zst stat error=%v", err)
	}
	loadedPartials := loadPersistedPartialOverlays(ctrl.controlDir, []swarmWorker{{id: "w0"}})
	if len(loadedPartials[0]) != 1 || loadedPartials[0][0].RelPath != "target.txt" {
		t.Fatalf("loadPersistedPartialOverlays mismatch: %+v", loadedPartials)
	}

	var calls atomic.Int32
	mgr := subagent.NewManager(builtinSubagentRunnerFunc(func(_ context.Context, req subagent.Request, _ func(int)) (string, error) {
		n := calls.Add(1)
		if n == 1 {
			return "partial", fmt.Errorf("simulated budget stop")
		}
		if !strings.Contains(req.Task, "Retry Attempt 1 of 1") {
			return "", fmt.Errorf("retry missing feedback:\n%s", req.Task)
		}
		return "completed from retry", nil
	}), 4)
	t.Cleanup(func() { _ = mgr.Close() })
	coord := subagent.NewCoordinator(mgr)

	tool := &SubagentTool{workDir: workDir, coordinator: coord, manager: mgr}
	res, err := tool.swarm(context.Background(), coord, map[string]any{
		"max_concurrency": 1,
		"max_retries":     1,
		"overlay":         true,
		"workers": []any{
			map[string]any{"id": "w0", "model": "m", "resources": []any{"target.txt"}, "initial_task": "update target"},
		},
	}, false)
	if err != nil {
		t.Fatalf("swarm error: %v", err)
	}
	if !res.Success {
		t.Fatalf("expected swarm retry success, got %+v", res)
	}
	if calls.Load() != 2 {
		t.Fatalf("calls = %d, want 2 (attempt 1 failed, attempt 2 succeeded)", calls.Load())
	}
}

func TestSwarmV3_DryRunClaimedLOCTelemetryAndWarnings(t *testing.T) {
	workDir := t.TempDir()
	pkgDir := filepath.Join(workDir, "pkg", "sample")
	if err := os.MkdirAll(pkgDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pkgDir, "large.go"), []byte(strings.Repeat("// l\n", 1900)), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pkgDir, "small.go"), []byte("package sample\nfunc F() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	fake := newSwarmQueueFake(2)
	res, err := (&SubagentTool{workDir: workDir}).swarm(context.Background(), fake, map[string]any{
		"dry_run": true,
		"model":   "m1",
		"workers": []any{
			map[string]any{
				"id":           "impl_big",
				"profile":      "implementer",
				"resources":    []any{"pkg/sample/large.go", "pkg/sample/large.go::decl:Foo"},
				"initial_task": "modify large.go",
			},
			map[string]any{
				"id":           "recon_dir",
				"profile":      "recon",
				"resources":    []any{"pkg/sample"},
				"initial_task": "inspect package",
			},
			map[string]any{
				"id":           "tester_small",
				"profile":      "tester",
				"resources":    []any{"pkg/sample/small.go"},
				"initial_task": "check small",
			},
		},
	}, false)
	if err != nil || !res.Success {
		t.Fatalf("dry_run failed: res=%+v err=%v", res, err)
	}
	previews := res.Data["workers"].([]map[string]any)
	if previews[0]["claimed_loc"] != 1900 || previews[0]["claimed_files"] != 1 {
		t.Fatalf("impl_big claimed = (%v, %v), want (1900, 1)", previews[0]["claimed_loc"], previews[0]["claimed_files"])
	}
	if previews[1]["claimed_loc"] != 1902 || previews[1]["claimed_files"] != 2 {
		t.Fatalf("recon_dir claimed = (%v, %v), want (1902, 2)", previews[1]["claimed_loc"], previews[1]["claimed_files"])
	}
	if previews[2]["claimed_loc"] != 2 || previews[2]["claimed_files"] != 1 {
		t.Fatalf("tester_small claimed = (%v, %v), want (2, 1)", previews[2]["claimed_loc"], previews[2]["claimed_files"])
	}
	warnings, _ := res.Data["warnings"].([]string)
	if len(warnings) != 1 || !strings.Contains(warnings[0], `"impl_big"`) || !strings.Contains(warnings[0], ">1800 LOC") {
		t.Fatalf("warnings = %#v, want single warning only for writable impl_big", warnings)
	}
}

func TestSwarmV3_ProfileEffortPrecedenceAndAutoContext(t *testing.T) {
	base := map[string]any{"initial_task": "do it", "model": "m1", "profile": "implementer"}
	w, err := parseSwarmWorker(base, 0, 0, swarmDefaults{})
	if err != nil {
		t.Fatalf("parseSwarmWorker: %v", err)
	}
	if w.effort != "low" {
		t.Fatalf("profile DefaultEffort: got %q, want low", w.effort)
	}
	if w.autoContext == nil || !*w.autoContext {
		t.Fatalf("profile DefaultAutoContext: got %v, want true pointer", w.autoContext)
	}

	workerEffort := map[string]any{"initial_task": "do it", "model": "m1", "profile": "implementer", "effort": "high", "auto_context": false}
	w2, err := parseSwarmWorker(workerEffort, 0, 0, swarmDefaults{})
	if err != nil {
		t.Fatalf("parseSwarmWorker explicit: %v", err)
	}
	if w2.effort != "high" {
		t.Fatalf("explicit worker effort: got %q, want high", w2.effort)
	}
	if w2.autoContext == nil || *w2.autoContext {
		t.Fatalf("explicit auto_context=false should win, got %v", w2.autoContext)
	}

	swarmAutoCtxFalse := false
	w3, err := parseSwarmWorker(base, 0, 0, swarmDefaults{effort: "medium", autoContext: &swarmAutoCtxFalse})
	if err != nil {
		t.Fatalf("parseSwarmWorker swarm effort: %v", err)
	}
	if w3.effort != "medium" {
		t.Fatalf("explicit swarm effort should beat profile default: got %q, want medium", w3.effort)
	}
	if w3.autoContext == nil || *w3.autoContext {
		t.Fatalf("explicit swarm auto_context=false should beat profile DefaultAutoContext, got %v", w3.autoContext)
	}
}

func TestSwarmV3_FallbackModelEnv(t *testing.T) {
	ctrl := &swarmController{swarmID: "sw_fb", defaultFallbackModel: "fallback-ctrl"}
	w := swarmWorker{index: 0, id: "w1"}
	env := buildWorkerEnvExtras(ctrl, w, true, time.Time{})
	if env["BUCKLEY_FALLBACK_MODEL"] != "fallback-ctrl" {
		t.Fatalf("ctrl default fallback env = %q, want fallback-ctrl", env["BUCKLEY_FALLBACK_MODEL"])
	}
	w.fallbackModel = "fallback-worker"
	env = buildWorkerEnvExtras(ctrl, w, true, time.Time{})
	if env["BUCKLEY_FALLBACK_MODEL"] != "fallback-worker" {
		t.Fatalf("worker fallback env = %q, want fallback-worker", env["BUCKLEY_FALLBACK_MODEL"])
	}
}

func TestSwarmV3_ElasticParamsParsing(t *testing.T) {
	cases := []struct {
		name        string
		params      map[string]any
		workers     int
		pool        int
		wantMin     int
		wantEnabled bool
		wantErr     bool
	}{
		{name: "auto small disabled", params: map[string]any{}, workers: 2, pool: 0},
		{name: "auto many workers", params: map[string]any{"elastic": "auto"}, workers: 6, pool: 0, wantEnabled: true},
		{name: "auto pool", params: map[string]any{"elastic": "auto"}, workers: 1, pool: 2, wantEnabled: true},
		{name: "explicit min enables", params: map[string]any{"min_concurrency": 2}, workers: 1, pool: 0, wantMin: 2, wantEnabled: true},
		{name: "explicit false beats min", params: map[string]any{"min_concurrency": 2, "elastic": false}, workers: 9, pool: 3, wantMin: 2},
		{name: "explicit true", params: map[string]any{"elastic": true}, workers: 1, pool: 0, wantEnabled: true},
		{name: "min too high", params: map[string]any{"min_concurrency": 99}, workers: 1, pool: 0, wantErr: true},
		{name: "min zero", params: map[string]any{"min_concurrency": 0}, workers: 1, pool: 0, wantErr: true},
		{name: "elastic bad string", params: map[string]any{"elastic": "yes"}, workers: 1, pool: 0, wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			minC, enabled, err := parseSwarmElasticParams(tc.params, 8, tc.workers, tc.pool)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected error, got min=%d enabled=%v", minC, enabled)
				}
				return
			}
			if err != nil {
				t.Fatalf("parseSwarmElasticParams: %v", err)
			}
			if minC != tc.wantMin || enabled != tc.wantEnabled {
				t.Fatalf("got min=%d enabled=%v, want min=%d enabled=%v", minC, enabled, tc.wantMin, tc.wantEnabled)
			}
		})
	}
}
