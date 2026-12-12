package builtin

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"m31labs.dev/buckley/pkg/subagent"
)

type swarmReceiptCollector struct {
	mu       sync.Mutex
	records  []swarmRecord
	counts   map[int]int
	fast     chan struct{}
	fastOnce sync.Once
}

func (c *swarmReceiptCollector) callback(raw json.RawMessage) {
	var rec swarmRecord
	if err := json.Unmarshal(raw, &rec); err != nil {
		return
	}
	c.mu.Lock()
	c.records = append(c.records, rec)
	if c.counts == nil {
		c.counts = make(map[int]int)
	}
	c.counts[rec.Index]++
	c.mu.Unlock()
	if rec.Index == 0 && rec.Error == "" && c.fast != nil {
		c.fastOnce.Do(func() { close(c.fast) })
	}
}

func (c *swarmReceiptCollector) snapshot() ([]swarmRecord, map[int]int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	recs := append([]swarmRecord(nil), c.records...)
	counts := make(map[int]int, len(c.counts))
	for k, v := range c.counts {
		counts[k] = v
	}
	return recs, counts
}

func TestSubagentTool_SwarmReceiptFastCallbackBeforeSlowFinish(t *testing.T) {
	installDelegationGuardForTest(t)
	t.Setenv(DelegationDepthEnvVar, "0")

	releaseSlow := make(chan struct{})
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(releaseSlow) }) }
	t.Cleanup(release)

	manager := subagent.NewManager(builtinSubagentRunnerFunc(func(ctx context.Context, request subagent.Request, _ func(int)) (string, error) {
		if request.Model == "slow/model" {
			select {
			case <-releaseSlow:
			case <-ctx.Done():
				return "", ctx.Err()
			}
		}
		return "answer:" + request.Model, nil
	}), 2)
	t.Cleanup(func() { _ = manager.Close() })

	collector := &swarmReceiptCollector{counts: make(map[int]int), fast: make(chan struct{})}
	ctx := WithSwarmReceipt(context.Background(), collector.callback)

	tool := &SubagentTool{manager: manager}
	tool.SetCoordinator(subagent.NewCoordinator(manager))

	type outcome struct {
		result *Result
		err    error
	}
	done := make(chan outcome, 1)
	go func() {
		result, err := tool.ExecuteUserCommand(ctx, map[string]any{
			"action":          "swarm",
			"timeout_seconds": float64(30),
			"workers": []any{
				map[string]any{"initial_task": "fast", "model": "fast/model"},
				map[string]any{"initial_task": "slow", "model": "slow/model"},
			},
		})
		done <- outcome{result, err}
	}()

	select {
	case <-collector.fast:
	case <-time.After(10 * time.Second):
		t.Fatal("successful receipt for fast worker did not arrive before slow worker was released")
	}
	// Slow worker has not been released yet, so exactly the fast receipt exists.
	recs, counts := collector.snapshot()
	if len(recs) != 1 || recs[0].Index != 0 || counts[0] != 1 {
		t.Fatalf("expected only fast receipt before slow release, got %+v counts=%v", recs, counts)
	}
	if !strings.Contains(recs[0].Answer+recs[0].Summary, "fast/model") {
		t.Fatalf("fast receipt answer not preserved: %+v", recs[0])
	}

	release()
	var out outcome
	select {
	case out = <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("swarm did not finish after slow worker release")
	}
	if out.err != nil || !out.result.Success {
		t.Fatalf("swarm result=%+v err=%v", out.result, out.err)
	}
	records := parseSwarmRecords(t, out.result)
	if len(records) != 2 || records[0].Index != 0 || records[1].Index != 1 {
		t.Fatalf("records must carry explicit indexes in order: %+v", records)
	}
	if !strings.Contains(records[0].Answer+records[0].Summary, "fast/model") || !strings.Contains(records[1].Answer+records[1].Summary, "slow/model") {
		t.Fatalf("answers not preserved in records: %+v", records)
	}
	recs, counts = collector.snapshot()
	if len(recs) != 2 || counts[0] != 1 || counts[1] != 1 {
		t.Fatalf("receipt must fire exactly once per worker, got %+v counts=%v", recs, counts)
	}
	byIndex := map[int]swarmRecord{recs[0].Index: recs[0], recs[1].Index: recs[1]}
	if byIndex[0].Answer != records[0].Answer && byIndex[0].Summary != records[0].Summary {
		t.Fatalf("fast receipt does not match record: receipt=%+v record=%+v", byIndex[0], records[0])
	}
	if byIndex[1].Answer != records[1].Answer && byIndex[1].Summary != records[1].Summary {
		t.Fatalf("slow receipt does not match record: receipt=%+v record=%+v", byIndex[1], records[1])
	}
}

func TestSubagentTool_SwarmReceiptExactlyOnceIncludingFailure(t *testing.T) {
	installDelegationGuardForTest(t)
	t.Setenv(DelegationDepthEnvVar, "0")

	manager := subagent.NewManager(builtinSubagentRunnerFunc(func(_ context.Context, request subagent.Request, _ func(int)) (string, error) {
		if request.Model == "anthropic/claude-y" {
			return "", fmt.Errorf("worker failed")
		}
		return "answer:" + request.Model, nil
	}), 2)
	t.Cleanup(func() { _ = manager.Close() })

	collector := &swarmReceiptCollector{counts: make(map[int]int)}
	ctx := WithSwarmReceipt(context.Background(), collector.callback)

	tool := &SubagentTool{manager: manager}
	tool.SetCoordinator(subagent.NewCoordinator(manager))
	result, err := tool.ExecuteUserCommand(ctx, map[string]any{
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
	if len(records) != 2 || records[0].Index != 0 || records[1].Index != 1 {
		t.Fatalf("records must carry explicit indexes: %+v", records)
	}
	if records[0].Error != "" || !strings.Contains(records[0].Answer+records[0].Summary, "openai/gpt-x") {
		t.Fatalf("sibling output not preserved: %+v", records[0])
	}
	if records[1].Error == "" {
		t.Fatalf("expected failing worker error: %+v", records[1])
	}

	recs, counts := collector.snapshot()
	if len(recs) != 2 || counts[0] != 1 || counts[1] != 1 {
		t.Fatalf("receipt must fire exactly once per terminal worker incl failure, got %+v counts=%v", recs, counts)
	}
	byIndex := make(map[int]swarmRecord, len(recs))
	for _, rec := range recs {
		byIndex[rec.Index] = rec
	}
	if byIndex[0].Error != "" || !strings.Contains(byIndex[0].Answer+byIndex[0].Summary, "openai/gpt-x") {
		t.Fatalf("success receipt answer not preserved: %+v", byIndex[0])
	}
	if byIndex[1].Error == "" || !strings.Contains(byIndex[1].Error, records[1].Error) && byIndex[1].Error != records[1].Error {
		t.Fatalf("failure receipt error not preserved: receipt=%+v record=%+v", byIndex[1], records[1])
	}
}
