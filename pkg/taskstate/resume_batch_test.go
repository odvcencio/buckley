package taskstate

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"m31labs.dev/buckley/pkg/runledger"
)

type countingTaskHeads struct {
	CheckpointLedger
	reads int
}

func (c *countingTaskHeads) LatestTaskCheckpoint(ctx context.Context, id string) (runledger.TaskCheckpoint, error) {
	c.reads++
	return c.CheckpointLedger.LatestTaskCheckpoint(ctx, id)
}

type countingBatchTaskHeads struct {
	*countingTaskHeads
	batches int
}

func (c *countingBatchTaskHeads) VisitLatestTaskCheckpoints(ctx context.Context, ids []string, visit func(runledger.TaskCheckpoint) error) error {
	c.batches++
	return c.CheckpointLedger.(BatchCheckpointLedger).VisitLatestTaskCheckpoints(ctx, ids, visit)
}

func TestManager_VisitResumeStates_BatchAndFallback(t *testing.T) {
	manager, store := newTestManager(t)
	state := validState()
	ctx := t.Context()
	for _, summary := range []string{"first", "latest"} {
		state.Summary = summary
		if _, err := manager.Save(ctx, SaveInput{State: state, Reason: TriggerEditBatchEnd, SessionID: "s"}); err != nil {
			t.Fatal(err)
		}
	}
	state.TaskID = "other"
	if _, err := manager.Save(ctx, SaveInput{State: state, Reason: TriggerEditBatchEnd, SessionID: "s"}); err != nil {
		t.Fatal(err)
	}
	ids := []string{"task-001", "missing", "other"}
	single := &countingTaskHeads{CheckpointLedger: manager.ledger}
	batch := &countingBatchTaskHeads{countingTaskHeads: single}
	collect := func(ledger CheckpointLedger) map[string]CheckpointState {
		manager.ledger = ledger
		got := map[string]CheckpointState{}
		err := manager.VisitResumeStates(ctx, ids, func(id string, state CheckpointState) { got[id] = state })
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	got := collect(batch)
	if batch.batches != 1 || single.reads != 0 || len(got) != 2 || got["task-001"].Summary != "latest" {
		t.Fatalf("batch count %d single reads %d states %+v", batch.batches, single.reads, got)
	}
	if fallback := collect(single); single.reads != len(ids) || !reflect.DeepEqual(got, fallback) {
		t.Fatalf("fallback reads %d states %+v", single.reads, fallback)
	}
	if _, err := store.DB().Exec(`UPDATE task_checkpoints SET state_json='{' WHERE task_id='other'`); err != nil {
		t.Fatal(err)
	}
	for _, ledger := range []CheckpointLedger{batch, single} {
		manager.ledger = ledger
		if err := manager.VisitResumeStates(ctx, ids, func(string, CheckpointState) {}); err == nil || !strings.Contains(err.Error(), "other") {
			t.Fatalf("lost checkpoint validation error %v", err)
		}
	}
}
