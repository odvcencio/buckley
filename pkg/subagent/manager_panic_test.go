package subagent

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestManager_RecoversRunnerPanicAndFinalizes(t *testing.T) {
	var doneCalled atomic.Bool
	mgr := NewManager(runnerFunc(func(context.Context, Request, func(int)) (string, error) {
		panic("boom")
	}), 2)
	mgr.configureCompletedRetention(4, func() { doneCalled.Store(true) })

	snap, err := mgr.Spawn("test-agent", "", "panic test", 10)
	if err != nil {
		t.Fatalf("Spawn: %v", err)
	}
	waitCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	final, err := mgr.Wait(waitCtx, snap.ID)
	if err != nil {
		t.Fatalf("Wait: %v", err)
	}
	if final.State != StateFailed {
		t.Fatalf("State = %s, want %s", final.State, StateFailed)
	}
	if !strings.Contains(final.Error, "panicked: boom") {
		t.Fatalf("Error = %q, want panic detail", final.Error)
	}
	if !doneCalled.Load() {
		t.Fatal("expected onRunDone cleanup callback to run after panic")
	}
}
