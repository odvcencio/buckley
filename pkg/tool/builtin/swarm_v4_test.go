package builtin

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"m31labs.dev/buckley/pkg/agentcoord"
	"m31labs.dev/buckley/pkg/overlay"
)

func TestSwarmV4_ModelPoolCooldownFailoverAndRecovery(t *testing.T) {
	now := time.Unix(1700000000, 0)
	pool := newSwarmModelPool([]string{"model-a", "model-b"})
	pool.nowFn = func() time.Time { return now }

	if got := pool.Select(""); got != "model-a" {
		t.Fatalf("initial Select = %q, want model-a", got)
	}

	// Rate limit cools down model-a for 30s; model-b takes over immediately.
	pool.RecordFailure("model-a", true)
	for i := 0; i < 4; i++ {
		if got := pool.Select("model-a"); got != "model-b" {
			t.Fatalf("Select while model-a cooled down = %q, want model-b", got)
		}
	}

	// Fast-forward past cooldown and record recovery on model-a.
	now = now.Add(31 * time.Second)
	pool.RecordSuccess("model-a", 150*time.Millisecond)
	if got := pool.Select("model-a"); got != "model-a" {
		t.Fatalf("Select after recovery = %q, want model-a", got)
	}
}

func TestSwarmV4_LoadPersistedPartialOverlaysPreservesBaseOnResume(t *testing.T) {
	dir := t.TempDir()
	workDir := t.TempDir()
	targetPath := filepath.Join(workDir, "a.go")
	_ = os.WriteFile(targetPath, []byte("package a\nfunc F() int { return 1 }\n"), 0o644)

	workers := []swarmWorker{
		{index: 0, id: "worker/alpha"},
		{index: 1, id: "worker-beta"},
	}
	partials := []overlay.FileChange{{
		RelPath:    "a.go",
		Base:       []byte("package a\nfunc F() int { return 1 }\n"),
		BaseExists: true,
		BaseMode:   0o644,
		After:      []byte("package a\nfunc F() int { return 2 }\n"),
		AfterMode:  0o644,
	}}
	persistPartialOverlay(dir, "worker/alpha", partials)

	loaded := loadPersistedPartialOverlays(dir, workers)
	if len(loaded) != 1 || len(loaded[0]) != 1 {
		t.Fatalf("loadPersistedPartialOverlays = %+v, want 1 change for worker 0", loaded)
	}
	if string(loaded[0][0].Base) != "package a\nfunc F() int { return 1 }\n" ||
		string(loaded[0][0].After) != "package a\nfunc F() int { return 2 }\n" {
		t.Fatalf("unexpected partial overlay restored: %+v", loaded[0][0])
	}
}

func TestSwarmV4_ParseQualityGatesAndSelfSpawnTools(t *testing.T) {
	gates, err := parseQualityGates(map[string]any{
		"quality_gates": []any{
			map[string]any{"name": "unit", "command": "go test ./pkg/overlay", "timeout_seconds": 30},
			map[string]any{"command": "go vet ./...", "required": false},
		},
	})
	if err != nil {
		t.Fatalf("parseQualityGates: %v", err)
	}
	if len(gates) != 2 || !gates[0].Required || gates[1].Required || gates[1].Name != "gate-2" {
		t.Fatalf("unexpected gates: %+v", gates)
	}

	w := swarmWorker{allowedTools: []string{"read_file", "edit_decl"}}
	applySelfSpawnTools(&w, false)
	if slices.Contains(w.allowedTools, "invoke_buckley") {
		t.Fatal("allow_self_spawn=false should not add invoke_buckley")
	}
	applySelfSpawnTools(&w, true)
	if !slices.Contains(w.allowedTools, "invoke_buckley") || !slices.Contains(w.allowedTools, "spawn_subagent") {
		t.Fatalf("allow_self_spawn=true missing delegation tools: %v", w.allowedTools)
	}
}

type fakeRaceCoordinator struct {
	mu       sync.Mutex
	runs     map[string]agentcoord.Run
	canceled []string
}

func newFakeRaceCoordinator() *fakeRaceCoordinator {
	return &fakeRaceCoordinator{runs: map[string]agentcoord.Run{}}
}

func (f *fakeRaceCoordinator) Spawn(_ context.Context, spec agentcoord.TaskSpec) (agentcoord.Run, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	id := spec.ID
	if id == "" {
		id = spec.RunID
	}
	if id == "" {
		id = spec.Model
	}
	run := agentcoord.Run{ID: id, Task: spec, State: agentcoord.RunRunning}
	f.runs[id] = run
	return run, nil
}

func (f *fakeRaceCoordinator) Wait(ctx context.Context, runID string) (agentcoord.Run, error) {
	f.mu.Lock()
	run := f.runs[runID]
	f.mu.Unlock()
	if run.Task.Model == "slow-model" {
		<-ctx.Done()
		f.mu.Lock()
		run = f.runs[runID]
		run.State = agentcoord.RunCancelled
		f.runs[runID] = run
		f.mu.Unlock()
		return run, ctx.Err()
	}
	time.Sleep(15 * time.Millisecond)
	ans := "fast-answer"
	f.mu.Lock()
	run = f.runs[runID]
	run.State = agentcoord.RunCompleted
	run.Result.Answer = &ans
	f.runs[runID] = run
	f.mu.Unlock()
	return run, nil
}

func (f *fakeRaceCoordinator) Steer(context.Context, string, string) (agentcoord.Message, error) {
	return agentcoord.Message{}, nil
}

func (f *fakeRaceCoordinator) Send(context.Context, agentcoord.Message) (agentcoord.Message, error) {
	return agentcoord.Message{}, nil
}

func (f *fakeRaceCoordinator) Messages(context.Context, string) ([]agentcoord.Message, error) {
	return nil, nil
}

func (f *fakeRaceCoordinator) Cancel(_ context.Context, runID, _ string) (agentcoord.Run, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.canceled = append(f.canceled, runID)
	run := f.runs[runID]
	run.State = agentcoord.RunCancelled
	f.runs[runID] = run
	return run, nil
}

func (f *fakeRaceCoordinator) Status(_ context.Context, runID string) (agentcoord.Run, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.runs[runID], nil
}

func (f *fakeRaceCoordinator) List(context.Context, agentcoord.RunFilter) ([]agentcoord.Run, error) {
	return nil, nil
}

func (f *fakeRaceCoordinator) Claim(context.Context, agentcoord.ClaimRequest) (agentcoord.ClaimResult, error) {
	return agentcoord.ClaimResult{}, nil
}

func (f *fakeRaceCoordinator) Release(context.Context, agentcoord.ClaimRequest, string) error {
	return nil
}

func TestSwarmV4_SpeculativeRaceModelsWinnerCancelsLoser(t *testing.T) {
	coord := newFakeRaceCoordinator()
	tool := &SubagentTool{coordinator: coord}
	tool.SetWorkDir(t.TempDir())

	workers := []swarmWorker{{
		index:          0,
		id:             "race-w0",
		task:           "implement fast",
		model:          "slow-model",
		raceModels:     []string{"slow-model", "fast-model"},
		timeoutSeconds: 30,
	}}
	ctrl, err := newSwarmController(
		"sw_race", t.TempDir(), "",
		coord, nil, context.Background(), func() {}, nil,
		map[string]any{}, swarmDefaults{},
		false, false, false, false,
		0, "", "", 1,
		false, false, "all", nil,
		workers, make([][]int, 1),
	)
	if err != nil {
		t.Fatalf("newSwarmController: %v", err)
	}
	defer ctrl.close()

	pool := newSwarmModelPool([]string{"slow-model", "fast-model"})
	ch := make(chan swarmCompletion, 4)
	ctrl.activeAttemptToken[0] = 1
	ok := launchSpeculativeRace(
		context.Background(), tool, coord, nil, nil, ctrl, 0, 1, 1,
		workers[0], workers[0].params(), nil, nil, nil, true, false,
		pool, func(int) {}, ch,
	)
	if !ok {
		t.Fatal("launchSpeculativeRace returned false")
	}

	comp := <-ch
	if comp.winnerModel != "fast-model" {
		t.Fatalf("winnerModel = %q, want fast-model", comp.winnerModel)
	}
	if comp.run.Result.Answer == nil || *comp.run.Result.Answer != "fast-answer" || !comp.raced {
		t.Fatalf("unexpected race completion: %+v", comp)
	}
	coord.mu.Lock()
	canceledCount := len(coord.canceled)
	coord.mu.Unlock()
	if canceledCount != 1 {
		t.Fatalf("expected 1 loser canceled, got %d (%v)", canceledCount, coord.canceled)
	}
}
