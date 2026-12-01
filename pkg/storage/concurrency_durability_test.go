package storage

import (
	"errors"
	"fmt"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestStoreSQLiteTxLockImmediate_ConcurrentReadWriteTransactions(t *testing.T) {
	store, err := New(filepath.Join(t.TempDir(), "txlock.db"))
	if err != nil {
		t.Fatalf("create store: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	now := time.Now()
	if err := store.CreateSession(&Session{
		ID:         "txlock-session",
		CreatedAt:  now,
		LastActive: now,
		Status:     SessionStatusActive,
	}); err != nil {
		t.Fatalf("create session: %v", err)
	}

	// Simulate classic SQLite read->write upgrade contention across multiple
	// goroutines; without _txlock=immediate this triggers immediate SQLITE_BUSY.
	const workers = 8
	const iters = 15
	errCh := make(chan error, workers*iters)
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for i := 0; i < iters; i++ {
				tx, err := store.db.Begin()
				if err != nil {
					errCh <- fmt.Errorf("worker %d iter %d begin: %w", worker, i, err)
					return
				}
				var count int
				if err := tx.QueryRow(`SELECT COUNT(*) FROM messages WHERE session_id = ?`, "txlock-session").Scan(&count); err != nil {
					_ = tx.Rollback()
					errCh <- fmt.Errorf("worker %d iter %d read: %w", worker, i, err)
					return
				}
				if _, err := tx.Exec(
					`INSERT INTO messages (session_id, role, content, timestamp, tokens) VALUES (?, ?, ?, ?, ?)`,
					"txlock-session", "user", fmt.Sprintf("w%d-i%d", worker, i), sqliteTimestamp(time.Now()), 1,
				); err != nil {
					_ = tx.Rollback()
					errCh <- fmt.Errorf("worker %d iter %d write: %w", worker, i, err)
					return
				}
				if err := tx.Commit(); err != nil {
					errCh <- fmt.Errorf("worker %d iter %d commit: %w", worker, i, err)
					return
				}
			}
		}(w)
	}
	wg.Wait()
	close(errCh)

	for err := range errCh {
		t.Fatalf("concurrent read->write tx failed: %v", err)
	}

	msgs, err := store.GetAllMessages("txlock-session")
	if err != nil {
		t.Fatalf("get messages: %v", err)
	}
	if len(msgs) != workers*iters {
		t.Fatalf("saved messages = %d, want %d", len(msgs), workers*iters)
	}
}

func TestBatchWriter_RetainsAndRetriesOnTransientFailure(t *testing.T) {
	store, err := New(filepath.Join(t.TempDir(), "batch-retry.db"))
	if err != nil {
		t.Fatalf("create store: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	now := time.Now()
	if err := store.CreateSession(&Session{
		ID:         "retry-session",
		CreatedAt:  now,
		LastActive: now,
		Status:     SessionStatusActive,
	}); err != nil {
		t.Fatalf("create session: %v", err)
	}

	var errorCallbacks atomic.Int32
	var droppedReported atomic.Int32
	writer := store.NewBatchWriter(2, 20*time.Millisecond,
		WithMaxRetries(3),
		WithErrorHandler(func(_ error, dropped int) {
			errorCallbacks.Add(1)
			droppedReported.Add(int32(dropped))
		}),
	)
	t.Cleanup(func() { _ = writer.Close() })

	var attempts atomic.Int32
	transientErr := errors.New("temporary sqlite busy")
	writer.saveBatch = func(msgs []*Message) error {
		if attempts.Add(1) <= 2 {
			return transientErr
		}
		return store.SaveMessagesBatch(msgs)
	}

	msg1 := &Message{SessionID: "retry-session", Role: "user", Content: "first", Timestamp: now, Tokens: 1}
	msg2 := &Message{SessionID: "retry-session", Role: "user", Content: "second", Timestamp: now.Add(time.Second), Tokens: 2}
	if err := writer.Add(msg1); err != nil {
		t.Fatalf("add msg1: %v", err)
	}
	// Second message hits maxSize=2 and triggers first flush, which fails transiently.
	if err := writer.Add(msg2); !errors.Is(err, transientErr) {
		t.Fatalf("add msg2 err = %v, want %v", err, transientErr)
	}
	if got := writer.BatchSize(); got != 2 {
		t.Fatalf("batch size after transient failure = %d, want 2 retained", got)
	}

	// Second attempt fails too; messages must still be retained.
	if err := writer.Flush(); !errors.Is(err, transientErr) {
		t.Fatalf("second flush err = %v, want %v", err, transientErr)
	}
	if got := writer.BatchSize(); got != 2 {
		t.Fatalf("batch size after second failure = %d, want 2 retained", got)
	}

	// Add a third message and flush; third attempt succeeds and preserves order.
	msg3 := &Message{SessionID: "retry-session", Role: "user", Content: "third", Timestamp: now.Add(2 * time.Second), Tokens: 3}
	if err := writer.Add(msg3); err != nil {
		t.Fatalf("add msg3: %v", err)
	}
	if err := writer.Flush(); err != nil {
		t.Fatalf("third flush err = %v, want nil", err)
	}

	saved, err := store.GetAllMessages("retry-session")
	if err != nil {
		t.Fatalf("get messages: %v", err)
	}
	if len(saved) != 3 {
		t.Fatalf("saved messages = %d, want 3", len(saved))
	}
	if saved[0].Content != "first" || saved[1].Content != "second" || saved[2].Content != "third" {
		t.Fatalf("unexpected message order: %q, %q, %q", saved[0].Content, saved[1].Content, saved[2].Content)
	}

	stats := writer.Stats()
	if stats.FlushErrors != 2 || stats.Retries != 2 || stats.DroppedMessages != 0 || stats.FlushedMessages != 3 {
		t.Fatalf("unexpected stats: %+v", stats)
	}
	if !errors.Is(writer.LastError(), transientErr) {
		t.Fatalf("LastError() = %v, want %v", writer.LastError(), transientErr)
	}
	if errorCallbacks.Load() != 2 || droppedReported.Load() != 0 {
		t.Fatalf("error callbacks=%d dropped=%d, want 2 and 0", errorCallbacks.Load(), droppedReported.Load())
	}
}

func TestBatchWriter_DropsAfterMaxRetriesExhausted(t *testing.T) {
	store, err := New(filepath.Join(t.TempDir(), "batch-drop.db"))
	if err != nil {
		t.Fatalf("create store: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	var lastDropped atomic.Int32
	writer := store.NewBatchWriter(10, time.Hour,
		WithMaxRetries(2),
		WithErrorHandler(func(_ error, dropped int) {
			lastDropped.Store(int32(dropped))
		}),
	)
	t.Cleanup(func() { _ = writer.Close() })

	permErr := errors.New("disk full")
	writer.saveBatch = func(_ []*Message) error {
		return permErr
	}

	for i := 0; i < 3; i++ {
		if err := writer.Add(&Message{SessionID: "s", Role: "user", Content: fmt.Sprintf("m%d", i), Timestamp: time.Now()}); err != nil {
			t.Fatalf("add %d: %v", i, err)
		}
	}

	// Failure 1 and 2 retain the batch (retries <= 2).
	if err := writer.Flush(); !errors.Is(err, permErr) {
		t.Fatalf("flush 1 err = %v", err)
	}
	if writer.BatchSize() != 3 {
		t.Fatalf("batch size after retry 1 = %d, want 3", writer.BatchSize())
	}
	if err := writer.Flush(); !errors.Is(err, permErr) {
		t.Fatalf("flush 2 err = %v", err)
	}
	if writer.BatchSize() != 3 {
		t.Fatalf("batch size after retry 2 = %d, want 3", writer.BatchSize())
	}

	// Failure 3 exceeds maxRetries=2 and drops the batch cleanly.
	if err := writer.Flush(); !errors.Is(err, permErr) {
		t.Fatalf("flush 3 err = %v", err)
	}
	if writer.BatchSize() != 0 {
		t.Fatalf("batch size after exhausting retries = %d, want 0", writer.BatchSize())
	}
	if lastDropped.Load() != 3 {
		t.Fatalf("reported dropped = %d, want 3", lastDropped.Load())
	}
	stats := writer.Stats()
	if stats.FlushErrors != 3 || stats.Retries != 2 || stats.DroppedMessages != 3 {
		t.Fatalf("unexpected stats: %+v", stats)
	}
}

func TestBatchWriter_BoundsPendingQueueOnRepeatedFailures(t *testing.T) {
	store, err := New(filepath.Join(t.TempDir(), "batch-cap.db"))
	if err != nil {
		t.Fatalf("create store: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	writer := store.NewBatchWriter(2, time.Hour,
		WithMaxRetries(10),
		WithMaxPending(3),
	)
	t.Cleanup(func() { _ = writer.Close() })

	writer.saveBatch = func(_ []*Message) error {
		return errors.New("write blocked")
	}

	for i := 0; i < 6; i++ {
		_ = writer.Add(&Message{SessionID: "s", Role: "user", Content: fmt.Sprintf("m%d", i), Timestamp: time.Now()})
	}

	if got := writer.BatchSize(); got > 3 {
		t.Fatalf("pending batch size = %d, exceeds maxPending=3", got)
	}
	if stats := writer.Stats(); stats.DroppedMessages == 0 {
		t.Fatalf("expected overflow drops when pending cap exceeded, stats=%+v", stats)
	}
}

func TestStoreNotify_PreservesOrderAndBoundsGoroutines(t *testing.T) {
	store, err := New(filepath.Join(t.TempDir(), "notify-order.db"))
	if err != nil {
		t.Fatalf("create store: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	const total = 100
	received := make([]string, 0, total)
	done := make(chan struct{})
	var mu sync.Mutex
	store.AddObserver(ObserverFunc(func(e Event) {
		mu.Lock()
		received = append(received, e.EntityID)
		if len(received) == total {
			close(done)
		}
		mu.Unlock()
	}))

	beforeGoroutines := runtime.NumGoroutine()
	for i := 0; i < total; i++ {
		store.notify(Event{Type: EventMessageCreated, EntityID: fmt.Sprintf("%d", i)})
	}
	afterGoroutines := runtime.NumGoroutine()

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		mu.Lock()
		got := len(received)
		mu.Unlock()
		t.Fatalf("timed out waiting for observer events; received %d/%d", got, total)
	}

	mu.Lock()
	for i, id := range received {
		want := fmt.Sprintf("%d", i)
		if id != want {
			mu.Unlock()
			t.Fatalf("event %d out of order: got %q, want %q", i, id, want)
		}
	}
	mu.Unlock()

	if delta := afterGoroutines - beforeGoroutines; delta > 10 {
		t.Fatalf("goroutine count spiked by %d during %d notify calls; expected bounded fan-out", delta, total)
	}
}

func TestStoreNotify_DropsWhenObserverStalledWithoutBlockingWriter(t *testing.T) {
	store, err := New(filepath.Join(t.TempDir(), "notify-drop.db"))
	if err != nil {
		t.Fatalf("create store: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	started := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	store.AddObserver(ObserverFunc(func(Event) {
		once.Do(func() { close(started) })
		<-release
	}))

	// Trigger the observer so it blocks in its single worker goroutine.
	store.notify(Event{Type: EventMessageCreated, EntityID: "trigger"})
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("observer never started")
	}

	// Send more events than the bounded buffer; notify must never block and must count drops.
	start := time.Now()
	const burst = defaultObserverBufferSize + 50
	for i := 0; i < burst; i++ {
		store.notify(Event{Type: EventMessageCreated, EntityID: fmt.Sprintf("%d", i)})
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("notify blocked for %s on stalled observer", elapsed)
	}
	if dropped := store.DroppedObserverEvents(); dropped < 50 {
		t.Fatalf("DroppedObserverEvents() = %d, want >= 50", dropped)
	}

	close(release)
}
