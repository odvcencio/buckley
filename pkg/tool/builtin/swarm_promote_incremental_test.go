package builtin

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"m31labs.dev/buckley/pkg/overlay"
)

func TestCommitVerifyTimeout(t *testing.T) {
	cases := []struct {
		name      string
		explicit  float64
		staged    int
		want      time.Duration
	}{
		{name: "explicit override", explicit: 45, staged: 10, want: 45 * time.Second},
		{name: "floor 3m", explicit: 0, staged: 1, want: 3 * time.Minute},
		{name: "scales 30s per worker", explicit: 0, staged: 8, want: 4 * time.Minute},
		{name: "caps at 10m", explicit: 0, staged: 50, want: 10 * time.Minute},
		{name: "zero staged uses floor", explicit: 0, staged: 0, want: 3 * time.Minute},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := commitVerifyTimeout(tc.explicit, tc.staged); got != tc.want {
				t.Fatalf("commitVerifyTimeout(%v, %d) = %v, want %v", tc.explicit, tc.staged, got, tc.want)
			}
		})
	}
}

func TestMaybePromoteReadyWorker_DisjointAndDependencies(t *testing.T) {
	workDir := t.TempDir()
	baseA := []byte("package a\n")
	baseB := []byte("package b\n")
	if err := os.WriteFile(filepath.Join(workDir, "a.txt"), baseA, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workDir, "b.txt"), baseB, 0o644); err != nil {
		t.Fatal(err)
	}

	reconciler, err := overlay.NewReconciler(workDir)
	if err != nil {
		t.Fatal(err)
	}
	if err := reconciler.StageWithDeps("run-a", nil, overlay.BackendBwrapDirs, []overlay.FileChange{{
		RelPath:    "a.txt",
		Base:       baseA,
		BaseExists: true,
		BaseMode:   0o644,
		After:      []byte("package a\n// updated\n"),
		AfterMode:  0o644,
	}}); err != nil {
		t.Fatal(err)
	}
	if err := reconciler.StageWithDeps("run-b", []string{"run-a"}, overlay.BackendBwrapDirs, []overlay.FileChange{{
		RelPath:    "b.txt",
		Base:       baseB,
		BaseExists: true,
		BaseMode:   0o644,
		After:      []byte("package b\n// dep updated\n"),
		AfterMode:  0o644,
	}}); err != nil {
		t.Fatal(err)
	}

	workers := []swarmWorker{
		{id: "w_a", resources: []string{"a.txt"}, allowedTools: []string{"edit_file"}},
		{id: "w_b", resources: []string{"b.txt"}, allowedTools: []string{"edit_file"}},
		{id: "w_overlap", resources: []string{"c.txt"}, allowedTools: []string{"edit_file"}},
	}
	n := len(workers)
	ctrl := &swarmController{
		swarmID:    "sw_inc",
		workDir:    workDir,
		workers:    workers,
		records:    make([]swarmRecord, n),
		depIndices: [][]int{nil, {0}, nil},
		launched:   make([]bool, n),
		done:       make([]bool, n),
		succeeded:  make([]bool, n),
		failed:     make([]bool, n),
		recalled:   make([]bool, n),
		attempts:   make([]int, n),
	}
	ctrl.records[0].RunID = "run-a"
	ctrl.records[1].RunID = "run-b"
	ctrl.records[2].RunID = "run-c"
	ctrl.done[0], ctrl.succeeded[0] = true, true
	ctrl.done[1], ctrl.succeeded[1] = true, true
	// w_b depends on w_a (still unpromoted but done+succeeded), w_overlap is still running on c.txt.

	batch := &swarmOverlayBatch{reconciler: reconciler}

	// w_a is disjoint from running w_overlap and has no deps: promotes immediately.
	receipt := maybePromoteReadyWorker(context.Background(), workDir, ctrl, batch, nil, false, "", "", 0, nil)
	if !ctrl.records[0].Promoted {
		t.Fatal("expected w_a to be promoted immediately")
	}
	if receipt == nil || len(receipt.PromotedFiles) != 1 || receipt.PromotedFiles[0] != "a.txt" {
		t.Fatalf("unexpected receipt after w_a promotion: %+v", receipt)
	}
	gotA, err := os.ReadFile(filepath.Join(workDir, "a.txt"))
	if err != nil || string(gotA) != "package a\n// updated\n" {
		t.Fatalf("a.txt = %q (err=%v), want updated content", gotA, err)
	}

	// Overlap test: mark w_a unpromoted and make w_overlap share a.txt while running.
	ctrl.records[0].Promoted = false
	ctrl.workers[2].resources = []string{"a.txt"}
	if err := reconciler.StageWithDeps("run-a", nil, overlay.BackendBwrapDirs, []overlay.FileChange{{
		RelPath: "a.txt", Base: baseA, BaseExists: true, BaseMode: 0o644, After: []byte("second\n"), AfterMode: 0o644,
	}}); err != nil {
		t.Fatal(err)
	}
	maybePromoteReadyWorker(context.Background(), workDir, ctrl, batch, nil, false, "", "", 0, receipt)
	if ctrl.records[0].Promoted {
		t.Fatal("expected w_a to wait while overlapping w_overlap is still running")
	}

	// Dependency test: make w_a not succeeded, verify w_b waits.
	ctrl.succeeded[0] = false
	maybePromoteReadyWorker(context.Background(), workDir, ctrl, batch, nil, false, "", "", 1, receipt)
	if ctrl.records[1].Promoted {
		t.Fatal("expected w_b to wait while dependency w_a has not succeeded")
	}
}
