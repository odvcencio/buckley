package overlay

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func reconcileVerifyChange(path, content string) FileChange {
	return FileChange{RelPath: path, Base: []byte("base\n"), BaseExists: true, BaseMode: 0o644, After: []byte(content), AfterMode: 0o644}
}

func TestCommitWithBisect_VerifiesSuccessfulBatchOnce(t *testing.T) {
	dir := t.TempDir()
	for _, path := range []string{"a.txt", "b.txt"} {
		if err := os.WriteFile(filepath.Join(dir, path), []byte("base\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	rec, err := NewReconciler(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range []struct{ id, path string }{{"a", "a.txt"}, {"b", "b.txt"}} {
		if err := rec.Stage(item.id, BackendSnapshotDir, []FileChange{reconcileVerifyChange(item.path, item.id+"\n")}); err != nil {
			t.Fatal(err)
		}
	}
	calls := 0
	result, err := rec.CommitWithBisect(context.Background(), func(_ context.Context, _ *Session, delta StructuralDelta) error {
		calls++
		if len(delta.ChangedFiles) != 2 {
			t.Errorf("ChangedFiles = %v, want both staged paths", delta.ChangedFiles)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("CommitWithBisect: %v", err)
	}
	if calls != 1 {
		t.Fatalf("verifier called %d times, want once", calls)
	}
	if !slices.Equal(result.CommittedWorkers, []string{"a", "b"}) || result.Bisected {
		t.Fatalf("unexpected result: %+v", result)
	}
}

func TestCommitWithBisect_AttributesBadWorkersAndWithholdsDependentRun(t *testing.T) {
	dir := t.TempDir()
	paths := []string{"bad-a.txt", "bad-b.txt", "dependent.txt", "good.txt"}
	for _, path := range paths {
		if err := os.WriteFile(filepath.Join(dir, path), []byte("base\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	rec, err := NewReconciler(dir)
	if err != nil {
		t.Fatal(err)
	}
	stage := func(id string, deps []string, path, value string) {
		t.Helper()
		if err := rec.StageWithDeps(id, deps, BackendSnapshotDir, []FileChange{reconcileVerifyChange(path, value)}); err != nil {
			t.Fatal(err)
		}
	}
	stage("bad-a", nil, paths[0], "bad\n")
	stage("bad-b", nil, paths[1], "bad\n")
	stage("dependent", []string{"bad-a"}, paths[2], "pass-alone\n")
	stage("good", nil, paths[3], "good\n")
	result, err := rec.CommitWithBisect(context.Background(), func(_ context.Context, _ *Session, delta StructuralDelta) error {
		for _, path := range paths {
			got, err := os.ReadFile(filepath.Join(dir, path))
			if err != nil || string(got) != "base\n" {
				t.Fatalf("live file %s changed during probe: %q, %v", path, got, err)
			}
		}
		changed := map[string]bool{}
		for _, path := range delta.ChangedFiles {
			changed[path] = true
		}
		if changed[paths[0]] || changed[paths[1]] {
			return errors.New("bad staged change")
		}
		return nil
	})
	if err != nil {
		t.Fatalf("CommitWithBisect: %v (result=%+v)", err, result)
	}
	if !slices.Contains(result.CulpritWorkers, "bad-a") || !slices.Contains(result.CulpritWorkers, "bad-b") {
		t.Fatalf("both bad workers must be attributed: %v", result.CulpritWorkers)
	}
	if !slices.Equal(result.BlockedWorkers, []string{"dependent"}) || !slices.Equal(result.CommittedWorkers, []string{"good"}) {
		t.Fatalf("dependent run must be withheld: %+v", result)
	}
	for i, path := range paths {
		got, err := os.ReadFile(filepath.Join(dir, path))
		if err != nil {
			t.Fatal(err)
		}
		want := "base\n"
		if i == 3 {
			want = "good\n"
		}
		if string(got) != want {
			t.Errorf("%s = %q, want %q", path, got, want)
		}
	}
}

func TestCommitWithBisect_CancellationDuringVerificationDoesNotPromote(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "a.txt")
	if err := os.WriteFile(path, []byte("base\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	rec, err := NewReconciler(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := rec.Stage("worker", BackendSnapshotDir, []FileChange{reconcileVerifyChange("a.txt", "staged\n")}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	result, err := rec.CommitWithBisect(ctx, func(ctx context.Context, _ *Session, _ StructuralDelta) error {
		cancel()
		<-ctx.Done()
		return ctx.Err()
	})
	if err == nil {
		t.Fatalf("expected cancellation error, result=%+v", result)
	}
	got, readErr := os.ReadFile(path)
	if readErr != nil {
		t.Fatal(readErr)
	}
	if string(got) != "base\n" {
		t.Fatalf("file changed after cancellation: %q", got)
	}
}

func TestCommitSelectedWithBisect_ExcludesFailedPrerequisites(t *testing.T) {
	dir := t.TempDir()
	rec, err := NewReconciler(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, w := range []struct{ id, parent string }{
		{"leaf", "dependent"}, {"dependent", "failed"}, {"good", "already-promoted"}, {"failed", ""}, {"orphan", "never-staged"},
	} {
		ch := FileChange{RelPath: w.id + ".txt", After: []byte(w.id), AfterMode: 0o644}
		if err := rec.StageWithDeps(w.id, []string{w.parent}, BackendSnapshotDir, []FileChange{ch}); err != nil {
			t.Fatal(err)
		}
	}
	allowed := map[string]bool{"leaf": true, "dependent": true, "good": true, "orphan": true, "never-staged": false}
	result, err := rec.CommitSelectedWithBisect(t.Context(), allowed, func(_ context.Context, _ *Session, delta StructuralDelta) error {
		if !slices.Equal(delta.ChangedFiles, []string{"good.txt"}) {
			t.Errorf("unexpected probe: %v", delta.ChangedFiles)
		}
		return nil
	})
	if err != nil || !slices.Equal(result.CommittedWorkers, []string{"good"}) || !slices.Equal(result.BlockedWorkers, []string{"dependent", "leaf", "orphan"}) {
		t.Fatalf("got %+v, %v", result, err)
	}
}

func TestCommitWithBisect_VerifierAndCheckoutErrors(t *testing.T) {
	for _, tc := range []struct {
		name   string
		failAt int
	}{
		{"unavailable", 1},
		{"unavailable_during_probe", 2},
		{"concurrent_edit", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			rec, err := NewReconciler(dir)
			if err != nil {
				t.Fatal(err)
			}
			for _, id := range []string{"a", "b"} {
				ch := FileChange{RelPath: id, After: []byte("worker"), AfterMode: 0o644}
				if err := rec.Stage(id, BackendSnapshotDir, []FileChange{ch}); err != nil {
					t.Fatal(err)
				}
			}
			calls := 0
			result, err := rec.CommitWithBisect(t.Context(), func(_ context.Context, _ *Session, _ StructuralDelta) error {
				calls++
				if tc.failAt == 0 {
					return os.WriteFile(filepath.Join(dir, "b"), []byte("user"), 0o644)
				}
				if calls == tc.failAt {
					return ErrVerificationUnavailable
				}
				return errors.New("tests rejected batch")
			})
			if err == nil || len(result.CommittedWorkers)+len(result.CulpritWorkers) != 0 || calls != max(1, tc.failAt) {
				t.Fatalf("result %+v, err=%v, calls=%d", result, err, calls)
			}
			if _, err := os.Stat(filepath.Join(dir, "a")); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("unexpected promotion of a: %v", err)
			}
			if tc.failAt == 0 {
				if got, err := os.ReadFile(filepath.Join(dir, "b")); err != nil || string(got) != "user" {
					t.Fatalf("lost concurrent edit: %q, %v", got, err)
				}
			} else if !errors.Is(err, ErrVerificationUnavailable) {
				t.Fatalf("lost verifier error: %v", err)
			}
		})
	}
}
