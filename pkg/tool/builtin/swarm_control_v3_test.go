package builtin

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"m31labs.dev/buckley/pkg/overlay"
	"m31labs.dev/buckley/pkg/scratch"
)

func shortControlDirForTest(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "bswctl-")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

func TestSubagentTool_SwarmControlV3_ScratchDiffGrantWait(t *testing.T) {
	workDir := t.TempDir()
	srcPath := filepath.Join(workDir, "alpha.go")
	baseSrc := []byte("package sample\n\nfunc Alpha() int { return 1 }\n")
	if err := os.WriteFile(srcPath, baseSrc, 0o644); err != nil {
		t.Fatal(err)
	}
	rec, err := overlay.NewReconciler(workDir)
	if err != nil {
		t.Fatalf("NewReconciler: %v", err)
	}
	batch := &swarmOverlayBatch{reconciler: rec}
	afterSrc := []byte("package sample\n\nfunc Alpha() int { return 2 }\nfunc Beta() int { return 3 }\n")
	if err := rec.Stage("run-w1", overlay.BackendSnapshotDir, []overlay.FileChange{{
		RelPath:    "alpha.go",
		Base:       baseSrc,
		BaseExists: true,
		BaseMode:   0o644,
		After:      afterSrc,
		AfterMode:  0o644,
	}}); err != nil {
		t.Fatalf("Stage: %v", err)
	}

	ctrlDir := shortControlDirForTest(t)
	waitCtx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	workers := []swarmWorker{
		{index: 0, id: "w1", model: "m1", resources: []string{"alpha.go"}, task: "edit alpha"},
	}
	ctrl, err := newSwarmController(
		"swarm_v3_test",
		workDir,
		ctrlDir,
		nil,
		batch,
		waitCtx,
		cancel,
		nil,
		map[string]any{},
		swarmDefaults{},
		true, true, true, false,
		0, "", "", swarmElasticConfig{MaxConcurrency: 2},
		false, false, "all", nil,
		workers, nil,
	)
	if err != nil {
		t.Fatalf("newSwarmController: %v", err)
	}
	t.Cleanup(ctrl.close)

	ctrl.mu.Lock()
	ctrl.records[0].RunID = "run-w1"
	snap := ctrl.snapshotLocked()
	ctrl.mu.Unlock()
	if snap.ScratchBackend != "corkscrewdb" {
		t.Fatalf("ScratchBackend = %q, want corkscrewdb", snap.ScratchBackend)
	}

	cli, err := NewSwarmControlClientFromSocket(ctrl.socketPath)
	if err != nil {
		t.Fatalf("NewSwarmControlClientFromSocket: %v", err)
	}

	ctx, ctxCancel := context.WithTimeout(context.Background(), 5*time.Second)
	t.Cleanup(ctxCancel)

	putRes, err := cli.ScratchPut(ctx, scratch.Entry{
		WorkerID: "w1",
		Kind:     "finding",
		Symbol:   "Beta",
		File:     "alpha.go",
		Text:     "added Beta helper alongside Alpha",
	})
	if err != nil {
		t.Fatalf("ScratchPut: %v", err)
	}
	if putRes.Backend != "corkscrewdb" || putRes.Entry.ID == "" {
		t.Fatalf("unexpected ScratchPut result: %+v", putRes)
	}

	queryRes, err := cli.ScratchQuery(ctx, scratch.QueryOptions{
		Query: "Beta helper",
		Kind:  "finding",
	})
	if err != nil {
		t.Fatalf("ScratchQuery: %v", err)
	}
	if queryRes.Count == 0 || len(queryRes.Hits) == 0 || !strings.Contains(queryRes.Hits[0].Entry.Text, "Beta helper") {
		t.Fatalf("unexpected ScratchQuery result: %+v", queryRes)
	}

	diffRes, err := cli.Diff(ctx, "w1")
	if err != nil {
		t.Fatalf("Diff: %v", err)
	}
	if !strings.Contains(diffRes.Diff, "func Beta() int") || len(diffRes.Files) != 1 || diffRes.Files[0] != "alpha.go" {
		t.Fatalf("unexpected Diff result: %+v", diffRes)
	}

	waitDone := make(chan SwarmWaitUntilResult, 1)
	waitErr := make(chan error, 1)
	go func() {
		res, werr := cli.WaitUntil(ctx, []string{"worker.needs_scope"})
		if werr != nil {
			waitErr <- werr
			return
		}
		waitDone <- res
	}()
	time.Sleep(30 * time.Millisecond)

	sigRes, err := cli.WorkerSignal(ctx, SwarmWorkerSignalRequest{
		WorkerID:  "w1",
		Action:    "expand_scope",
		Message:   "need beta.go",
		Resources: []string{"beta.go"},
	})
	if err != nil || !sigRes.Success {
		t.Fatalf("WorkerSignal: %+v, err=%v", sigRes, err)
	}

	select {
	case werr := <-waitErr:
		t.Fatalf("WaitUntil error: %v", werr)
	case wres := <-waitDone:
		if !wres.Matched || wres.Event == nil || wres.Event.Type != "worker.needs_scope" {
			t.Fatalf("unexpected WaitUntil result: %+v", wres)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for WaitUntil")
	}

	grantRes, err := cli.GrantScope(ctx, SwarmGrantScopeRequest{
		Target:    "w1",
		Resources: []string{"beta.go"},
		Message:   "approved",
	})
	if err != nil || !grantRes.Success || len(grantRes.Added) != 1 || grantRes.Added[0] != "beta.go" {
		t.Fatalf("GrantScope: %+v, err=%v", grantRes, err)
	}
	ctrl.mu.Lock()
	gotRes := append([]string(nil), ctrl.workers[0].resources...)
	ctrl.mu.Unlock()
	if len(gotRes) != 2 || gotRes[1] != "beta.go" {
		t.Fatalf("workers[0].resources = %v, want [alpha.go beta.go]", gotRes)
	}

	if err := ctrl.SetScratchDisabled(true); err != nil {
		t.Fatalf("SetScratchDisabled: %v", err)
	}
	disabledPut, err := cli.ScratchPut(ctx, scratch.Entry{Text: "should be noop"})
	if err != nil || disabledPut.Backend != "disabled" {
		t.Fatalf("disabled ScratchPut = %+v, err=%v", disabledPut, err)
	}
}

func TestSwarmController_SharedExternalScratchAcrossSwarms(t *testing.T) {
	t.Setenv("BUCKLEY_SCRATCH_DISABLED", "")
	t.Setenv("BUCKLEY_SCRATCH", "")

	workDir := t.TempDir()
	sharedScratchDir := filepath.Join(t.TempDir(), "shared-scratch")
	sharedNamespace := "run_pipeline_shared_1"

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	ctrlDir1 := shortControlDirForTest(t)
	ctrl1, err := newSwarmController(
		"sw_stage_1", workDir, ctrlDir1, nil, nil, ctx, cancel, nil,
		map[string]any{
			"scratch_dir":       sharedScratchDir,
			"scratch_namespace": sharedNamespace,
		},
		swarmDefaults{}, false, false, false, false,
		0, "", "", swarmElasticConfig{MaxConcurrency: 1}, false, false, "all", nil,
		[]swarmWorker{{index: 0, id: "scout", model: "m1", task: "recon pkg/eusocia"}},
		nil,
	)
	if err != nil {
		t.Fatalf("newSwarmController 1: %v", err)
	}
	if _, err := ctrl1.ScratchPut(ctx, scratch.Entry{
		WorkerID: "scout",
		Kind:     "recon",
		File:     "pkg/eusocia/dialect.go",
		Text:     "BuckleyDialect registers swarm and worker schema attributes.",
	}); err != nil {
		ctrl1.close()
		t.Fatalf("ScratchPut stage 1: %v", err)
	}
	ctrl1.mu.Lock()
	now := time.Now().UTC()
	ctrl1.finishedAt = &now
	ctrl1.mu.Unlock()
	ctrl1.close()

	sharedDBPath := filepath.Join(sharedScratchDir, "scratch.csdb")
	if _, err := os.Stat(sharedDBPath); err != nil {
		t.Fatalf("expected external shared scratch DB to remain after clean stage 1 close: %v", err)
	}

	ctrlDir2 := shortControlDirForTest(t)
	ctrl2, err := newSwarmController(
		"sw_stage_2", workDir, ctrlDir2, nil, nil, ctx, cancel, nil,
		map[string]any{
			"scratch_dir":       sharedScratchDir,
			"scratch_namespace": sharedNamespace,
		},
		swarmDefaults{}, false, false, false, false,
		0, "", "", swarmElasticConfig{MaxConcurrency: 1}, false, false, "all", nil,
		[]swarmWorker{{index: 0, id: "planner", model: "m1", task: "plan eusocia wave for pkg/eusocia"}},
		nil,
	)
	if err != nil {
		t.Fatalf("newSwarmController 2: %v", err)
	}
	qRes, err := ctrl2.ScratchQuery(ctx, scratch.QueryOptions{
		Query: "BuckleyDialect schema",
		Kind:  "recon",
	})
	if err != nil {
		ctrl2.close()
		t.Fatalf("ScratchQuery stage 2: %v", err)
	}
	if qRes.Count == 0 || len(qRes.Hits) == 0 || !strings.Contains(qRes.Hits[0].Entry.Text, "BuckleyDialect") {
		ctrl2.close()
		t.Fatalf("expected stage 1 recon entry in stage 2 query, got %+v", qRes)
	}

	hyd := buildScratchHydrationBlock(ctx, ctrl2.scratchStore, ctrl2.scratchNamespace(), "planner", "plan BuckleyDialect dialect", []string{"pkg/eusocia/dialect.go"}, 4096)
	if !strings.Contains(hyd, "BuckleyDialect registers swarm and worker schema attributes.") {
		ctrl2.close()
		t.Fatalf("expected stage 1 note in stage 2 hydration block, got %q", hyd)
	}

	ctrl2.mu.Lock()
	now2 := time.Now().UTC()
	ctrl2.finishedAt = &now2
	ctrl2.mu.Unlock()
	ctrl2.close()

	if _, err := os.Stat(sharedDBPath); err != nil {
		t.Fatalf("expected external shared scratch DB to remain after clean stage 2 close: %v", err)
	}
}
