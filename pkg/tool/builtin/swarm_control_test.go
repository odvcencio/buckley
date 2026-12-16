package builtin

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/odvcencio/graft/pkg/repo"

	"m31labs.dev/buckley/pkg/agentcoord"
	pkgeusocia "m31labs.dev/buckley/pkg/eusocia"
)

type controllableSwarmFake struct {
	agentcoord.Coordinator
	mu        sync.Mutex
	spawns    []agentcoord.TaskSpec
	runs      map[string]agentcoord.Run
	steers    map[string][]string
	cancelled map[string]string
	startedCh chan agentcoord.Run
	releaseCh map[string]chan agentcoord.Run
	nextID    int
}

func newControllableSwarmFake() *controllableSwarmFake {
	return &controllableSwarmFake{
		runs:      make(map[string]agentcoord.Run),
		steers:    make(map[string][]string),
		cancelled: make(map[string]string),
		startedCh: make(chan agentcoord.Run, 32),
		releaseCh: make(map[string]chan agentcoord.Run),
	}
}

func (f *controllableSwarmFake) Spawn(_ context.Context, spec agentcoord.TaskSpec) (agentcoord.Run, error) {
	f.mu.Lock()
	f.nextID++
	id := fmt.Sprintf("run-%d", f.nextID)
	run := agentcoord.Run{ID: id, Task: spec, State: agentcoord.RunRunning}
	f.spawns = append(f.spawns, spec)
	f.runs[id] = run
	f.releaseCh[id] = make(chan agentcoord.Run, 1)
	f.mu.Unlock()
	f.startedCh <- run
	return run, nil
}

func (f *controllableSwarmFake) Wait(ctx context.Context, id string) (agentcoord.Run, error) {
	f.mu.Lock()
	ch := f.releaseCh[id]
	f.mu.Unlock()
	select {
	case r := <-ch:
		f.mu.Lock()
		f.runs[id] = r
		f.mu.Unlock()
		return r, nil
	case <-ctx.Done():
		return agentcoord.Run{ID: id, State: agentcoord.RunRunning}, ctx.Err()
	}
}

func (f *controllableSwarmFake) Steer(_ context.Context, id, content string) (agentcoord.Message, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.steers[id] = append(f.steers[id], content)
	return agentcoord.Message{ID: "msg-1", RunID: id, Content: content, Kind: agentcoord.OperatorSteerKind}, nil
}

func (f *controllableSwarmFake) Cancel(_ context.Context, id, reason string) (agentcoord.Run, error) {
	f.mu.Lock()
	f.cancelled[id] = reason
	ch := f.releaseCh[id]
	run := agentcoord.Run{ID: id, State: agentcoord.RunCancelled, Result: agentcoord.Result{Error: reason}}
	f.runs[id] = run
	f.mu.Unlock()
	select {
	case ch <- run:
	default:
	}
	return run, nil
}

func (f *controllableSwarmFake) completeRun(id, answer string) {
	f.mu.Lock()
	ch := f.releaseCh[id]
	ans := answer
	run := agentcoord.Run{ID: id, State: agentcoord.RunCompleted, Result: agentcoord.Result{Answer: &ans}}
	f.runs[id] = run
	f.mu.Unlock()
	select {
	case ch <- run:
	default:
	}
}

func (f *controllableSwarmFake) waitStart(t *testing.T) agentcoord.Run {
	t.Helper()
	select {
	case r := <-f.startedCh:
		return r
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for worker start")
		return agentcoord.Run{}
	}
}

func waitSwarmClient(t *testing.T, workDir, swarmID string) *SwarmControlClient {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		cli, _, err := NewSwarmControlClientForSwarm(workDir, swarmID)
		if err == nil {
			if _, serr := cli.Status(context.Background()); serr == nil {
				return cli
			}
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for control socket for swarm %q", swarmID)
	return nil
}

func TestSubagentTool_SwarmControl_SteerEnrichRedirectRecallPauseAdd(t *testing.T) {
	t.Setenv("BUCKLEY_SWARM_CONTROL_DIR", t.TempDir())

	t.Run("live_steer_and_enrich_with_security", func(t *testing.T) {
		installDelegationGuardForTest(t)
		t.Setenv(DelegationDepthEnvVar, "0")

		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "ctx.go"), []byte("line1\nline2\nline3\nline4\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		outside := filepath.Join(t.TempDir(), "secret.txt")
		_ = os.WriteFile(outside, []byte("secret"), 0o644)
		_ = os.Symlink(outside, filepath.Join(dir, "escape.txt"))

		fake := newControllableSwarmFake()
		tool := &SubagentTool{workDir: dir}
		done := make(chan *Result, 1)
		go func() {
			res, _ := tool.swarm(context.Background(), fake, map[string]any{
				"swarm_id": "ctl_steer",
				"workers": []any{
					map[string]any{"id": "w1", "model": "m1", "resources": []any{"ctx.go"}, "initial_task": "task_1"},
					map[string]any{"id": "w2", "depends_on": []any{"w1"}, "model": "m1", "initial_task": "task_2"},
				},
			}, false)
			done <- res
		}()

		r1 := fake.waitStart(t)
		cli := waitSwarmClient(t, dir, "ctl_steer")
		waitDeadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(waitDeadline) {
			snap, serr := cli.Status(context.Background())
			if serr == nil && len(snap.Workers) > 0 && snap.Workers[0].RunID == r1.ID {
				break
			}
			time.Sleep(5 * time.Millisecond)
		}

		if _, err := cli.Steer(context.Background(), SwarmSteerRequest{Target: "w1", Message: "focus edge case"}); err != nil {
			t.Fatalf("Steer w1: %v", err)
		}
		if _, err := cli.Enrich(context.Background(), SwarmEnrichRequest{Target: "w2", Message: "extra info", Files: []string{"ctx.go:2-3"}}); err != nil {
			t.Fatalf("Enrich w2: %v", err)
		}
		if _, err := cli.Enrich(context.Background(), SwarmEnrichRequest{Target: "w1", Files: []string{"escape.txt"}}); err == nil {
			t.Fatal("expected symlink escape enrich to fail")
		}
		if _, err := cli.Enrich(context.Background(), SwarmEnrichRequest{Target: "w1", Files: []string{"../etc/passwd"}}); err == nil {
			t.Fatal("expected traversal enrich to fail")
		}

		fake.completeRun(r1.ID, "done1")
		r2 := fake.waitStart(t)
		fake.completeRun(r2.ID, "done2")

		res := <-done
		if !res.Success {
			t.Fatalf("swarm failed: %+v", res)
		}
		fake.mu.Lock()
		w1Steers := slices.Clone(fake.steers[r1.ID])
		fake.mu.Unlock()
		if len(w1Steers) != 1 || !strings.Contains(w1Steers[0], "[STEER] focus edge case") {
			t.Fatalf("w1 steers = %v", w1Steers)
		}
		if !strings.Contains(r2.Task.Task, "[CONTEXT ENRICHMENT]") || !strings.Contains(r2.Task.Task, "L2: line2") || !strings.Contains(r2.Task.Task, "L3: line3") {
			t.Fatalf("w2 enriched prompt missing lines:\n%s", r2.Task.Task)
		}
	})

	t.Run("pause_after_redirect_add_and_resume", func(t *testing.T) {
		installDelegationGuardForTest(t)
		t.Setenv(DelegationDepthEnvVar, "0")

		dir := t.TempDir()
		fake := newControllableSwarmFake()
		tool := &SubagentTool{workDir: dir}
		done := make(chan *Result, 1)
		go func() {
			res, _ := tool.swarm(context.Background(), fake, map[string]any{
				"swarm_id":    "ctl_pause",
				"pause_after": []any{"stage1"},
				"workers": []any{
					map[string]any{"id": "stage1", "model": "m1", "initial_task": "s1"},
					map[string]any{"id": "stage2", "depends_on": []any{"stage1"}, "model": "m1", "initial_task": "s2_orig"},
				},
			}, false)
			done <- res
		}()

		r1 := fake.waitStart(t)
		cli := waitSwarmClient(t, dir, "ctl_pause")
		fake.completeRun(r1.ID, "stage1 finished")

		deadline := time.Now().Add(3 * time.Second)
		paused := false
		for time.Now().Before(deadline) {
			snap, err := cli.Status(context.Background())
			if err == nil && snap.Paused {
				paused = true
				break
			}
			time.Sleep(15 * time.Millisecond)
		}
		if !paused {
			t.Fatal("swarm did not pause after stage1")
		}

		// Redirect pending stage2 and dynamically add stage3 depending on stage2!
		if _, err := cli.Redirect(context.Background(), SwarmRedirectRequest{Target: "stage2", Task: "s2_redirected", Model: "m2"}); err != nil {
			t.Fatalf("Redirect stage2: %v", err)
		}
		if _, err := cli.Add(context.Background(), SwarmAddRequest{Workers: []map[string]any{
			{"id": "stage3", "depends_on": []any{"stage2"}, "model": "m3", "initial_task": "s3_added"},
		}}); err != nil {
			t.Fatalf("Add stage3: %v", err)
		}
		if _, err := cli.Resume(context.Background()); err != nil {
			t.Fatalf("Resume: %v", err)
		}

		r2 := fake.waitStart(t)
		if !strings.Contains(r2.Task.Task, "s2_redirected") || r2.Task.Model != "m2" {
			t.Fatalf("stage2 not redirected: %+v", r2.Task)
		}
		fake.completeRun(r2.ID, "stage2 finished")

		r3 := fake.waitStart(t)
		if !strings.Contains(r3.Task.Task, "s3_added") || !strings.Contains(r3.Task.Task, "stage2 finished") {
			t.Fatalf("stage3 missing added task or handoff: %+v", r3.Task)
		}
		fake.completeRun(r3.ID, "stage3 finished")

		res := <-done
		if !res.Success {
			t.Fatalf("swarm failed: %+v", res)
		}
		recs := parseSwarmRecords(t, res)
		if len(recs) != 3 {
			t.Fatalf("records len = %d, want 3", len(recs))
		}
	})

	t.Run("redirect_restart_and_recall_requeue_and_cascade", func(t *testing.T) {
		installDelegationGuardForTest(t)
		t.Setenv(DelegationDepthEnvVar, "0")

		dir := t.TempDir()
		fake := newControllableSwarmFake()
		tool := &SubagentTool{workDir: dir}
		done := make(chan *Result, 1)
		go func() {
			res, _ := tool.swarm(context.Background(), fake, map[string]any{
				"swarm_id":        "ctl_restart",
				"max_concurrency": 3,
				"workers": []any{
					map[string]any{"id": "wA", "model": "m1", "initial_task": "A_v1"},
					map[string]any{"id": "wB", "model": "m1", "initial_task": "B_v1"},
					map[string]any{"id": "wC", "depends_on": []any{"wB"}, "model": "m1", "initial_task": "C_v1"},
				},
			}, false)
			done <- res
		}()

		r1 := fake.waitStart(t)
		r2 := fake.waitStart(t)
		cli := waitSwarmClient(t, dir, "ctl_restart")

		// Determine which run is wA vs wB.
		wARun, wBRun := r1, r2
		if strings.Contains(r1.Task.Task, "B_v1") {
			wARun, wBRun = r2, r1
		}

		// Redirect+restart wA with new task and model.
		if _, err := cli.Redirect(context.Background(), SwarmRedirectRequest{
			Target:  "wA",
			Task:    "A_v2",
			Model:   "m2",
			Restart: true,
		}); err != nil {
			t.Fatalf("Redirect --restart wA: %v", err)
		}
		rA2 := fake.waitStart(t)
		if !strings.Contains(rA2.Task.Task, "A_v2") || rA2.Task.Model != "m2" {
			t.Fatalf("restarted wA mismatch: %+v", rA2.Task)
		}

		// Recall wB with requeue=true once, verify it relaunches without skipping wC.
		if _, err := cli.Recall(context.Background(), SwarmRecallRequest{Target: "wB", Reason: "pause and requeue", Requeue: true}); err != nil {
			t.Fatalf("Recall requeue wB: %v", err)
		}
		_ = wBRun
		rB2 := fake.waitStart(t)
		// Recall wB permanently without no_cascade -> cascades skip to wC!
		if _, err := cli.Recall(context.Background(), SwarmRecallRequest{Target: "wB", Reason: "drop branch"}); err != nil {
			t.Fatalf("Recall drop wB: %v", err)
		}
		_ = rB2
		fake.completeRun(rA2.ID, "A2 ok")

		res := <-done
		if res.Success {
			t.Fatalf("expected failure due to recalled wB, got %+v", res)
		}
		recs := parseSwarmRecords(t, res)
		if !recs[1].Recalled || recs[1].State != "recalled" {
			t.Fatalf("wB expected recalled, got %+v", recs[1])
		}
		if !recs[2].Skipped || recs[2].State != "skipped" {
			t.Fatalf("wC expected skipped on wB recall, got %+v", recs[2])
		}
		_ = wARun
	})
}

func TestSubagentTool_SwarmControl_ToolActionsAndColdResume(t *testing.T) {
	installDelegationGuardForTest(t)
	t.Setenv(DelegationDepthEnvVar, "0")
	t.Setenv("BUCKLEY_SWARM_CONTROL_DIR", t.TempDir())
	t.Setenv("BUCKLEY_OVERLAY_BACKEND", "snapshot_dir")

	dir := t.TempDir()
	if _, err := repo.Init(dir); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module example.com/ctrltest\n\ngo 1.22\n"), 0o644)
	_ = os.WriteFile(filepath.Join(dir, "a.go"), []byte("package ctrltest\nfunc A() int { return 1 }\n"), 0o644)
	_ = os.WriteFile(filepath.Join(dir, "b.go"), []byte("package ctrltest\nfunc B() int { return A() }\n"), 0o644)

	tool := &SubagentTool{workDir: dir}
	planRes, err := tool.ExecuteUserCommand(context.Background(), map[string]any{
		"action":  "swarm_plan",
		"targets": []any{"."},
		"goal":    "update A and B",
	})
	if err != nil || !planRes.Success {
		t.Fatalf("swarm_plan failed: res=%+v err=%v", planRes, err)
	}
	planEUS, _ := planRes.Data["eus"].(string)
	if !strings.Contains(planEUS, "swarm \"plan\"") {
		t.Fatalf("expected swarm_plan .eus source, got %+v", planRes.Data)
	}
	if _, cerr := pkgeusocia.CompileSwarm("plan.eus", []byte(planEUS), pkgeusocia.CompileOptions{CheckClaims: true}); cerr != nil {
		t.Fatalf("swarm_plan produced invalid .eus: %v\n%s", cerr, planEUS)
	}

	// Test cold resume from failed second worker using PrepareResumeParams + snapshot overlay.
	failFlag := filepath.Join(t.TempDir(), "fail-b")
	_ = os.WriteFile(failFlag, []byte("1"), 0o644)

	fakeScript := filepath.Join(t.TempDir(), "fake-resume.sh")
	script := fmt.Sprintf(`#!/bin/sh
set -eu
task=""
for arg in "$@"; do task="$arg"; done
if [ "${BUCKLEY_TASK_STDIN:-}" = "1" ]; then task="$(cat)"; fi
case "$task" in
  *do_a*)
    printf 'package ctrltest\nfunc A() int { return 42 }\n' > "$PWD/a.go"
    echo a_done
    ;;
  *do_b*)
    if [ -f %q ]; then
      rm -f %q
      echo transient >&2
      exit 1
    fi
    if ! grep -q "return 42" "$PWD/a.go"; then
      echo "resumed b overlay missing a.go staged change!" >&2
      exit 1
    fi
    printf 'package ctrltest\nfunc B() int { return A() + 1 }\n' > "$PWD/b.go"
    echo b_done
    ;;
esac
`, failFlag, failFlag)
	_ = os.WriteFile(fakeScript, []byte(script), 0o755)
	st := &SubagentTool{command: fakeScript, workDir: dir}
	t.Cleanup(func() { _ = st.Close() })

	firstRes, err := st.ExecuteUserCommand(context.Background(), map[string]any{
		"action":   "swarm",
		"swarm_id": "cold_resume_id",
		"overlay":  true,
		"workers": []any{
			map[string]any{"id": "a", "model": "m1", "resources": []any{"a.go"}, "allowed_tools": []any{"read_file", "edit_file"}, "initial_task": "do_a"},
			map[string]any{"id": "b", "depends_on": []any{"a"}, "model": "m1", "resources": []any{"b.go"}, "allowed_tools": []any{"read_file", "edit_file"}, "initial_task": "do_b"},
		},
	})
	if err != nil || firstRes.Success {
		t.Fatalf("expected first run failure at worker b, got res=%+v err=%v", firstRes, err)
	}

	resumeParams, err := PrepareResumeParams(dir, "cold_resume_id", nil)
	if err != nil {
		t.Fatalf("PrepareResumeParams: %v", err)
	}
	resumedRes, err := st.ExecuteUserCommand(context.Background(), resumeParams)
	if err != nil || !resumedRes.Success {
		t.Fatalf("resumed run failed: res=%+v err=%v", resumedRes, err)
	}
	aBytes, _ := os.ReadFile(filepath.Join(dir, "a.go"))
	bBytes, _ := os.ReadFile(filepath.Join(dir, "b.go"))
	if !strings.Contains(string(aBytes), "return 42") || !strings.Contains(string(bBytes), "return A() + 1") {
		t.Fatalf("promoted resumed files unexpected:\na=%s\nb=%s", aBytes, bBytes)
	}
}

func TestSwarmControl_DebouncesNonTerminalSnapshotsAndFlushesTerminal(t *testing.T) {
	dir := t.TempDir()
	ctrl := &swarmController{swarmID: "debounce_test", controlDir: dir}

	readMarker := func(step string) string {
		t.Helper()
		snap, err := ReadSwarmStateFile(filepath.Join(dir, "state.json"))
		if err != nil {
			t.Fatalf("%s: read state.json: %v", step, err)
		}
		if len(snap.Workers) == 0 {
			t.Fatalf("%s: state.json has no workers: %+v", step, snap)
		}
		return snap.Workers[0].ID
	}
	pendingMarker := func() string {
		t.Helper()
		ctrl.persistMu.Lock()
		defer ctrl.persistMu.Unlock()
		if ctrl.pendingSnapshot == nil || len(ctrl.pendingSnapshot.Workers) == 0 {
			return ""
		}
		return ctrl.pendingSnapshot.Workers[0].ID
	}
	runningSnap := func(marker string) SwarmStateSnapshot {
		return SwarmStateSnapshot{
			SwarmID:    "debounce_test",
			ControlDir: dir,
			State:      "running",
			StartedAt:  time.Now().UTC(),
			UpdatedAt:  time.Now().UTC(),
			Workers:    []swarmRecord{{ID: marker}},
		}
	}

	// First running snapshot writes through; the back-to-back second one is
	// coalesced into pendingSnapshot without touching disk.
	ctrl.writeSnapshot(runningSnap("marker-first"))
	if got := readMarker("first"); got != "marker-first" {
		t.Fatalf("after first running snapshot, disk marker = %q, want marker-first", got)
	}
	ctrl.writeSnapshot(runningSnap("marker-pending"))
	if got := readMarker("debounced"); got != "marker-first" {
		t.Fatalf("after debounced running snapshot, disk marker = %q, want marker-first (coalesced)", got)
	}
	if got := pendingMarker(); got != "marker-pending" {
		t.Fatalf("pending snapshot marker = %q, want marker-pending", got)
	}

	// Paused snapshots are urgent and flush immediately despite the interval.
	pausedSnap := runningSnap("marker-paused")
	pausedSnap.State = "paused"
	pausedSnap.Paused = true
	pausedSnap.PauseReason = "hold"
	ctrl.writeSnapshot(pausedSnap)
	if got := readMarker("paused"); got != "marker-paused" {
		t.Fatalf("after paused snapshot, disk marker = %q, want marker-paused", got)
	}
	if got := pendingMarker(); got != "" {
		t.Fatalf("after paused snapshot, pending marker = %q, want none", got)
	}

	// A running snapshot right after the paused write debounces again, then a
	// terminal snapshot (FinishedAt set) flushes immediately.
	ctrl.writeSnapshot(runningSnap("marker-after-paused"))
	if got := readMarker("after-paused-debounced"); got != "marker-paused" {
		t.Fatalf("after debounced running snapshot, disk marker = %q, want marker-paused", got)
	}
	finishedAt := time.Now().UTC()
	terminalSnap := runningSnap("marker-terminal")
	terminalSnap.State = "completed"
	terminalSnap.FinishedAt = &finishedAt
	ctrl.writeSnapshot(terminalSnap)
	if got := readMarker("terminal"); got != "marker-terminal" {
		t.Fatalf("after terminal snapshot, disk marker = %q, want marker-terminal", got)
	}
	if got := pendingMarker(); got != "" {
		t.Fatalf("after terminal snapshot, pending marker = %q, want none", got)
	}

	// A final running snapshot within the interval stays pending until close()
	// flushes it.
	ctrl.writeSnapshot(runningSnap("marker-pending-close"))
	if got := readMarker("pending-close-debounced"); got != "marker-terminal" {
		t.Fatalf("after debounced running snapshot, disk marker = %q, want marker-terminal", got)
	}
	ctrl.close()
	if got := readMarker("after-close"); got != "marker-pending-close" {
		t.Fatalf("after close(), disk marker = %q, want marker-pending-close (flushed)", got)
	}
	if got := pendingMarker(); got != "" {
		t.Fatalf("after close(), pending marker = %q, want none", got)
	}
}

func TestSwarmController_MaybeSnapshotLockedAndReuseEventsFile(t *testing.T) {
	dir := t.TempDir()
	ctrl := &swarmController{
		swarmID:    "fastpath_test",
		controlDir: dir,
		records:    []swarmRecord{{ID: "w1", State: "queued"}},
	}

	// Initial non-urgent snapshot proceeds cleanly and writes state.json.
	ctrl.mu.Lock()
	snap, ok := ctrl.maybeSnapshotLocked(false)
	ctrl.mu.Unlock()
	if !ok {
		t.Fatal("initial maybeSnapshotLocked(false) returned ok=false, want true")
	}
	ctrl.writeSnapshot(snap)

	// Mutate record inside the 100ms debounce interval; maybeSnapshotLocked
	// skips copying records and marks snapshotDirty so close() flushes it.
	ctrl.mu.Lock()
	ctrl.records[0].State = "completed"
	_, ok = ctrl.maybeSnapshotLocked(false)
	ctrl.mu.Unlock()
	if ok {
		t.Fatal("debounced maybeSnapshotLocked(false) returned ok=true, want false")
	}
	ctrl.persistMu.Lock()
	dirty := ctrl.snapshotDirty
	ctrl.persistMu.Unlock()
	if !dirty {
		t.Fatal("expected snapshotDirty=true after debounced maybeSnapshotLocked")
	}

	// Emit multiple events and verify eventsFile handle reuse.
	ctrl.emitEvent("swarm.started", "", -1, "", "started", nil)
	ctrl.persistMu.Lock()
	firstFile := ctrl.eventsFile
	ctrl.persistMu.Unlock()
	if firstFile == nil {
		t.Fatal("expected eventsFile to be opened on first emitEvent")
	}
	ctrl.emitEvent("worker.completed", "w1", 0, "run_1", "done", nil)
	ctrl.persistMu.Lock()
	secondFile := ctrl.eventsFile
	ctrl.persistMu.Unlock()
	if secondFile != firstFile {
		t.Fatal("expected subsequent emitEvent to reuse the same eventsFile handle")
	}

	ctrl.close()

	ctrl.persistMu.Lock()
	closedFile := ctrl.eventsFile
	ctrl.persistMu.Unlock()
	if closedFile != nil {
		t.Fatal("expected close() to close and clear eventsFile")
	}

	flushed, err := ReadSwarmStateFile(filepath.Join(dir, "state.json"))
	if err != nil {
		t.Fatalf("read flushed state.json: %v", err)
	}
	if len(flushed.Workers) != 1 || flushed.Workers[0].State != "completed" {
		t.Fatalf("flushed workers = %+v, want w1 state=completed", flushed.Workers)
	}

	events, nextOff, err := TailSwarmEvents(filepath.Join(dir, "events.jsonl"), 0)
	if err != nil {
		t.Fatalf("TailSwarmEvents: %v", err)
	}
	if nextOff == 0 || len(events) != 2 {
		t.Fatalf("tailed %d events (offset=%d), want 2", len(events), nextOff)
	}
	if events[0].Type != "swarm.started" || events[1].Type != "worker.completed" {
		t.Fatalf("unexpected events order: %+v", events)
	}
}

func TestSwarmControlHardening_RedirectGrantScopeDeliverPeers(t *testing.T) {
	t.Setenv("BUCKLEY_SWARM_CONTROL_DIR", t.TempDir())
	ctrl := &swarmController{
		swarmID:            "ctl_hardening",
		controlDir:         t.TempDir(),
		workers:            []swarmWorker{{id: "w1", task: "task 1"}},
		records:            []swarmRecord{{Index: 0, ID: "w1", State: "completed"}},
		launched:           make([]bool, 1),
		done:               make([]bool, 1),
		activeAttemptToken: make([]uint64, 1),
		queuedUpdates:      make([][]string, 1),
	}
	defer ctrl.close()

	ctrl.mu.Lock()
	ctrl.done[0] = true
	ctrl.mu.Unlock()

	if _, err := ctrl.Redirect(context.Background(), SwarmRedirectRequest{Target: "w1", Task: "new"}); err == nil {
		t.Fatal("expected Redirect without restart on finished worker to fail")
	}
	if _, err := ctrl.GrantScope(context.Background(), SwarmGrantScopeRequest{Target: "w1", Resources: []string{"a.go"}}); err == nil {
		t.Fatal("expected GrantScope on finished worker to fail")
	}

	ctrl.mu.Lock()
	ctrl.done[0] = false
	ctrl.launched[0] = true
	ctrl.records[0].RunID = "run-live"
	ctrl.mu.Unlock()

	if _, err := ctrl.GrantScope(context.Background(), SwarmGrantScopeRequest{Target: "w1", Resources: []string{"../escape.go"}}); err == nil {
		t.Fatal("expected GrantScope with traversal path to fail")
	}

	ctrl.coordinator = nil
	if _, err := ctrl.GrantScope(context.Background(), SwarmGrantScopeRequest{Target: "w1", Resources: []string{"pkg/a.go"}}); err == nil {
		t.Fatal("expected GrantScope with nil coordinator for live target to fail cleanly")
	}

	res := dispatchPeerWorkers(context.Background(), map[string]any{"workers": "bad"}, []swarmWorker{{id: "w1"}}, 0, []string{"p1"}, nil, false)
	if res == nil || res.Success {
		t.Fatalf("expected error on non-array workers param, got %+v", res)
	}
	emptyRes := dispatchPeerWorkers(context.Background(), map[string]any{"workers": []any{map[string]any{"id": "w1"}}}, []swarmWorker{{id: "w1"}}, 0, nil, nil, false)
	if emptyRes == nil || emptyRes.Success {
		t.Fatalf("expected error on empty peers slice, got %+v", emptyRes)
	}
}

func TestSubagentTool_SwarmProfiles(t *testing.T) {
	tool := &SubagentTool{workDir: t.TempDir()}

	allRes, err := tool.Execute(map[string]any{"action": "swarm_profiles"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !allRes.Success {
		t.Fatalf("swarm_profiles list failed: %s", allRes.Error)
	}
	profiles, ok := allRes.Data["profiles"].([]pkgeusocia.WorkerProfile)
	if !ok || len(profiles) == 0 {
		t.Fatalf("profiles = %#v, want non-empty []WorkerProfile", allRes.Data["profiles"])
	}
	if count, _ := allRes.Data["count"].(int); count != len(profiles) {
		t.Fatalf("count = %v, want %d", allRes.Data["count"], len(profiles))
	}

	aliasRes, err := tool.Execute(map[string]any{"action": "swarm_profiles", "profile": "scout"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !aliasRes.Success {
		t.Fatalf("swarm_profiles lookup failed: %s", aliasRes.Error)
	}
	prof, ok := aliasRes.Data["profile"].(pkgeusocia.WorkerProfile)
	if !ok || prof.Name != "recon" {
		t.Fatalf("profile = %#v, want recon", aliasRes.Data["profile"])
	}

	unknownRes, err := tool.Execute(map[string]any{"action": "swarm_profiles", "profile": "no-such-profile"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if unknownRes.Success || !strings.Contains(unknownRes.Error, "unknown worker profile") {
		t.Fatalf("expected unknown profile error, got %#v", unknownRes)
	}
}

func TestSubagentTool_SwarmList(t *testing.T) {
	t.Setenv("BUCKLEY_SWARM_CONTROL_DIR", t.TempDir())
	dir := t.TempDir()
	tool := &SubagentTool{workDir: dir}

	emptyRes, err := tool.Execute(map[string]any{"action": "swarm_list"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !emptyRes.Success {
		t.Fatalf("swarm_list empty failed: %s", emptyRes.Error)
	}
	if count, _ := emptyRes.Data["count"].(int); count != 0 {
		t.Fatalf("count = %v, want 0", emptyRes.Data["count"])
	}

	ctrlDir, err := SwarmControlDir(dir, "active_swarm")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(ctrlDir, 0o700); err != nil {
		t.Fatal(err)
	}
	statePayload := `{"swarm_id":"active_swarm","work_dir":"` + filepath.ToSlash(dir) + `","state":"running","workers":[{"id":"w1","index":0,"state":"running"}]}`
	if err := os.WriteFile(filepath.Join(ctrlDir, "state.json"), []byte(statePayload), 0o600); err != nil {
		t.Fatal(err)
	}
	finishedDir, err := SwarmControlDir(dir, "done_swarm")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(finishedDir, 0o700); err != nil {
		t.Fatal(err)
	}
	donePayload := `{"swarm_id":"done_swarm","work_dir":"` + filepath.ToSlash(dir) + `","state":"completed","workers":[]}`
	if err := os.WriteFile(filepath.Join(finishedDir, "state.json"), []byte(donePayload), 0o600); err != nil {
		t.Fatal(err)
	}

	activeRes, err := tool.Execute(map[string]any{"action": "swarm_list"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !activeRes.Success {
		t.Fatalf("swarm_list active failed: %s", activeRes.Error)
	}
	if count, _ := activeRes.Data["count"].(int); count != 1 {
		t.Fatalf("active count = %v, want 1", activeRes.Data["count"])
	}

	allRes, err := tool.Execute(map[string]any{"action": "swarm_list", "include_finished": true})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !allRes.Success {
		t.Fatalf("swarm_list include_finished failed: %s", allRes.Error)
	}
	if count, _ := allRes.Data["count"].(int); count != 2 {
		t.Fatalf("all count = %v, want 2", allRes.Data["count"])
	}
}
