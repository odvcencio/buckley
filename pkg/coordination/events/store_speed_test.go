package events

import (
	"context"
	"sync"
	"testing"
)

func TestInMemoryStoreAppendConcurrentSubscribers(t *testing.T) {
	store := NewInMemoryStore()
	ctx := context.Background()
	const appends = 32
	var wg sync.WaitGroup
	var callbacks sync.WaitGroup
	callbacks.Add(appends)
	_, err := store.Subscribe(ctx, "stream", func(_ context.Context, event Event) error {
		defer callbacks.Done()
		// Reentrant reads must not deadlock and observe the committed event.
		read, err := store.Read(ctx, "stream", event.Version-1)
		if err != nil || len(read) == 0 {
			t.Errorf("Read during callback: got %d events, err %v", len(read), err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	for i := 0; i < appends; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			input := []Event{{Type: "test"}}
			if err := store.Append(ctx, "stream", input); err != nil {
				t.Errorf("Append: %v", err)
			}
			input[0].Type = "mutated"
		}()
	}
	wg.Wait()
	callbacks.Wait()

	got, err := store.Read(ctx, "stream", 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != appends {
		t.Fatalf("got %d stored events, want %d", len(got), appends)
	}
	for i, event := range got {
		if event.Type != "test" || event.Version != int64(i+1) || event.StreamID != "stream" {
			t.Errorf("event %d = %+v; input mutation or append metadata mismatch", i, event)
		}
	}
}

func BenchmarkInMemoryStoreAppend(b *testing.B) {
	store := NewInMemoryStore()
	ctx := context.Background()
	event := []Event{{Type: "benchmark"}}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if err := store.Append(ctx, "stream", event); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkInMemoryStoreAppendWithSubscriber(b *testing.B) {
	store := NewInMemoryStore()
	ctx := context.Background()
	_, _ = store.Subscribe(ctx, "stream", func(context.Context, Event) error { return nil })
	event := []Event{{Type: "benchmark"}}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if err := store.Append(ctx, "stream", event); err != nil {
			b.Fatal(err)
		}
	}
}
