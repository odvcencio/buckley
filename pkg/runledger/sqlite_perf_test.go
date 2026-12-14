package runledger

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

// TestNew_SQLiteWALPragmas verifies that New (exercised via newTestStore,
// which opens the database under t.TempDir()) applies the WAL throughput
// pragmas: synchronous=NORMAL (1) and temp_store=MEMORY (2).
func TestNew_SQLiteWALPragmas(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()

	// Pin a single pooled connection so both pragmas are read from a
	// connection opened by New with the DSN pragmas applied.
	conn, err := store.DB().Conn(ctx)
	if err != nil {
		t.Fatalf("DB().Conn() error = %v", err)
	}
	defer func() { _ = conn.Close() }()

	var synchronous int
	if err := conn.QueryRowContext(ctx, `PRAGMA synchronous`).Scan(&synchronous); err != nil {
		t.Fatalf("PRAGMA synchronous error = %v", err)
	}
	if synchronous != 1 {
		t.Fatalf("PRAGMA synchronous = %d, want 1 (NORMAL)", synchronous)
	}

	var tempStore int
	if err := conn.QueryRowContext(ctx, `PRAGMA temp_store`).Scan(&tempStore); err != nil {
		t.Fatalf("PRAGMA temp_store error = %v", err)
	}
	if tempStore != 2 {
		t.Fatalf("PRAGMA temp_store = %d, want 2 (MEMORY)", tempStore)
	}
}

// TestAppend_ConcurrentGapFreeSequences verifies the single-statement
// appendOnce fast path assigns gap-free monotonic sequences 1..N under
// concurrent Append calls on one run.
func TestAppend_ConcurrentGapFreeSequences(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()

	run, err := store.StartRun(ctx, AgentRun{SessionID: "sess-perf-concurrent"})
	if err != nil {
		t.Fatalf("StartRun() error = %v", err)
	}

	const n = 50
	start := make(chan struct{})
	sequences := make(chan int64, n)
	errs := make(chan error, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			appended, err := store.Append(ctx, Event{
				ID:      fmt.Sprintf("evt-perf-concurrent-%d", i),
				RunID:   run.RunID,
				Type:    EventToolStarted,
				Payload: map[string]any{"i": i},
			})
			if err != nil {
				errs <- err
				return
			}
			sequences <- appended.Sequence
		}(i)
	}
	close(start)
	wg.Wait()
	close(sequences)
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent Append() error = %v", err)
	}

	seen := make(map[int64]bool, n)
	for seq := range sequences {
		if seen[seq] {
			t.Fatalf("duplicate sequence %d", seq)
		}
		seen[seq] = true
	}
	for want := int64(1); want <= n; want++ {
		if !seen[want] {
			t.Fatalf("missing sequence %d (gap under concurrency)", want)
		}
	}

	events, err := store.ListEvents(ctx, EventQuery{RunID: run.RunID})
	if err != nil {
		t.Fatalf("ListEvents() error = %v", err)
	}
	if len(events) != n {
		t.Fatalf("ListEvents() returned %d events, want %d", len(events), n)
	}
	for i, ev := range events {
		if ev.Sequence != int64(i+1) {
			t.Fatalf("events[%d].Sequence = %d, want %d", i, ev.Sequence, i+1)
		}
	}
}

// TestAppendOnce_IdempotentReplay verifies that re-appending an identical
// event with the same event_id takes the ON CONFLICT fallback, reports
// created=false, and returns the original sequence without duplicating the row.
func TestAppendOnce_IdempotentReplay(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()

	run, err := store.StartRun(ctx, AgentRun{SessionID: "sess-perf-idempotent"})
	if err != nil {
		t.Fatalf("StartRun() error = %v", err)
	}

	event := Event{
		ID:        "evt-perf-idempotent",
		RunID:     run.RunID,
		Type:      EventToolStarted,
		Timestamp: time.Date(2026, 8, 20, 8, 0, 0, 0, time.UTC),
		Payload:   map[string]any{"turn": 1},
	}
	first, err := store.Append(ctx, event)
	if err != nil {
		t.Fatalf("Append() first error = %v", err)
	}
	if first.Sequence != 1 {
		t.Fatalf("first Sequence = %d, want 1", first.Sequence)
	}

	// Public replay: same event_id and payload returns the original sequence.
	replayed, err := store.Append(ctx, first)
	if err != nil {
		t.Fatalf("Append() replay error = %v", err)
	}
	if replayed.Sequence != first.Sequence {
		t.Fatalf("replay Sequence = %d, want original %d", replayed.Sequence, first.Sequence)
	}

	// Internal fast path: the replay must report created=false.
	payloadJSON, err := marshalJSONMap(first.Payload)
	if err != nil {
		t.Fatalf("marshalJSONMap() error = %v", err)
	}
	evidenceIDsJSON, err := marshalJSONStrings(first.EvidenceIDs)
	if err != nil {
		t.Fatalf("marshalJSONStrings(evidence) error = %v", err)
	}
	receiptIDsJSON, err := marshalJSONStrings(first.ReceiptIDs)
	if err != nil {
		t.Fatalf("marshalJSONStrings(receipts) error = %v", err)
	}
	again, created, err := store.appendOnce(ctx, first, payloadJSON, evidenceIDsJSON, receiptIDsJSON, false)
	if err != nil {
		t.Fatalf("appendOnce() replay error = %v", err)
	}
	if created {
		t.Fatal("appendOnce() replay created = true, want false")
	}
	if again.Sequence != first.Sequence {
		t.Fatalf("appendOnce() replay Sequence = %d, want original %d", again.Sequence, first.Sequence)
	}

	events, err := store.ListEvents(ctx, EventQuery{RunID: run.RunID})
	if err != nil {
		t.Fatalf("ListEvents() error = %v", err)
	}
	if len(events) != 1 {
		t.Fatalf("ListEvents() returned %d events, want 1", len(events))
	}
}

// TestAppendOnce_ImmutableConflict verifies that re-appending a modified
// payload under the same event_id is rejected with the immutable-event
// conflict error from the ON CONFLICT fallback comparison.
func TestAppendOnce_ImmutableConflict(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()

	run, err := store.StartRun(ctx, AgentRun{SessionID: "sess-perf-conflict"})
	if err != nil {
		t.Fatalf("StartRun() error = %v", err)
	}

	event := Event{
		ID:        "evt-perf-conflict",
		RunID:     run.RunID,
		Type:      EventToolStarted,
		Timestamp: time.Date(2026, 8, 20, 8, 0, 0, 0, time.UTC),
		Payload:   map[string]any{"turn": 1},
	}
	first, err := store.Append(ctx, event)
	if err != nil {
		t.Fatalf("Append() first error = %v", err)
	}

	modified := first
	modified.Payload = map[string]any{"turn": 2}
	_, err = store.Append(ctx, modified)
	if err == nil {
		t.Fatal("Append() accepted modified payload for existing event_id, want immutable conflict error")
	}
	if !strings.Contains(err.Error(), "conflicts with an existing immutable event") {
		t.Fatalf("Append() modified replay error = %v, want immutable event conflict", err)
	}

	events, err := store.ListEvents(ctx, EventQuery{RunID: run.RunID})
	if err != nil {
		t.Fatalf("ListEvents() error = %v", err)
	}
	if len(events) != 1 || events[0].Sequence != first.Sequence {
		t.Fatalf("ListEvents() = %+v, want exactly the original event", events)
	}
}
