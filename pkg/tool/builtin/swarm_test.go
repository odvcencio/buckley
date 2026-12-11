package builtin

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"m31labs.dev/buckley/pkg/agentcoord"
	"m31labs.dev/buckley/pkg/subagent"
)

type swarmCancelFake struct {
	agentcoord.Coordinator
	mu         sync.Mutex
	spawns     int
	cancelled  bool
	cancelIDs  []string
	cancelPar  context.CancelFunc
	cancelOnce sync.Once
}

func (f *swarmCancelFake) Spawn(_ context.Context, _ agentcoord.TaskSpec) (agentcoord.Run, error) {
	f.mu.Lock()
	f.spawns++
	n := f.spawns
	f.mu.Unlock()
	if n == 2 && f.cancelPar != nil {
		f.cancelOnce.Do(f.cancelPar)
	}
	return agentcoord.Run{ID: fmt.Sprintf("run-%d", n), State: agentcoord.RunRunning}, nil
}

func (f *swarmCancelFake) Cancel(_ context.Context, id, _ string) (agentcoord.Run, error) {
	f.mu.Lock()
	f.cancelled = true
	f.cancelIDs = append(f.cancelIDs, id)
	f.mu.Unlock()
	return agentcoord.Run{ID: id, State: agentcoord.RunRunning}, nil
}

func (f *swarmCancelFake) Wait(ctx context.Context, id string) (agentcoord.Run, error) {
	f.mu.Lock()
	cancelled := f.cancelled
	f.mu.Unlock()
	if id == "run-1" {
		ans := "peer done"
		return agentcoord.Run{ID: id, State: agentcoord.RunCompleted, Result: agentcoord.Result{Answer: &ans}}, nil
	}
	if cancelled {
		ans := "partial answer"
		return agentcoord.Run{ID: id, State: agentcoord.RunCancelled, Result: agentcoord.Result{Answer: &ans, EvidenceRefs: []string{"ev-1"}}}, nil
	}
	<-ctx.Done()
	return agentcoord.Run{ID: id, State: agentcoord.RunRunning}, ctx.Err()
}

func TestSubagentTool_SwarmCancellationCapturesLatePartial(t *testing.T) {
	installDelegationGuardForTest(t)
	t.Setenv(DelegationDepthEnvVar, "0")
	ctx, cancel := context.WithCancel(context.Background())
	fake := &swarmCancelFake{cancelPar: cancel}
	params := map[string]any{"workers": []any{
		map[string]any{"initial_task": "a", "model": "m1"},
		map[string]any{"initial_task": "b", "model": "m2"},
	}}
	result, err := (&SubagentTool{}).swarm(ctx, fake, params, false)
	if err != nil {
		t.Fatalf("swarm error: %v", err)
	}
	if result.Success || !strings.Contains(result.Error, "context canceled") {
		t.Fatalf("expected explicit group cancellation failure, got %+v", result)
	}
	records := parseSwarmRecords(t, result)
	if len(records) != 2 || records[0].State != "completed" || records[0].Answer != "peer done" {
		t.Fatalf("completed peer not preserved: %+v", records)
	}
	if records[1].State != "cancelled" || records[1].Answer != "partial answer" || len(records[1].EvidenceRefs) != 1 || records[1].EvidenceRefs[0] != "ev-1" {
		t.Fatalf("late partial not captured: %+v", records[1])
	}
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if len(fake.cancelIDs) != 1 || fake.cancelIDs[0] != "run-2" {
		t.Fatalf("cancel must only target nonterminal launched peer, got %v", fake.cancelIDs)
	}
}

func parseSwarmRecords(t *testing.T, result *Result) []swarmRecord {
	t.Helper()
	records, ok := result.Data["workers"].([]swarmRecord)
	if !ok {
		t.Fatalf("swarm workers missing or wrong type: %T", result.Data["workers"])
	}
	return records
}

func TestSwarmWorkerParams_AllowedToolsPresence(t *testing.T) {
	absent := swarmWorker{}.params()
	if _, ok := absent["allowed_tools"]; ok {
		t.Fatalf("absent allowed_tools must omit key: %+v", absent)
	}
	empty := swarmWorker{allowedTools: []string{}}.params()
	v, ok := empty["allowed_tools"].([]string)
	if !ok || v == nil || len(v) != 0 {
		t.Fatalf("explicit empty allowed_tools must be nonnil empty slice: %+v", empty)
	}
}

func TestParseSwarmWorker_NullListsRejectedAndEmptyPropagated(t *testing.T) {
	for _, field := range []string{"allowed_tools", "resources"} {
		raw := map[string]any{"initial_task": "t", "model": "m", field: nil}
		if _, err := parseSwarmWorker(raw, 0, 120, swarmDefaults{}); err == nil {
			t.Fatalf("%s explicit null must be rejected", field)
		}
	}
	raw := map[string]any{"initial_task": "t", "model": "m", "allowed_tools": []any{}, "resources": []any{}}
	w, err := parseSwarmWorker(raw, 0, 120, swarmDefaults{})
	if err != nil {
		t.Fatal(err)
	}
	if w.allowedTools == nil || len(w.allowedTools) != 0 {
		t.Fatalf("allowedTools = %#v, want non-nil empty", w.allowedTools)
	}
	if w.resources == nil || len(w.resources) != 0 {
		t.Fatalf("resources = %#v, want non-nil empty", w.resources)
	}
	p := w.params()
	if v, ok := p["allowed_tools"].([]string); !ok || v == nil || len(v) != 0 {
		t.Fatalf("params allowed_tools = %#v, want non-nil empty", p["allowed_tools"])
	}
	if v, ok := p["resources"].([]string); !ok || v == nil || len(v) != 0 {
		t.Fatalf("params resources = %#v, want non-nil empty", p["resources"])
	}
	absent, err := parseSwarmWorker(map[string]any{"initial_task": "t", "model": "m"}, 0, 120, swarmDefaults{})
	if err != nil {
		t.Fatal(err)
	}
	if absent.allowedTools != nil {
		t.Fatalf("absent allowed_tools must be nil (inherited), got %#v", absent.allowedTools)
	}
	if _, ok := absent.params()["allowed_tools"]; ok {
		t.Fatalf("absent allowed_tools must omit key in params")
	}
}

func TestSubagentTool_SwarmMixedModelsConcurrentOrdered(t *testing.T) {
	installDelegationGuardForTest(t)
	t.Setenv(DelegationDepthEnvVar, "0")
	var started atomic.Int32
	release := make(chan struct{})
	manager := subagent.NewManager(builtinSubagentRunnerFunc(func(ctx context.Context, request subagent.Request, _ func(int)) (string, error) {
		if started.Add(1) == 2 {
			close(release)
		}
		select {
		case <-release:
		case <-ctx.Done():
			return "", ctx.Err()
		}
		return "answer:" + request.Model, nil
	}), 2)
	t.Cleanup(func() { _ = manager.Close() })
	tool := &SubagentTool{manager: manager}
	tool.SetCoordinator(subagent.NewCoordinator(manager))
	result, err := tool.ExecuteUserCommand(context.Background(), map[string]any{
		"action":          "swarm",
		"timeout_seconds": float64(30),
		"workers": []any{
			map[string]any{"initial_task": "first", "model": "openai/gpt-x"},
			map[string]any{"initial_task": "second", "model": "anthropic/claude-y"},
		},
	})
	if err != nil || !result.Success {
		t.Fatalf("swarm result=%+v err=%v", result, err)
	}
	records := parseSwarmRecords(t, result)
	if len(records) != 2 || records[0].Model != "openai/gpt-x" || records[1].Model != "anthropic/claude-y" {
		t.Fatalf("records out of order: %+v", records)
	}
	if records[0].RunID == "" || records[1].RunID == "" || records[0].RunID == records[1].RunID {
		t.Fatalf("run ids: %+v", records)
	}
	if !strings.Contains(records[0].Answer+records[0].Summary, "openai/gpt-x") || !strings.Contains(records[1].Answer+records[1].Summary, "anthropic/claude-y") {
		t.Fatalf("answers: %+v", records)
	}
}

func TestSubagentTool_SwarmRejectsInvalidWorkerBeforeStart(t *testing.T) {
	installDelegationGuardForTest(t)
	var calls atomic.Int32
	manager := subagent.NewManager(builtinSubagentRunnerFunc(func(_ context.Context, request subagent.Request, _ func(int)) (string, error) {
		calls.Add(1)
		return "done", nil
	}), 2)
	t.Cleanup(func() { _ = manager.Close() })
	tool := &SubagentTool{manager: manager}
	tool.SetCoordinator(subagent.NewCoordinator(manager))
	result, err := tool.ExecuteUserCommand(context.Background(), map[string]any{
		"action": "swarm",
		"workers": []any{
			map[string]any{"initial_task": "ok", "model": "openai/gpt-x"},
			map[string]any{"initial_task": "bad", "model": "anthropic/claude-y", "bogus": float64(1)},
		},
	})
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if result.Success || result.Error == "" {
		t.Fatalf("expected failure with group error: %+v", result)
	}
	if calls.Load() != 0 {
		t.Fatalf("runner called %d times, want 0", calls.Load())
	}
}

func TestSubagentTool_SwarmOneWorkerFailsPreservesOther(t *testing.T) {
	installDelegationGuardForTest(t)
	t.Setenv(DelegationDepthEnvVar, "0")
	manager := subagent.NewManager(builtinSubagentRunnerFunc(func(_ context.Context, request subagent.Request, _ func(int)) (string, error) {
		if request.Model == "anthropic/claude-y" {
			return "", fmt.Errorf("worker failed")
		}
		return "answer:" + request.Model, nil
	}), 2)
	t.Cleanup(func() { _ = manager.Close() })
	tool := &SubagentTool{manager: manager}
	tool.SetCoordinator(subagent.NewCoordinator(manager))
	result, err := tool.ExecuteUserCommand(context.Background(), map[string]any{
		"action":          "swarm",
		"timeout_seconds": float64(30),
		"workers": []any{
			map[string]any{"initial_task": "first", "model": "openai/gpt-x"},
			map[string]any{"initial_task": "second", "model": "anthropic/claude-y"},
		},
	})
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if result.Success || result.Error == "" {
		t.Fatalf("expected group failure: %+v", result)
	}
	records := parseSwarmRecords(t, result)
	if len(records) != 2 {
		t.Fatalf("records: %+v", records)
	}
	if records[0].Error != "" || !strings.Contains(records[0].Answer+records[0].Summary, "openai/gpt-x") {
		t.Fatalf("sibling output not preserved: %+v", records[0])
	}
	if records[1].Error == "" {
		t.Fatalf("expected failing worker error: %+v", records[1])
	}
	if _, ok := result.DisplayData["workers"]; ok {
		t.Fatalf("DisplayData must not duplicate workers: %+v", result.DisplayData)
	}
}
