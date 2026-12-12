package goalloop

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"time"

	"m31labs.dev/buckley/pkg/runledger"
	"m31labs.dev/buckley/pkg/taskstate"
)

// QueueItem is one runnable task in priority order, joined from the
// ledger's event-derived status and the task's latest checkpoint.
type QueueItem struct {
	TaskID   string
	Title    string
	Priority int
	Status   string
	// NextActions comes from the latest checkpoint; the scheduler
	// prefers tasks whose next action is cheap verification when debt
	// is high (G7 refines this; G6 orders by priority then creation).
	NextActions []taskstate.NextAction

	blocker *taskstate.Blocker
}

// retryDue reports whether a blocker's retry timer exists and has passed.
func retryDue(blocker *taskstate.Blocker) bool {
	return blocker != nil && blocker.RetryAfter != nil && !blocker.RetryAfter.After(time.Now())
}

// BuildQueue rebuilds the next-action queue for a goal run purely from
// durable state: task.created events order and describe the tasks, the
// latest checkpoint per task carries live status and next actions.
// Blocked, parked, and completed tasks stay out of the queue. This is
// the restart path too: a crashed process calls BuildQueue and continues
// (design section 5.3).
func (l *Loop) BuildQueue(ctx context.Context, runID string) ([]QueueItem, error) {
	events, err := l.ledger.ListEvents(ctx, runledger.EventQuery{RunID: runID, Types: []string{runledger.EventTaskCreated}})
	if err != nil {
		return nil, fmt.Errorf("goalloop: list events: %w", err)
	}
	createdByTask, err := firstCreatedByTask(runID, events)
	if err != nil {
		return nil, fmt.Errorf("goalloop: materialize run: %w", err)
	}

	type ordered struct {
		item QueueItem
		seq  int64
	}
	items := make([]ordered, 0, len(createdByTask))
	for taskID, created := range createdByTask {
		if payloadString(created.Payload, "kind") != "task" {
			continue
		}

		item := QueueItem{
			TaskID:   taskID,
			Title:    payloadString(created.Payload, "title"),
			Priority: payloadInt(created.Payload, "priority"),
			Status:   taskstate.StatusPending,
		}
		if state, err := l.checkpoints.ResumeState(ctx, taskID); err == nil {
			item.Status = state.Status
			item.NextActions = state.NextActions
			item.blocker = state.Blocker
		} else if !errors.Is(err, taskstate.ErrNoCheckpoint) {
			return nil, fmt.Errorf("goalloop: resume %s: %w", taskID, err)
		}

		switch item.Status {
		case taskstate.StatusCompleted:
			continue
		case taskstate.StatusBlocked, taskstate.StatusParked:
			// Retry-after unparking (design 5.5): a blocked or parked
			// task whose retry timer has passed re-enters the queue;
			// one with no timer waits for an external state change.
			if !retryDue(item.blocker) {
				continue
			}
			item.Status = taskstate.StatusPending
		}
		items = append(items, ordered{item: item, seq: created.Sequence})
	}

	sort.Slice(items, func(i, j int) bool {
		if items[i].item.Priority != items[j].item.Priority {
			return items[i].item.Priority < items[j].item.Priority
		}
		return items[i].seq < items[j].seq
	})

	queue := make([]QueueItem, 0, len(items))
	for _, o := range items {
		queue = append(queue, o.item)
	}
	return queue, nil
}

// Selected event streams contain intentional sequence gaps. Keep the first
// creation facts without expanding those gaps into an audit-sized slice.
func firstCreatedByTask(runID string, events []runledger.Event) (map[string]runledger.Event, error) {
	created := map[string]runledger.Event{}
	var lastSequence int64
	for i, ev := range events {
		if ev.RunID != "" && ev.RunID != runID {
			return nil, fmt.Errorf("event %s belongs to run %s, not %s", ev.ID, ev.RunID, runID)
		}
		if i > 0 && ev.Sequence <= lastSequence {
			return nil, fmt.Errorf("events out of order at index %d: sequence %d did not increase past %d", i, ev.Sequence, lastSequence)
		}
		lastSequence = ev.Sequence
		if ev.Type == runledger.EventTaskCreated && ev.TaskID != "" {
			if _, exists := created[ev.TaskID]; !exists {
				created[ev.TaskID] = ev
			}
		}
	}
	return created, nil
}

func payloadString(payload map[string]any, key string) string {
	if payload == nil {
		return ""
	}
	s, _ := payload[key].(string)
	return s
}

func payloadInt(payload map[string]any, key string) int {
	if payload == nil {
		return 0
	}
	switch v := payload[key].(type) {
	case int:
		return v
	case int64:
		return int(v)
	case float64:
		return int(v)
	}
	return 0
}
