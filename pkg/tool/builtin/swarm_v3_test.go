package builtin

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"m31labs.dev/buckley/pkg/agentcoord"
	"m31labs.dev/buckley/pkg/overlay"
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

	mgr := subagent.NewManager(builtinSubagentRunnerFunc(func(ctx context.Context, _ subagent.Request, _ func(int)) (string, error) {
		cur := inFlight.Add(1)
		for {
			prev := maxSeen.Load()
			if cur <= prev || maxSeen.CompareAndSwap(prev, cur) {
				break
			}
		}
		if cur >= 10 {
			select {
			case <-gate:
			default:
				close(gate)
			}
		}
		select {
		case <-gate:
		case <-time.After(3 * time.Second):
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
	t.Setenv("BUCKLEY_SWARM_CONTROL_DIR", shortControlDirForTest(t))

	ctrl := &swarmController{
		swarmID:    "sw_env_test",
		controlDir: "/tmp/ctrl-env",
		socketPath: "/tmp/ctrl-env/ctl.sock",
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
		env["BUCKLEY_SWARM_CONTROL_SOCKET"] != "/tmp/ctrl-env/ctl.sock" {
		t.Fatalf("unexpected env extras: %+v", env)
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
		0, "", "", 2, false, false, "all", nil,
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
