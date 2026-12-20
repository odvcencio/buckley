package builtin

import (
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func TestInProcScopeGuard_DisjointPathsLockConcurrently(t *testing.T) {
	dir := t.TempDir()
	guard := newInProcScopeGuard(dir, []string{"a.go", "b.go"}, nil)

	unlockA, err := guard.LockEdit(filepath.Join(dir, "a.go"))
	if err != nil {
		t.Fatalf("LockEdit(a.go): %v", err)
	}
	defer func() { _ = unlockA() }()

	done := make(chan error, 1)
	go func() {
		unlockB, berr := guard.LockEdit(filepath.Join(dir, "b.go"))
		if berr == nil {
			_ = unlockB()
		}
		done <- berr
	}()

	select {
	case berr := <-done:
		if berr != nil {
			t.Fatalf("LockEdit(b.go) failed: %v", berr)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("LockEdit(b.go) blocked while a.go was locked")
	}
}

func TestInProcScopeGuard_CanonicalMultiFileLockOrderNoDeadlock(t *testing.T) {
	dir := t.TempDir()
	guard := newInProcScopeGuard(dir, []string{"a.go", "b.go"}, nil).(*inProcScopeGuard)
	pathA := filepath.Join(dir, "a.go")
	pathB := filepath.Join(dir, "b.go")

	var wg sync.WaitGroup
	errs := make(chan error, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		paths := []string{pathA, pathB}
		if i == 1 {
			paths = []string{pathB, pathA}
		}
		go func(ps []string) {
			defer wg.Done()
			for iter := 0; iter < 100; iter++ {
				unlock, err := guard.LockFiles(ps)
				if err != nil {
					errs <- err
					return
				}
				if err := unlock(); err != nil {
					errs <- err
					return
				}
			}
		}(paths)
	}

	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("concurrent LockFiles calls deadlocked")
	}
	close(errs)
	for err := range errs {
		t.Fatalf("LockFiles error: %v", err)
	}
}
