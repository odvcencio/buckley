package overlay

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const reconcileCalcBase = `package calc

func FuncA() int {
	return 1
}

func FuncB() int {
	return 2
}

func FuncC() int {
	return 3
}
`

func reconcileTestWrite(t *testing.T, workDir, rel, content string) {
	t.Helper()
	p := filepath.Join(workDir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func reconcileTestRead(t *testing.T, workDir, rel string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(workDir, filepath.FromSlash(rel)))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func reconcileTestChange(rel, base, after string) FileChange {
	return FileChange{
		RelPath:    rel,
		Base:       []byte(base),
		BaseExists: true,
		BaseMode:   0o644,
		After:      []byte(after),
		AfterMode:  0o644,
	}
}

func reconcileContains(list []string, want string) bool {
	for _, s := range list {
		if s == want {
			return true
		}
	}
	return false
}

func reconcileTestSetup(t *testing.T, content string) (string, *Reconciler) {
	t.Helper()
	workDir := t.TempDir()
	reconcileTestWrite(t, workDir, "calc.go", content)
	r, err := NewReconciler(workDir)
	if err != nil {
		t.Fatal(err)
	}
	return workDir, r
}

func TestReconciler_DisjointFilesPromoteAtomically(t *testing.T) {
	workDir := t.TempDir()
	calcAfter := strings.Replace(reconcileCalcBase, "return 1", "return 11", 1)
	otherBase := "package calc\n\nfunc Other() int {\n\treturn 5\n}\n"
	otherAfter := strings.Replace(otherBase, "return 5", "return 55", 1)
	reconcileTestWrite(t, workDir, "calc.go", reconcileCalcBase)
	reconcileTestWrite(t, workDir, "other.go", otherBase)

	r, err := NewReconciler(workDir)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.Stage("worker-1", BackendSnapshotDir, []FileChange{reconcileTestChange("calc.go", reconcileCalcBase, calcAfter)}); err != nil {
		t.Fatal(err)
	}
	if err := r.Stage("worker-2", BackendSnapshotDir, []FileChange{reconcileTestChange("other.go", otherBase, otherAfter)}); err != nil {
		t.Fatal(err)
	}
	if got := r.StagedWorkerCount(); got != 2 {
		t.Fatalf("StagedWorkerCount = %d, want 2", got)
	}

	receipt, err := r.CommitBatch(context.Background(), nil)
	if err != nil {
		t.Fatalf("CommitBatch: %v", err)
	}
	if !reconcileContains(receipt.PromotedFiles, "calc.go") || !reconcileContains(receipt.PromotedFiles, "other.go") {
		t.Fatalf("PromotedFiles = %v, want calc.go and other.go", receipt.PromotedFiles)
	}
	if got := reconcileTestRead(t, workDir, "calc.go"); !strings.Contains(got, "return 11") {
		t.Fatalf("calc.go = %q, want worker edit", got)
	}
	if got := reconcileTestRead(t, workDir, "other.go"); !strings.Contains(got, "return 55") {
		t.Fatalf("other.go = %q, want worker edit", got)
	}
}

func TestReconciler_SameFileDisjointDeclsMergeCleanly(t *testing.T) {
	workDir, r := reconcileTestSetup(t, reconcileCalcBase)

	afterA := strings.Replace(reconcileCalcBase, "return 1", "return 11", 1)
	afterB := strings.Replace(reconcileCalcBase, "return 2", "return 22", 1)
	if err := r.Stage("worker-1", BackendSnapshotDir, []FileChange{reconcileTestChange("calc.go", reconcileCalcBase, afterA)}); err != nil {
		t.Fatal(err)
	}
	if err := r.Stage("worker-2", BackendSnapshotDir, []FileChange{reconcileTestChange("calc.go", reconcileCalcBase, afterB)}); err != nil {
		t.Fatal(err)
	}

	receipt, err := r.CommitBatch(context.Background(), nil)
	if err != nil {
		t.Fatalf("CommitBatch: %v", err)
	}
	if !reconcileContains(receipt.MergedFiles, "calc.go") {
		t.Fatalf("MergedFiles = %v, want calc.go", receipt.MergedFiles)
	}
	if !reconcileContains(receipt.PromotedFiles, "calc.go") {
		t.Fatalf("PromotedFiles = %v, want calc.go", receipt.PromotedFiles)
	}
	got := reconcileTestRead(t, workDir, "calc.go")
	if !strings.Contains(got, "return 11") || !strings.Contains(got, "return 22") || !strings.Contains(got, "return 3") {
		t.Fatalf("calc.go = %q, want both worker edits and untouched FuncC", got)
	}
}

func TestReconciler_SameDeclConflictFailsClosedWithPatch(t *testing.T) {
	workDir, r := reconcileTestSetup(t, reconcileCalcBase)

	afterA := strings.Replace(reconcileCalcBase, "return 1", "return 100", 1)
	afterB := strings.Replace(reconcileCalcBase, "return 1", "return 200", 1)
	if err := r.Stage("worker-1", BackendSnapshotDir, []FileChange{reconcileTestChange("calc.go", reconcileCalcBase, afterA)}); err != nil {
		t.Fatal(err)
	}
	if err := r.Stage("worker-2", BackendSnapshotDir, []FileChange{reconcileTestChange("calc.go", reconcileCalcBase, afterB)}); err != nil {
		t.Fatal(err)
	}

	receipt, err := r.CommitBatch(context.Background(), nil)
	if err == nil {
		t.Fatalf("CommitBatch succeeded, want conflict error; receipt=%+v", receipt)
	}
	if !reconcileContains(receipt.ConflictFiles, "calc.go") {
		t.Fatalf("ConflictFiles = %v, want calc.go", receipt.ConflictFiles)
	}
	if receipt.Patch == "" || !strings.Contains(receipt.Patch, "calc.go") {
		t.Fatalf("Patch = %q, want patch mentioning calc.go", receipt.Patch)
	}
	if len(receipt.PromotedFiles) != 0 {
		t.Fatalf("PromotedFiles = %v, want none on conflict", receipt.PromotedFiles)
	}
	if got := reconcileTestRead(t, workDir, "calc.go"); got != reconcileCalcBase {
		t.Fatalf("calc.go = %q, want untouched base %q", got, reconcileCalcBase)
	}
}

func TestReconciler_LiveDiskDriftMergesOrFailsClosed(t *testing.T) {
	t.Run("disjoint external edit merges cleanly", func(t *testing.T) {
		workDir, r := reconcileTestSetup(t, reconcileCalcBase)

		afterA := strings.Replace(reconcileCalcBase, "return 1", "return 11", 1)
		if err := r.Stage("worker-1", BackendSnapshotDir, []FileChange{reconcileTestChange("calc.go", reconcileCalcBase, afterA)}); err != nil {
			t.Fatal(err)
		}
		external := strings.Replace(reconcileCalcBase, "return 3", "return 33", 1)
		reconcileTestWrite(t, workDir, "calc.go", external)

		receipt, err := r.CommitBatch(context.Background(), nil)
		if err != nil {
			t.Fatalf("CommitBatch: %v", err)
		}
		if !reconcileContains(receipt.MergedFiles, "calc.go") {
			t.Fatalf("MergedFiles = %v, want calc.go", receipt.MergedFiles)
		}
		got := reconcileTestRead(t, workDir, "calc.go")
		if !strings.Contains(got, "return 11") || !strings.Contains(got, "return 33") {
			t.Fatalf("calc.go = %q, want worker FuncA edit and external FuncC edit", got)
		}
	})

	t.Run("same decl external edit fails closed", func(t *testing.T) {
		workDir, r := reconcileTestSetup(t, reconcileCalcBase)

		afterA := strings.Replace(reconcileCalcBase, "return 1", "return 100", 1)
		if err := r.Stage("worker-1", BackendSnapshotDir, []FileChange{reconcileTestChange("calc.go", reconcileCalcBase, afterA)}); err != nil {
			t.Fatal(err)
		}
		external := strings.Replace(reconcileCalcBase, "return 1", "return 999", 1)
		reconcileTestWrite(t, workDir, "calc.go", external)

		receipt, err := r.CommitBatch(context.Background(), nil)
		if err == nil {
			t.Fatalf("CommitBatch succeeded, want drift conflict; receipt=%+v", receipt)
		}
		if !reconcileContains(receipt.ConflictFiles, "calc.go") {
			t.Fatalf("ConflictFiles = %v, want calc.go", receipt.ConflictFiles)
		}
		if receipt.Patch == "" {
			t.Fatal("Patch empty, want patch on drift conflict")
		}
		if got := reconcileTestRead(t, workDir, "calc.go"); got != external {
			t.Fatalf("calc.go = %q, want untouched external edit %q", got, external)
		}
	})
}

func TestReconciler_CombinedVerificationGateBlocksBrokenCombination(t *testing.T) {
	forceSnapshotBackend = true
	t.Cleanup(func() { forceSnapshotBackend = false })

	workDir, r := reconcileTestSetup(t, reconcileCalcBase)

	afterA := strings.Replace(reconcileCalcBase, "return 1", "return 11", 1)
	afterB := strings.Replace(reconcileCalcBase, "return 2", "return 22", 1)
	if err := r.Stage("worker-1", BackendSnapshotDir, []FileChange{reconcileTestChange("calc.go", reconcileCalcBase, afterA)}); err != nil {
		t.Fatal(err)
	}
	if err := r.Stage("worker-2", BackendSnapshotDir, []FileChange{reconcileTestChange("calc.go", reconcileCalcBase, afterB)}); err != nil {
		t.Fatal(err)
	}

	called := false
	verifyFn := func(ctx context.Context, combined *Session, delta StructuralDelta) error {
		called = true
		if combined == nil {
			return errors.New("nil combined session")
		}
		return errors.New("broken combination")
	}

	receipt, err := r.CommitBatch(context.Background(), verifyFn)
	if err == nil {
		t.Fatalf("CommitBatch succeeded, want verification failure; receipt=%+v", receipt)
	}
	if !strings.Contains(err.Error(), "combined overlay verification failed") {
		t.Fatalf("error = %v, want combined overlay verification failed", err)
	}
	if !called {
		t.Fatal("verifyFn was not called")
	}
	if receipt.Patch == "" || !strings.Contains(receipt.Patch, "calc.go") {
		t.Fatalf("Patch = %q, want patch mentioning calc.go", receipt.Patch)
	}
	if len(receipt.PromotedFiles) != 0 {
		t.Fatalf("PromotedFiles = %v, want none on verification failure", receipt.PromotedFiles)
	}
	if got := reconcileTestRead(t, workDir, "calc.go"); got != reconcileCalcBase {
		t.Fatalf("calc.go = %q, want untouched base %q", got, reconcileCalcBase)
	}
}

func TestReconciler_DAGLinearFastForward(t *testing.T) {
	forceSnapshotBackend = true
	t.Cleanup(func() { forceSnapshotBackend = false })

	contains := func(list []string, want string) bool {
		for _, v := range list {
			if v == want {
				return true
			}
		}
		return false
	}

	stageLinear := func(t *testing.T, r *Reconciler) (string, string) {
		t.Helper()
		afterA := strings.Replace(reconcileCalcBase, "return 1", "return 100", 1)
		afterB := strings.Replace(afterA, "return 100", "return 200", 1)
		if err := r.StageWithDeps("A", nil, BackendSnapshotDir, []FileChange{reconcileTestChange("calc.go", reconcileCalcBase, afterA)}); err != nil {
			t.Fatal(err)
		}
		if err := r.StageWithDeps("B", []string{"A"}, BackendSnapshotDir, []FileChange{reconcileTestChange("calc.go", afterA, afterB)}); err != nil {
			t.Fatal(err)
		}
		return afterA, afterB
	}

	t.Run("clean", func(t *testing.T) {
		workDir, r := reconcileTestSetup(t, reconcileCalcBase)
		_, afterB := stageLinear(t, r)

		receipt, err := r.CommitBatch(context.Background(), nil)
		if err != nil {
			t.Fatalf("CommitBatch err = %v, receipt=%+v; want clean fast-forward", err, receipt)
		}
		if got := reconcileTestRead(t, workDir, "calc.go"); got != afterB {
			t.Fatalf("calc.go = %q, want B output %q", got, afterB)
		}
		if !contains(receipt.PromotedFiles, "calc.go") {
			t.Fatalf("PromotedFiles = %v, want calc.go", receipt.PromotedFiles)
		}
		if len(receipt.ConflictFiles) != 0 {
			t.Fatalf("ConflictFiles = %v, want none", receipt.ConflictFiles)
		}
	})

	t.Run("drift against original base", func(t *testing.T) {
		workDir, r := reconcileTestSetup(t, reconcileCalcBase)
		stageLinear(t, r)

		external := strings.Replace(reconcileCalcBase, "return 1", "return 999", 1)
		reconcileTestWrite(t, workDir, "calc.go", external)

		receipt, err := r.CommitBatch(context.Background(), nil)
		if err == nil {
			t.Fatalf("CommitBatch succeeded, want drift conflict; receipt=%+v", receipt)
		}
		if !contains(receipt.ConflictFiles, "calc.go") {
			t.Fatalf("ConflictFiles = %v, want calc.go", receipt.ConflictFiles)
		}
		if got := reconcileTestRead(t, workDir, "calc.go"); got != external {
			t.Fatalf("calc.go = %q, want untouched external edit %q", got, external)
		}
	})
}

func TestReconciler_DAGDiamondThreeWayMerge(t *testing.T) {
	forceSnapshotBackend = true
	t.Cleanup(func() { forceSnapshotBackend = false })

	contains := func(list []string, want string) bool {
		for _, v := range list {
			if v == want {
				return true
			}
		}
		return false
	}

	workDir, r := reconcileTestSetup(t, reconcileCalcBase)

	afterA := reconcileCalcBase + "\nfunc X() int {\n\treturn 3\n}\n"
	afterB := strings.Replace(afterA, "return 3", "return 33", 1)
	afterC := strings.Replace(afterA, "return 2", "return 22", 1)

	if err := r.StageWithDeps("A", nil, BackendSnapshotDir, []FileChange{reconcileTestChange("calc.go", reconcileCalcBase, afterA)}); err != nil {
		t.Fatal(err)
	}
	if err := r.StageWithDeps("B", []string{"A"}, BackendSnapshotDir, []FileChange{reconcileTestChange("calc.go", afterA, afterB)}); err != nil {
		t.Fatal(err)
	}
	if err := r.StageWithDeps("C", []string{"A"}, BackendSnapshotDir, []FileChange{reconcileTestChange("calc.go", afterA, afterC)}); err != nil {
		t.Fatal(err)
	}

	receipt, err := r.CommitBatch(context.Background(), nil)
	if err != nil {
		t.Fatalf("CommitBatch err = %v, receipt=%+v; want clean diamond merge", err, receipt)
	}
	if len(receipt.ConflictFiles) != 0 {
		t.Fatalf("ConflictFiles = %v, want none", receipt.ConflictFiles)
	}
	if !contains(receipt.MergedFiles, "calc.go") {
		t.Fatalf("MergedFiles = %v, want calc.go merged", receipt.MergedFiles)
	}
	got := reconcileTestRead(t, workDir, "calc.go")
	if !strings.Contains(got, "func X()") {
		t.Fatalf("calc.go = %q, want func X from A", got)
	}
	if !strings.Contains(got, "return 33") {
		t.Fatalf("calc.go = %q, want B edit return 33", got)
	}
	if !strings.Contains(got, "return 22") {
		t.Fatalf("calc.go = %q, want C edit return 22", got)
	}
}

func TestReconciler_DAGFanInSeed(t *testing.T) {
	t.Run("empty", func(t *testing.T) {
		_, r := reconcileTestSetup(t, reconcileCalcBase)
		out, err := r.SeedChangesForWorkers(nil)
		if err != nil {
			t.Fatalf("SeedChangesForWorkers(nil) err = %v, want nil", err)
		}
		if out != nil {
			t.Fatalf("SeedChangesForWorkers(nil) = %v, want nil", out)
		}
	})

	t.Run("combined sorted", func(t *testing.T) {
		_, r := reconcileTestSetup(t, reconcileCalcBase)

		afterA := reconcileCalcBase + "\nfunc X() int {\n\treturn 3\n}\n"
		afterB := strings.Replace(afterA, "return 3", "return 33", 1)
		afterC := strings.Replace(afterA, "return 2", "return 22", 1)

		aaaBase := "package calc\n\nfunc Aaa() int {\n\treturn 1\n}\n"
		aaaAfterA := strings.Replace(aaaBase, "return 1", "return 10", 1)
		aaaAfterB := strings.Replace(aaaAfterA, "return 10", "return 11", 1)

		if err := r.StageWithDeps("A", nil, BackendSnapshotDir, []FileChange{
			reconcileTestChange("calc.go", reconcileCalcBase, afterA),
			reconcileTestChange("aaa.go", aaaBase, aaaAfterA),
		}); err != nil {
			t.Fatal(err)
		}
		if err := r.StageWithDeps("B", []string{"A"}, BackendSnapshotDir, []FileChange{
			reconcileTestChange("calc.go", afterA, afterB),
			reconcileTestChange("aaa.go", aaaAfterA, aaaAfterB),
		}); err != nil {
			t.Fatal(err)
		}
		if err := r.StageWithDeps("C", []string{"A"}, BackendSnapshotDir, []FileChange{
			reconcileTestChange("calc.go", afterA, afterC),
		}); err != nil {
			t.Fatal(err)
		}

		out, err := r.SeedChangesForWorkers([]string{"B", "C"})
		if err != nil {
			t.Fatalf("SeedChangesForWorkers err = %v, want combined A+B+C", err)
		}
		if len(out) != 2 {
			t.Fatalf("SeedChangesForWorkers len = %d, want 2 (%+v)", len(out), out)
		}
		for i := 1; i < len(out); i++ {
			if out[i-1].RelPath >= out[i].RelPath {
				t.Fatalf("SeedChangesForWorkers not sorted: %q >= %q", out[i-1].RelPath, out[i].RelPath)
			}
		}
		if out[0].RelPath != "aaa.go" || out[1].RelPath != "calc.go" {
			t.Fatalf("SeedChangesForWorkers paths = %q, %q; want aaa.go, calc.go", out[0].RelPath, out[1].RelPath)
		}
		if string(out[0].Base) != aaaBase {
			t.Fatalf("aaa.go Base = %q, want original A base %q", out[0].Base, aaaBase)
		}
		if string(out[0].After) != aaaAfterB {
			t.Fatalf("aaa.go After = %q, want B fast-forward %q", out[0].After, aaaAfterB)
		}
		if string(out[1].Base) != reconcileCalcBase {
			t.Fatalf("calc.go Base = %q, want original A base %q", out[1].Base, reconcileCalcBase)
		}
		calcAfter := string(out[1].After)
		if !strings.Contains(calcAfter, "return 33") {
			t.Fatalf("calc.go After = %q, want B edit return 33", calcAfter)
		}
		if !strings.Contains(calcAfter, "return 22") {
			t.Fatalf("calc.go After = %q, want C edit return 22", calcAfter)
		}
		if !strings.Contains(calcAfter, "func X()") {
			t.Fatalf("calc.go After = %q, want func X from A", calcAfter)
		}
	})

	t.Run("conflicting upstream siblings", func(t *testing.T) {
		_, r := reconcileTestSetup(t, reconcileCalcBase)

		afterA := strings.Replace(reconcileCalcBase, "return 1", "return 100", 1)
		afterB := strings.Replace(afterA, "return 100", "return 200", 1)
		afterC := strings.Replace(afterA, "return 100", "return 300", 1)

		if err := r.StageWithDeps("A", nil, BackendSnapshotDir, []FileChange{reconcileTestChange("calc.go", reconcileCalcBase, afterA)}); err != nil {
			t.Fatal(err)
		}
		if err := r.StageWithDeps("B", []string{"A"}, BackendSnapshotDir, []FileChange{reconcileTestChange("calc.go", afterA, afterB)}); err != nil {
			t.Fatal(err)
		}
		if err := r.StageWithDeps("C", []string{"A"}, BackendSnapshotDir, []FileChange{reconcileTestChange("calc.go", afterA, afterC)}); err != nil {
			t.Fatal(err)
		}

		out, err := r.SeedChangesForWorkers([]string{"B", "C"})
		if err == nil {
			t.Fatalf("SeedChangesForWorkers succeeded (%+v), want conflicting upstream error", out)
		}
		if out != nil {
			t.Fatalf("SeedChangesForWorkers = %v, want nil on conflict", out)
		}
		if !strings.Contains(err.Error(), "conflicting upstream changes") {
			t.Fatalf("error = %v, want conflicting upstream changes", err)
		}
		if !strings.Contains(err.Error(), "calc.go") {
			t.Fatalf("error = %v, want mentioning calc.go", err)
		}
	})
}

func TestReconciler_DiscardWorker(t *testing.T) {
	forceSnapshotBackend = true
	t.Cleanup(func() { forceSnapshotBackend = false })

	workDir, r := reconcileTestSetup(t, reconcileCalcBase)
	after1 := strings.Replace(reconcileCalcBase, "return 1", "return 10", 1)
	after2 := strings.Replace(reconcileCalcBase, "return 2", "return 20", 1)
	if err := r.Stage("worker-1", BackendSnapshotDir, []FileChange{reconcileTestChange("calc.go", reconcileCalcBase, after1)}); err != nil {
		t.Fatal(err)
	}
	if err := r.Stage("worker-2", BackendSnapshotDir, []FileChange{reconcileTestChange("calc.go", reconcileCalcBase, after2)}); err != nil {
		t.Fatal(err)
	}
	if r.StagedWorkerCount() != 2 {
		t.Fatalf("StagedWorkerCount = %d, want 2", r.StagedWorkerCount())
	}
	if !r.DiscardWorker("worker-1") {
		t.Fatal("DiscardWorker(worker-1) = false, want true")
	}
	if r.DiscardWorker("worker-1") {
		t.Fatal("second DiscardWorker(worker-1) = true, want false")
	}
	if r.StagedWorkerCount() != 1 {
		t.Fatalf("StagedWorkerCount after discard = %d, want 1", r.StagedWorkerCount())
	}
	receipt, err := r.CommitBatch(context.Background(), nil)
	if err != nil {
		t.Fatalf("CommitBatch: %v (receipt=%+v)", err, receipt)
	}
	if got := reconcileTestRead(t, workDir, "calc.go"); got != after2 {
		t.Fatalf("calc.go = %q, want only worker-2 change %q", got, after2)
	}
}

func TestReconciler_CommitSelected_PromotesOnlyAllowedWorkers(t *testing.T) {
	forceSnapshotBackend = true
	t.Cleanup(func() { forceSnapshotBackend = false })

	workDir, r := reconcileTestSetup(t, reconcileCalcBase)
	reconcileTestWrite(t, workDir, "other.go", "package calc\n\nfunc Other() int { return 1 }\n")

	after1 := strings.Replace(reconcileCalcBase, "return 1", "return 11", 1)
	otherBase := "package calc\n\nfunc Other() int { return 1 }\n"
	otherAfter := "package calc\n\nfunc Other() int { return 99 }\n"

	if err := r.Stage("w1", BackendSnapshotDir, []FileChange{reconcileTestChange("calc.go", reconcileCalcBase, after1)}); err != nil {
		t.Fatal(err)
	}
	if err := r.Stage("w2", BackendSnapshotDir, []FileChange{reconcileTestChange("other.go", otherBase, otherAfter)}); err != nil {
		t.Fatal(err)
	}

	receipt, err := r.CommitSelected(context.Background(), map[string]bool{"w1": true}, nil)
	if err != nil {
		t.Fatalf("CommitSelected: %v (receipt=%+v)", err, receipt)
	}
	if !reconcileContains(receipt.PromotedFiles, "calc.go") || reconcileContains(receipt.PromotedFiles, "other.go") {
		t.Fatalf("PromotedFiles = %v, want only calc.go", receipt.PromotedFiles)
	}
	if got := reconcileTestRead(t, workDir, "calc.go"); got != after1 {
		t.Fatalf("calc.go = %q, want %q", got, after1)
	}
	if got := reconcileTestRead(t, workDir, "other.go"); got != otherBase {
		t.Fatalf("other.go = %q, want untouched %q", got, otherBase)
	}
}

func TestReconciler_ExportImportAndRepairChanges(t *testing.T) {
	forceSnapshotBackend = true
	t.Cleanup(func() { forceSnapshotBackend = false })

	workDir, r := reconcileTestSetup(t, reconcileCalcBase)
	afterA := strings.Replace(reconcileCalcBase, "return 1", "return 111", 1)
	afterB := strings.Replace(reconcileCalcBase, "return 1", "return 222", 1)
	if err := r.Stage("w1", BackendSnapshotDir, []FileChange{reconcileTestChange("calc.go", reconcileCalcBase, afterA)}); err != nil {
		t.Fatal(err)
	}
	if err := r.Stage("w2", BackendSnapshotDir, []FileChange{reconcileTestChange("calc.go", reconcileCalcBase, afterB)}); err != nil {
		t.Fatal(err)
	}

	if _, err := r.ExportStagedChanges(nil); err == nil {
		t.Fatal("ExportStagedChanges on conflict succeeded, want error")
	}

	repairChanges, conflictFiles, err := r.PrepareRepairChanges()
	if err != nil {
		t.Fatalf("PrepareRepairChanges: %v", err)
	}
	if !reconcileContains(conflictFiles, "calc.go") {
		t.Fatalf("conflictFiles = %v, want calc.go", conflictFiles)
	}
	if len(repairChanges) != 1 || !strings.Contains(string(repairChanges[0].After), "<<<<<<<") || !strings.Contains(string(repairChanges[0].After), ">>>>>>>") {
		t.Fatalf("repairChanges = %+v, want conflict markers", repairChanges)
	}

	repairedAfter := strings.Replace(reconcileCalcBase, "return 1", "return 333", 1)
	repairChanges[0].After = []byte(repairedAfter)
	if err := r.ReplaceAllStaged("repair-1", repairChanges); err != nil {
		t.Fatalf("ReplaceAllStaged: %v", err)
	}

	exported, err := r.ExportStagedChanges(nil)
	if err != nil || len(exported) != 1 || string(exported[0].After) != repairedAfter {
		t.Fatalf("ExportStagedChanges = %+v, %v", exported, err)
	}

	r2, err := NewReconciler(workDir)
	if err != nil {
		t.Fatal(err)
	}
	if err := r2.ImportStagedChanges("imported-1", nil, exported); err != nil {
		t.Fatalf("ImportStagedChanges: %v", err)
	}
	receipt, err := r2.CommitBatch(context.Background(), nil)
	if err != nil {
		t.Fatalf("CommitBatch after import: %v (receipt=%+v)", err, receipt)
	}
	if got := reconcileTestRead(t, workDir, "calc.go"); got != repairedAfter {
		t.Fatalf("calc.go = %q, want %q", got, repairedAfter)
	}
}
