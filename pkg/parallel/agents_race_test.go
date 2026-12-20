package parallel

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"

	"m31labs.dev/buckley/pkg/worktree"
)

type cancelOnCreateWM struct {
	cancel  context.CancelFunc
	removed atomic.Bool
}

func (w *cancelOnCreateWM) Create(branch string) (*worktree.Worktree, error) {
	w.cancel()
	return &worktree.Worktree{Branch: branch, Path: "/tmp/unused"}, nil
}

func (w *cancelOnCreateWM) Remove(_ string, _ bool) error {
	w.removed.Store(true)
	return nil
}

type countingExec struct{ calls atomic.Int32 }

func (e *countingExec) Execute(_ context.Context, _ *AgentTask, _ string) (*AgentResult, error) {
	e.calls.Add(1)
	return &AgentResult{Success: true}, nil
}

func TestOrchestrator_StartOnceAndCancelDuringCreate(t *testing.T) {
	o := NewOrchestrator(nil, nil, Config{MaxAgents: 2})
	o.Start()
	o.Start()
	o.Stop()
	// Calling Start after Stop must be a no-op and not leak workers.
	o.Start()

	exec := &countingExec{}
	o2 := NewOrchestrator(nil, exec, Config{MaxAgents: 1})
	wm := &cancelOnCreateWM{cancel: o2.cancel}
	o2.worktreeManager = wm
	res := o2.executeTask("agent-0", &AgentTask{ID: "t1", Branch: "b1"})
	if res.Success || res.Error == nil {
		t.Fatalf("expected canceled result, got %+v", res)
	}
	if !wm.removed.Load() {
		t.Fatal("expected worktree to be removed when canceled during Create")
	}
	if exec.calls.Load() != 0 {
		t.Fatalf("executor should not run after cancel during Create, got %d calls", exec.calls.Load())
	}
}

func TestConcurrentSubmitAndStop(t *testing.T) {
	for iteration := 0; iteration < 20; iteration++ {
		o := NewOrchestrator(nil, nil, Config{MaxAgents: 1, TaskQueueSize: 1})
		o.Start()

		var wg sync.WaitGroup
		for i := 0; i < 20; i++ {
			wg.Add(1)
			go func(id int) {
				defer wg.Done()
				_ = o.Submit(&AgentTask{ID: string(rune('a' + id))})
			}(i)
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			o.Stop()
		}()
		wg.Wait()

		if err := o.Submit(&AgentTask{ID: "after-stop"}); err == nil {
			t.Fatal("Submit after Stop should fail")
		}
		if _, ok := <-o.Results(); ok {
			t.Fatal("expected results channel to be closed")
		}
	}
}