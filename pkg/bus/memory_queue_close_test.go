package bus

import (
	"context"
	"errors"
	"sync"
	"testing"
)

func TestMemoryQueue_CloseDrainsAndNeverPanics(t *testing.T) {
	b := NewMemoryBus()
	q := b.Queue("jobs")
	ctx := context.Background()

	if err := q.Push(ctx, []byte("buffered")); err != nil {
		t.Fatalf("push buffered: %v", err)
	}
	if err := b.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	// Buffered item drains before ErrClosed.
	task, err := q.Pull(ctx)
	if err != nil || string(task.Data) != "buffered" {
		t.Fatalf("expected drained task, got task=%+v err=%v", task, err)
	}
	if _, err := q.Pull(ctx); !errors.Is(err, ErrClosed) {
		t.Fatalf("expected ErrClosed after drain, got %v", err)
	}
	if err := q.Push(ctx, []byte("after")); !errors.Is(err, ErrClosed) {
		t.Fatalf("expected ErrClosed on push after close, got %v", err)
	}
	if err := q.Nack(ctx, task.ID); !errors.Is(err, ErrClosed) {
		t.Fatalf("expected ErrClosed on nack after close, got %v", err)
	}

	// Concurrent Push/Pull/Nack + Close must not panic under -race.
	b2 := NewMemoryBus()
	q2 := b2.Queue("stress")
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(2)
		go func() {
			defer wg.Done()
			for j := 0; j < 200; j++ {
				_ = q2.Push(ctx, []byte("x"))
			}
		}()
		go func() {
			defer wg.Done()
			for j := 0; j < 200; j++ {
				tsk, err := q2.Pull(ctx)
				if err != nil {
					return
				}
				if j%2 == 0 {
					_ = q2.Nack(ctx, tsk.ID)
				} else {
					_ = q2.Ack(ctx, tsk.ID)
				}
			}
		}()
	}
	_ = b2.Close()
	wg.Wait()
}
