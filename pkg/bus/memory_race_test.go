package bus

import (
	"context"
	"sync"
	"testing"
)

func TestMemoryBus_ConcurrentSubscribeAndClose(t *testing.T) {
	for iter := 0; iter < 50; iter++ {
		b := NewMemoryBus()
		var wg sync.WaitGroup
		for i := 0; i < 8; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				sub, err := b.Subscribe(context.Background(), "test.subj", func(*Message) []byte { return nil })
				if err == nil && sub != nil {
					_ = sub.Unsubscribe()
				}
			}()
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = b.Close()
		}()
		wg.Wait()
	}
}
