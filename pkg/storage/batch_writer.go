package storage

import (
	"log/slog"
	"sync"
	"time"
)

const (
	defaultBatchMaxSize    = 100
	defaultBatchMaxWait    = 100 * time.Millisecond
	defaultBatchMaxRetries = 3
	defaultBatchMinPending = 1000
)

// BatchWriterOption configures a BatchWriter.
type BatchWriterOption func(*BatchWriter)

// WithMaxRetries sets the maximum number of consecutive flush retries before a
// failing batch is discarded. A value of 0 disables retries; negative values
// keep the default.
func WithMaxRetries(retries int) BatchWriterOption {
	return func(bw *BatchWriter) {
		if retries >= 0 {
			bw.maxRetries = retries
		}
	}
}

// WithMaxPending sets the upper bound on retained pending messages when flushes
// fail and batches are re-queued.
func WithMaxPending(maxPending int) BatchWriterOption {
	return func(bw *BatchWriter) {
		if maxPending > 0 {
			bw.maxPending = maxPending
		}
	}
}

// WithErrorHandler registers a callback invoked whenever a batch flush fails.
// dropped reports how many messages were discarded on that failure (either due
// to retry exhaustion or pending-queue capping).
func WithErrorHandler(fn func(err error, dropped int)) BatchWriterOption {
	return func(bw *BatchWriter) {
		bw.onError = fn
	}
}

// BatchWriterStats reports durability and error metrics for a BatchWriter.
type BatchWriterStats struct {
	Pending         int
	FlushedMessages int64
	FlushErrors     int64
	Retries         int64
	DroppedMessages int64
	LastError       error
}

// BatchWriter provides asynchronous batching of message writes with automatic
// flushing based on batch size or timeout. This reduces transaction overhead
// when saving multiple messages in rapid succession.
//
// Usage:
//
//	writer := store.NewBatchWriter(100, 100*time.Millisecond)
//	defer writer.Close()
//	writer.Add(msg) // messages are batched and flushed automatically
//
// The writer is safe for concurrent use. Failed flushes retain their messages
// up to a bounded retry count and pending cap instead of silently dropping them.
type BatchWriter struct {
	store               *Store
	saveBatch           func([]*Message) error
	batch               []*Message
	maxSize             int
	maxWait             time.Duration
	maxRetries          int
	maxPending          int
	consecutiveFailures int
	flushedMessages     int64
	flushErrors         int64
	retries             int64
	droppedMessages     int64
	lastErr             error
	onError             func(err error, dropped int)
	mu                  sync.Mutex
	timer               *time.Timer
	done                chan struct{}
	flushing            bool
	flushDone           *sync.Cond
	closeOnce           sync.Once
	closeErr            error
}

// NewBatchWriter creates a new batch writer with the specified batch size and
// maximum wait time. Messages are flushed when either maxSize messages have
// been accumulated or maxWait time has elapsed since the first message.
//
// For a store-configured batch writer, use store.NewMessageBatchWriter().
func (s *Store) NewBatchWriter(maxSize int, maxWait time.Duration, opts ...BatchWriterOption) *BatchWriter {
	if maxSize <= 0 {
		maxSize = defaultBatchMaxSize
	}
	if maxWait <= 0 {
		maxWait = defaultBatchMaxWait
	}
	maxPending := maxSize * 4
	if maxPending < defaultBatchMinPending {
		maxPending = defaultBatchMinPending
	}

	bw := &BatchWriter{
		store:      s,
		saveBatch:  s.SaveMessagesBatch,
		batch:      make([]*Message, 0, maxSize),
		maxSize:    maxSize,
		maxWait:    maxWait,
		maxRetries: defaultBatchMaxRetries,
		maxPending: maxPending,
		done:       make(chan struct{}),
	}
	for _, opt := range opts {
		if opt != nil {
			opt(bw)
		}
	}
	if bw.maxPending < bw.maxSize {
		bw.maxPending = bw.maxSize
	}
	bw.flushDone = sync.NewCond(&bw.mu)

	return bw
}

// Add adds a message to the batch. If the batch reaches maxSize, it is
// flushed immediately. Otherwise, a timer is started to flush after maxWait.
func (bw *BatchWriter) Add(msg *Message) error {
	bw.mu.Lock()
	defer bw.mu.Unlock()

	if bw.isClosedLocked() {
		return ErrStoreClosed
	}

	for bw.flushing && len(bw.batch) >= bw.maxPending {
		bw.flushDone.Wait()
		if bw.isClosedLocked() {
			return ErrStoreClosed
		}
	}

	bw.batch = append(bw.batch, msg)

	// Flush immediately if batch is full
	if len(bw.batch) >= bw.maxSize {
		return bw.flushLocked()
	}

	// Start timer on first message, but never arm one during a flush;
	// flush completion arms one for any pending batch.
	if len(bw.batch) == 1 && bw.timer == nil && !bw.flushing {
		bw.startTimer()
	}

	return nil
}

// Flush manually flushes the current batch, waiting for any in-flight flush to
// finish first.
func (bw *BatchWriter) Flush() error {
	bw.mu.Lock()
	defer bw.mu.Unlock()
	for bw.flushing {
		bw.flushDone.Wait()
	}
	return bw.flushLocked()
}

// Close stops the batch writer and flushes any remaining messages.
func (bw *BatchWriter) Close() error {
	bw.closeOnce.Do(func() {
		bw.mu.Lock()
		close(bw.done)
		if bw.timer != nil {
			bw.timer.Stop()
			bw.timer = nil
		}

		for bw.flushing {
			bw.flushDone.Wait()
		}
		bw.closeErr = bw.flushLocked()
		bw.mu.Unlock()
	})
	return bw.closeErr
}

// Stats returns a snapshot of durability and error metrics for this writer.
func (bw *BatchWriter) Stats() BatchWriterStats {
	bw.mu.Lock()
	defer bw.mu.Unlock()
	return BatchWriterStats{
		Pending:         len(bw.batch),
		FlushedMessages: bw.flushedMessages,
		FlushErrors:     bw.flushErrors,
		Retries:         bw.retries,
		DroppedMessages: bw.droppedMessages,
		LastError:       bw.lastErr,
	}
}

// LastError returns the most recent flush error observed by the writer.
func (bw *BatchWriter) LastError() error {
	bw.mu.Lock()
	defer bw.mu.Unlock()
	return bw.lastErr
}

func (bw *BatchWriter) isClosedLocked() bool {
	select {
	case <-bw.done:
		return true
	default:
		return false
	}
}

// flushLocked flushes the batch while holding the lock.
// Must be called with lock held.
func (bw *BatchWriter) flushLocked() error {
	if len(bw.batch) == 0 || bw.flushing {
		return nil
	}

	// Stop any running timer
	if bw.timer != nil {
		bw.timer.Stop()
		bw.timer = nil
	}

	// Save messages using batch insert
	batch := bw.batch
	bw.batch = make([]*Message, 0, bw.maxSize)

	// Guard against re-entrant calls during the mutex gap
	bw.flushing = true
	saveFn := bw.saveBatch

	// Release lock during database operation
	bw.mu.Unlock()
	err := saveFn(batch)
	bw.mu.Lock()

	bw.flushing = false

	dropped := 0
	onError := bw.onError
	if err != nil {
		bw.flushErrors++
		bw.lastErr = err
		bw.consecutiveFailures++
		if bw.consecutiveFailures <= bw.maxRetries {
			bw.retries++
			total := len(batch) + len(bw.batch)
			if total > bw.maxPending {
				dropped = total - bw.maxPending
			}
			bw.droppedMessages += int64(dropped)
			retained := make([]*Message, 0, total-dropped)
			retained = append(retained, batch[dropped:]...)
			retained = append(retained, bw.batch...)
			bw.batch = retained
		} else {
			dropped = len(batch)
			bw.droppedMessages += int64(dropped)
			bw.consecutiveFailures = 0
			slog.Error("batch writer dropped messages after exhausting retries",
				"dropped", dropped,
				"retries", bw.maxRetries,
				"error", err,
			)
		}
	} else {
		bw.consecutiveFailures = 0
		bw.flushedMessages += int64(len(batch))
	}

	if !bw.isClosedLocked() && len(bw.batch) > 0 && bw.timer == nil {
		bw.startTimer()
	}

	bw.flushDone.Broadcast()

	if err != nil && onError != nil {
		bw.mu.Unlock()
		onError(err, dropped)
		bw.mu.Lock()
	}

	return err
}

// startTimer starts the flush timer.
// Must be called with lock held.
func (bw *BatchWriter) startTimer() {
	if bw.timer != nil {
		bw.timer.Stop()
	}

	var timer *time.Timer
	timer = time.AfterFunc(bw.maxWait, func() {
		bw.mu.Lock()
		defer bw.mu.Unlock()
		if bw.timer != timer {
			return
		}
		bw.timer = nil
		if err := bw.flushLocked(); err != nil {
			// Log but don't propagate -- timer callback has no caller to return to
			slog.Warn("batch writer flush failed", "error", err)
		}
	})
	bw.timer = timer
}

// BatchSize returns the current number of messages in the batch.
func (bw *BatchWriter) BatchSize() int {
	bw.mu.Lock()
	defer bw.mu.Unlock()
	return len(bw.batch)
}
