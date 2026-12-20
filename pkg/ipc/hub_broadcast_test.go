package ipc

import (
	"testing"
	"time"
)

func TestHubBroadcast_EmptyAndSlowClientEviction(t *testing.T) {
	h := NewHub()
	ev := Event{
		Type:      "test.event",
		EventID:   "evt-1",
		Timestamp: time.Now(),
		Transient: true,
	}

	// Empty hub broadcast should not panic or register anything.
	h.Broadcast(ev)

	// Full client buffer triggers synchronous eviction.
	c := h.register(nil, nil)
	for i := 0; i < cap(c.send); i++ {
		c.send <- ev
	}
	h.Broadcast(ev)

	h.mu.RLock()
	remaining := len(h.clients)
	h.mu.RUnlock()
	if remaining != 0 {
		t.Fatalf("expected slow client to be evicted, remaining=%d", remaining)
	}
}
