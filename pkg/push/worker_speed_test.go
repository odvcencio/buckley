package push

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"m31labs.dev/buckley/pkg/storage"
)

func TestSendToSubscriptionsBoundsConcurrency(t *testing.T) {
	const count = 64
	var active, maximum atomic.Int32
	worker := &Worker{sendFn: func(context.Context, *storage.PushSubscription, []byte) error {
		current := active.Add(1)
		for old := maximum.Load(); current > old; old = maximum.Load() {
			if maximum.CompareAndSwap(old, current) {
				break
			}
		}
		time.Sleep(time.Millisecond)
		active.Add(-1)
		return nil
	}}
	subs := make([]*storage.PushSubscription, count)
	for i := range subs {
		subs[i] = &storage.PushSubscription{Endpoint: "endpoint"}
	}
	if err := worker.sendToSubscriptions(context.Background(), subs, &Payload{Title: "test"}); err != nil {
		t.Fatal(err)
	}
	if got := maximum.Load(); got > 8 {
		t.Fatalf("maximum concurrent sends = %d, want at most 8", got)
	}
	if got := maximum.Load(); got < 2 {
		t.Fatalf("maximum concurrent sends = %d, want parallel sends", got)
	}
}

func TestSendToSubscriptionsHonorsCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	started := make(chan struct{}, 1)
	worker := &Worker{sendFn: func(ctx context.Context, _ *storage.PushSubscription, _ []byte) error {
		select {
		case started <- struct{}{}:
		default:
		}
		<-ctx.Done()
		return ctx.Err()
	}}
	subs := make([]*storage.PushSubscription, 100)
	for i := range subs {
		subs[i] = &storage.PushSubscription{Endpoint: "endpoint"}
	}
	done := make(chan error, 1)
	go func() { done <- worker.sendToSubscriptions(ctx, subs, &Payload{Title: "test"}) }()
	<-started
	cancel()
	select {
	case err := <-done:
		if err != context.Canceled {
			t.Fatalf("sendToSubscriptions error = %v, want context.Canceled", err)
		}
	case <-time.After(time.Second):
		t.Fatal("sendToSubscriptions did not stop after cancellation")
	}
}

func TestSendToSubscriptionsNoLongerSendsAfterContextCanceled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var calls atomic.Int32
	worker := &Worker{sendFn: func(context.Context, *storage.PushSubscription, []byte) error {
		calls.Add(1)
		return nil
	}}
	err := worker.sendToSubscriptions(ctx, []*storage.PushSubscription{{Endpoint: "endpoint"}}, &Payload{Title: "test"})
	if err != context.Canceled {
		t.Fatalf("sendToSubscriptions error = %v, want context.Canceled", err)
	}
	if calls.Load() != 0 {
		t.Fatalf("send calls = %d, want 0", calls.Load())
	}
}
