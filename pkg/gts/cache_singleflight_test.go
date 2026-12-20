package gts

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestIndexCache_EnsureFreshSingleflight(t *testing.T) {
	dir := t.TempDir()
	counterFile := filepath.Join(dir, "count")
	scriptPath := filepath.Join(dir, "fake-gts.sh")
	script := "#!/bin/sh\necho x >> \"" + counterFile + "\"\nsleep 0.12\n"
	if err := os.WriteFile(scriptPath, []byte(script), 0o755); err != nil {
		t.Fatalf("write script: %v", err)
	}

	runner := NewRunner(WithBinary(scriptPath), WithTimeout(5*time.Second))
	runner.workDir = dir
	cache := &IndexCache{indexPath: filepath.Join(dir, "missing.idx"), maxAge: time.Minute}

	const waiters = 6
	errs := make([]error, waiters)
	var wg sync.WaitGroup
	for i := 0; i < waiters; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			errs[i] = cache.EnsureFresh(context.Background(), runner)
		}(i)
	}
	wg.Wait()

	for i, err := range errs {
		if err != nil {
			t.Fatalf("waiter %d error: %v", i, err)
		}
	}
	raw, err := os.ReadFile(counterFile)
	if err != nil {
		t.Fatalf("read count: %v", err)
	}
	if lines := strings.Count(string(raw), "x"); lines != 1 {
		t.Fatalf("expected 1 coalesced gts index run, got %d", lines)
	}
}

func TestIndexCache_WaiterCancellationUnblocks(t *testing.T) {
	dir := t.TempDir()
	scriptPath := filepath.Join(dir, "slow-gts.sh")
	if err := os.WriteFile(scriptPath, []byte("#!/bin/sh\nsleep 2\n"), 0o755); err != nil {
		t.Fatalf("write script: %v", err)
	}
	runner := NewRunner(WithBinary(scriptPath), WithTimeout(5*time.Second))
	runner.workDir = dir
	cache := &IndexCache{indexPath: filepath.Join(dir, "missing.idx"), maxAge: time.Minute}

	leaderCtx, leaderCancel := context.WithCancel(context.Background())
	defer leaderCancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = cache.EnsureFresh(leaderCtx, runner)
	}()
	time.Sleep(50 * time.Millisecond)

	waitCtx, waitCancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
	defer waitCancel()
	start := time.Now()
	err := cache.EnsureFresh(waitCtx, runner)
	if err == nil {
		t.Fatal("expected waiter context deadline error")
	}
	if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
		t.Fatalf("waiter did not unblock promptly: %v", elapsed)
	}
	leaderCancel()
	<-done
}
