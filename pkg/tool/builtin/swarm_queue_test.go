package builtin

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"m31labs.dev/buckley/pkg/agentcoord"
	"m31labs.dev/buckley/pkg/subagent"
)

type swarmQueueFake struct {
	agentcoord.Coordinator
	mu        sync.Mutex
	specs     []agentcoord.TaskSpec
	byID      map[string]agentcoord.TaskSpec
	gates     []chan struct{}
	closeOnce []sync.Once
	started   chan string
	failTask  string
	active    atomic.Int32
	peak      atomic.Int32
}

func newSwarmQueueFake(n int) *swarmQueueFake {
	f := &swarmQueueFake{byID: map[string]agentcoord.TaskSpec{}, started: make(chan string, 128)}
	f.gates = make([]chan struct{}, n)
	f.closeOnce = make([]sync.Once, n)
	for i := range f.gates {
		f.gates[i] = make(chan struct{})
	}
	return f
}

func (f *swarmQueueFake) release(i int) {
	if i >= 0 && i < len(f.gates) {
		f.closeOnce[i].Do(func() { close(f.gates[i]) })
	}
}

func (f *swarmQueueFake) releaseAll() {
	for i := range f.gates {
		f.release(i)
	}
}
func (f *swarmQueueFake) Spawn(_ context.Context, spec agentcoord.TaskSpec) (agentcoord.Run, error) {
	f.mu.Lock()
	f.specs = append(f.specs, spec)
	id := fmt.Sprintf("run-%d", len(f.specs))
	f.byID[id] = spec
	f.mu.Unlock()
	cur := f.active.Add(1)
	for {
		p := f.peak.Load()
		if cur <= p || f.peak.CompareAndSwap(p, cur) {
			break
		}
	}
	f.started <- spec.Task
	return agentcoord.Run{ID: id, State: agentcoord.RunRunning}, nil
}

func (f *swarmQueueFake) Wait(ctx context.Context, id string) (agentcoord.Run, error) {
	defer f.active.Add(-1)
	f.mu.Lock()
	spec := f.byID[id]
	f.mu.Unlock()
	var idx int
	if _, err := fmt.Sscanf(spec.Task, "w%d", &idx); err == nil && idx < len(f.gates) {
		select {
		case <-f.gates[idx]:
		case <-ctx.Done():
			return agentcoord.Run{ID: id, State: agentcoord.RunRunning}, ctx.Err()
		}
	}
	if f.failTask != "" && spec.Task == f.failTask {
		return agentcoord.Run{ID: id, State: agentcoord.RunFailed, Result: agentcoord.Result{Error: "worker failed"}}, nil
	}
	ans := "ans-" + spec.Task
	return agentcoord.Run{ID: id, State: agentcoord.RunCompleted, Result: agentcoord.Result{Answer: &ans}}, nil
}

func (f *swarmQueueFake) Cancel(_ context.Context, id, _ string) (agentcoord.Run, error) {
	f.releaseAll()
	return agentcoord.Run{ID: id, State: agentcoord.RunCancelled}, nil
}

func (f *swarmQueueFake) snapshot() []agentcoord.TaskSpec {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]agentcoord.TaskSpec(nil), f.specs...)
}

func swarmWorkers(n int) []any {
	ws := make([]any, n)
	for i := range ws {
		ws[i] = map[string]any{"initial_task": fmt.Sprintf("w%d", i), "model": "m"}
	}
	return ws
}

func runSwarmBounded(t *testing.T, ctx context.Context, fake agentcoord.Coordinator, params map[string]any) *Result {
	t.Helper()
	r, err := (&SubagentTool{}).swarm(ctx, fake, params, false)
	if err != nil {
		t.Fatalf("swarm error: %v", err)
	}
	return r
}

func TestSwarmQueue_Limit3RefillsOnSecondCompletionEconomyAndFailure(t *testing.T) {
	installDelegationGuardForTest(t)
	t.Setenv(DelegationDepthEnvVar, "0")
	fake := newSwarmQueueFake(16)
	fake.failTask = "w5"
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	defer fake.releaseAll()
	type out struct {
		r   *Result
		err error
	}
	ch := make(chan out, 1)
	params := map[string]any{"workers": swarmWorkers(16), "max_concurrency": 3, "timeout_seconds": 60, "economy": true}
	go func() { r, e := (&SubagentTool{}).swarm(ctx, fake, params, false); ch <- out{r, e} }()
	next := func(want string) {
		t.Helper()
		select {
		case got := <-fake.started:
			if got != want {
				t.Fatalf("spawn order got %q want %q", got, want)
			}
		case <-ctx.Done():
			t.Fatalf("waiting spawn %q: %v", want, ctx.Err())
		}
	}
	next("w0")
	next("w1")
	next("w2")
	// Complete only the second worker while w0 remains blocked: w3 must refill.
	fake.release(1)
	next("w3")
	fake.releaseAll()
	var res *Result
	select {
	case o := <-ch:
		if o.err != nil {
			t.Fatalf("swarm error: %v", o.err)
		}
		res = o.r
	case <-time.After(15 * time.Second):
		t.Fatal("swarm bounded timeout")
	}
	if res.Success {
		t.Fatalf("expected overall failure due to failed worker: %+v", res)
	}
	records := parseSwarmRecords(t, res)
	if len(records) != 16 {
		t.Fatalf("workers %d want 16", len(records))
	}
	for i, rec := range records {
		if rec.Index != i {
			t.Fatalf("record %d index %d", i, rec.Index)
		}
		if i == 5 {
			if rec.State != "failed" || !strings.Contains(rec.Error, "worker failed") {
				t.Fatalf("failed worker not diagnosed: %+v", rec)
			}
			continue
		}
		if rec.Answer != fmt.Sprintf("ans-w%d", i) || rec.State != "completed" {
			t.Fatalf("record %d = %+v", i, rec)
		}
	}
	if fake.peak.Load() != 3 {
		t.Fatalf("peak concurrency %d want 3 (proves parallelism)", fake.peak.Load())
	}
	for i, spec := range fake.snapshot() {
		if spec.Effort != "minimal" || spec.Budget.MaxModelRequests != 1 || spec.AllowedTools == nil || len(spec.AllowedTools) != 0 {
			t.Fatalf("economy spec %d task=%q effort=%q maxReq=%d tools=%#v", i, spec.Task, spec.Effort, spec.Budget.MaxModelRequests, spec.AllowedTools)
		}
	}
}

func TestSwarmQueue_InvalidParams(t *testing.T) {
	installDelegationGuardForTest(t)
	t.Setenv(DelegationDepthEnvVar, "0")
	one := func(mut func(map[string]any)) map[string]any {
		m := map[string]any{"initial_task": "w0", "model": "m"}
		if mut != nil {
			mut(m)
		}
		return map[string]any{"workers": []any{m}}
	}
	cases := []struct {
		name string
		fun  func() map[string]any
	}{
		{"129workers", func() map[string]any { return map[string]any{"workers": swarmWorkers(maxSwarmWorkers + 1)} }},
		{"emptyWorkers", func() map[string]any { return map[string]any{"workers": []any{}} }},
		{"timeoutFraction", func() map[string]any { p := one(nil); p["timeout_seconds"] = 1.5; return p }},
		{"timeoutString", func() map[string]any { p := one(nil); p["timeout_seconds"] = "60"; return p }},
		{"limitNegative", func() map[string]any { p := one(nil); p["max_concurrency"] = -1; return p }},
		{"limitZero", func() map[string]any { p := one(nil); p["max_concurrency"] = 0; return p }},
		{"limit33", func() map[string]any { p := one(nil); p["max_concurrency"] = maxSwarmConcurrency + 1; return p }},
		{"limitFraction", func() map[string]any { p := one(nil); p["max_concurrency"] = 1.5; return p }},
		{"limitNull", func() map[string]any { p := one(nil); p["max_concurrency"] = nil; return p }},
		{"economyNonBool", func() map[string]any { p := one(nil); p["economy"] = "yes"; return p }},
		{"economyTools", func() map[string]any {
			p := one(func(m map[string]any) { m["allowed_tools"] = []any{"x"} })
			p["economy"] = true
			return p
		}},
		{"economyRequests", func() map[string]any {
			p := one(func(m map[string]any) { m["max_model_requests"] = 2 })
			p["economy"] = true
			return p
		}},
		{"economyRequestsFraction", func() map[string]any {
			return one(func(m map[string]any) { m["max_model_requests"] = 1.5 })
		}},
		{"invalidSharedModel", func() map[string]any { p := one(nil); p["model"] = 123; return p }},
		{"invalidSharedEffort", func() map[string]any { p := one(nil); p["model"] = "m"; p["effort"] = "bogus"; return p }},
		{"noModelInGroupOrWorker", func() map[string]any {
			return map[string]any{"workers": []any{map[string]any{"initial_task": "w0"}}}
		}},
		{"invalidExplicitWorkerEffortWithValidSharedEffort", func() map[string]any {
			p := one(func(m map[string]any) { m["effort"] = "bogus" })
			p["model"] = "shared-model"
			p["effort"] = "low"
			return p
		}},
		{"invalidExplicitWorkerModelWithValidSharedModel", func() map[string]any {
			p := one(func(m map[string]any) { m["model"] = 123 })
			p["model"] = "shared-model"
			return p
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fake := newSwarmQueueFake(1)
			defer fake.releaseAll()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			res, err := (&SubagentTool{}).swarm(ctx, fake, tc.fun(), false)
			if err == nil && (res == nil || res.Success) {
				t.Fatalf("expected rejection, got %+v", res)
			}
			if n := len(fake.snapshot()); n != 0 {
				t.Fatalf("spawned %d workers on invalid params", n)
			}
		})
	}
}

func TestSwarmQueue_SharedModelAndEffortAtCapacity(t *testing.T) {
	installDelegationGuardForTest(t)
	t.Setenv(DelegationDepthEnvVar, "0")
	fake := newSwarmQueueFake(64)
	workers := make([]any, 64)
	for i := range workers {
		workers[i] = map[string]any{"initial_task": fmt.Sprintf("w%d", i)}
	}
	workers[63] = map[string]any{"initial_task": "w63", "model": "override-model", "effort": "high"}
	params := map[string]any{"workers": workers, "max_concurrency": 8, "timeout_seconds": 60, "economy": true, "model": "shared-model", "effort": "low"}
	before := fmt.Sprintf("%#v", params)
	fake.releaseAll()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	res := runSwarmBounded(t, ctx, fake, params)
	if after := fmt.Sprintf("%#v", params); after != before {
		t.Fatalf("input mutated:\nbefore: %s\nafter:  %s", before, after)
	}
	if !res.Success {
		t.Fatalf("expected success: %+v", res)
	}
	if peak := fake.peak.Load(); peak < 1 || peak > 8 {
		t.Fatalf("peak concurrency %d want within [1,8]", peak)
	}
	records := parseSwarmRecords(t, res)
	if len(records) != 64 {
		t.Fatalf("workers %d want 64", len(records))
	}
	for i, rec := range records {
		if rec.Index != i || rec.Answer != fmt.Sprintf("ans-w%d", i) || rec.State != "completed" {
			t.Fatalf("record %d = %+v", i, rec)
		}
	}
	specs := fake.snapshot()
	if len(specs) != 64 {
		t.Fatalf("spawned %d want 64", len(specs))
	}
	for i, spec := range specs {
		wantModel, wantEffort := "shared-model", "low"
		if i == 63 {
			wantModel, wantEffort = "override-model", "high"
		}
		if spec.Model != wantModel || spec.Effort != wantEffort {
			t.Fatalf("spec %d task=%q model=%q effort=%q want model=%q effort=%q", i, spec.Task, spec.Model, spec.Effort, wantModel, wantEffort)
		}
	}
}

func TestSwarmQueue_HostCap2WithRequested8AllFinish(t *testing.T) {
	installDelegationGuardForTest(t)
	t.Setenv(DelegationDepthEnvVar, "0")
	var ran atomic.Int32
	manager := subagent.NewManager(builtinSubagentRunnerFunc(func(ctx context.Context, request subagent.Request, _ func(int)) (string, error) {
		ran.Add(1)
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		default:
		}
		return "done", nil
	}), 2)
	t.Cleanup(func() { _ = manager.Close() })
	tool := &SubagentTool{manager: manager}
	tool.SetCoordinator(subagent.NewCoordinator(manager))
	workers := make([]any, 6)
	for i := range workers {
		workers[i] = map[string]any{"initial_task": fmt.Sprintf("w%d", i), "model": "m"}
	}
	result, err := tool.ExecuteUserCommand(context.Background(), map[string]any{
		"action": "swarm", "timeout_seconds": float64(30), "max_concurrency": float64(8), "workers": workers,
	})
	if err != nil || result == nil || !result.Success {
		t.Fatalf("swarm with host cap 2 requesting 8 slots result=%+v err=%v", result, err)
	}
	if ran.Load() != 6 {
		t.Fatalf("ran %d want 6", ran.Load())
	}
	records := parseSwarmRecords(t, result)
	if len(records) != 6 {
		t.Fatalf("records %d want 6: %+v", len(records), records)
	}
	for i, rec := range records {
		if rec.State != "completed" {
			t.Fatalf("record %d not completed: %+v", i, rec)
		}
	}
}

func TestSwarmQueue_CancellationLeavesQueuedUnstarted(t *testing.T) {
	installDelegationGuardForTest(t)
	t.Setenv(DelegationDepthEnvVar, "0")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	fake := &swarmCancelFake{cancelPar: cancel}
	params := map[string]any{"workers": swarmWorkers(6), "max_concurrency": 2, "timeout_seconds": 60}
	res := runSwarmBounded(t, ctx, fake, params)
	if res.Success {
		t.Fatalf("expected cancellation failure: %+v", res)
	}
	fake.mu.Lock()
	spawns := fake.spawns
	fake.mu.Unlock()
	if spawns != 2 {
		t.Fatalf("spawns %d want 2 (active limit, no queued spawns after cancel)", spawns)
	}
	records := parseSwarmRecords(t, res)
	if len(records) != 6 {
		t.Fatalf("records %d want 6", len(records))
	}
	for i := 2; i < len(records); i++ {
		rec := records[i]
		if rec.RunID != "" {
			t.Fatalf("queued record %d unexpectedly started: %+v", i, rec)
		}
		diag := strings.ReplaceAll(strings.ToLower(rec.State+" "+rec.Error), "_", " ")
		if !strings.Contains(diag, "not started") {
			t.Fatalf("queued record %d lacks not-started diagnostic: %+v", i, rec)
		}
	}
}
