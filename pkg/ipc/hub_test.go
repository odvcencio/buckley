package ipc

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"nhooyr.io/websocket"
)

type fakeConn struct {
	writeCount *atomic.Int32
	closeCount *atomic.Int32
}

func (f *fakeConn) Write(ctx context.Context, _ websocket.MessageType, _ []byte) error {
	f.writeCount.Add(1)
	return ctx.Err()
}

func (f *fakeConn) Close(_ websocket.StatusCode, _ string) error {
	f.closeCount.Add(1)
	return nil
}

func (f *fakeConn) Read(ctx context.Context) (websocket.MessageType, []byte, error) {
	<-ctx.Done()
	return websocket.MessageText, nil, ctx.Err()
}

func TestHubBroadcastFiltersAndDropsSlowClients(t *testing.T) {
	hub := NewHub()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Fast client accepting all
	fast := &fakeConn{writeCount: &atomic.Int32{}, closeCount: &atomic.Int32{}}
	c1 := hub.register(fast, nil)

	// Filtered client only mission events
	filtered := &fakeConn{writeCount: &atomic.Int32{}, closeCount: &atomic.Int32{}}
	c2 := hub.register(filtered, func(ev Event) bool { return ev.Type == "mission.test" })

	// Slow client with tiny buffer should be dropped
	slow := &client{
		conn:   &fakeConn{writeCount: &atomic.Int32{}, closeCount: &atomic.Int32{}},
		send:   make(chan Event, 1),
		filter: nil,
	}
	hub.mu.Lock()
	hub.clients[slow] = struct{}{}
	hub.mu.Unlock()

	go func() {
		_ = c1.writeLoop(ctx)
	}()
	go func() {
		_ = c2.writeLoop(ctx)
	}()

	hub.Broadcast(Event{Type: "mission.test", Timestamp: time.Now()})
	hub.Broadcast(Event{Type: "other", Timestamp: time.Now()})

	time.Sleep(50 * time.Millisecond)

	if got := fast.writeCount.Load(); got == 0 {
		t.Fatalf("expected fast client to receive events")
	}
	if got := filtered.writeCount.Load(); got == 0 {
		t.Fatalf("expected filtered client to receive mission events")
	}
	// Slow client buffer should have overflowed and removed client
	hub.mu.RLock()
	_, stillPresent := hub.clients[slow]
	hub.mu.RUnlock()
	if stillPresent {
		t.Fatalf("expected slow client to be removed")
	}
}

func TestHubBroadcastAssignsIDBeforeRecording(t *testing.T) {
	hub := NewHub()
	var recorded Event
	hub.SetRecorder(func(event Event) error {
		recorded = event
		return nil
	})
	hub.Broadcast(Event{Type: "command.started"})
	if recorded.EventID == "" {
		t.Fatal("recorded event ID is empty")
	}
	if recorded.Timestamp.IsZero() {
		t.Fatal("recorded timestamp is zero")
	}
}

// TestHubBroadcastEvictsSlowConsumerSynchronously asserts a client whose
// buffer is full is removed before Broadcast returns -- no goroutine and
// no settling delay -- and that later broadcasts neither panic nor
// resurrect it.
func TestHubBroadcastEvictsSlowConsumerSynchronously(t *testing.T) {
	hub := NewHub()
	slow := &client{
		conn:   &fakeConn{writeCount: &atomic.Int32{}, closeCount: &atomic.Int32{}},
		send:   make(chan Event, 1),
		filter: nil,
	}
	hub.mu.Lock()
	hub.clients[slow] = struct{}{}
	hub.mu.Unlock()

	hub.Broadcast(Event{Type: "first", Timestamp: time.Now()})  // fills the buffer
	hub.Broadcast(Event{Type: "second", Timestamp: time.Now()}) // overflows: must evict now

	hub.mu.RLock()
	_, stillPresent := hub.clients[slow]
	hub.mu.RUnlock()
	if stillPresent {
		t.Fatal("slow client still registered immediately after the overflowing Broadcast returned")
	}
	if !slow.closed.Load() {
		t.Fatal("evicted client was not marked closed")
	}

	// Further broadcasts skip the evicted client and must not panic
	// (e.g. by sending on its closed channel).
	hub.Broadcast(Event{Type: "third", Timestamp: time.Now()})
}

// TestHubBroadcastConcurrentSlowConsumerEviction hammers Broadcast from
// many goroutines against one full slow consumer: exactly the eviction
// path races with concurrent enqueues, and -race plus the closed-channel
// guard must keep it panic-free.
func TestHubBroadcastConcurrentSlowConsumerEviction(t *testing.T) {
	hub := NewHub()
	slow := &client{
		conn:   &fakeConn{writeCount: &atomic.Int32{}, closeCount: &atomic.Int32{}},
		send:   make(chan Event, 1),
		filter: nil,
	}
	hub.mu.Lock()
	hub.clients[slow] = struct{}{}
	hub.mu.Unlock()

	const goroutines = 32
	var wg sync.WaitGroup
	for i := 0; i < goroutines; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 20; j++ {
				hub.Broadcast(Event{Type: "flood", Timestamp: time.Now()})
			}
		}()
	}
	wg.Wait()

	hub.mu.RLock()
	_, stillPresent := hub.clients[slow]
	hub.mu.RUnlock()
	if stillPresent {
		t.Fatal("slow client was not evicted under concurrent broadcasts")
	}
}

type selectiveEventForwarder struct {
	typeName string
}

func (*selectiveEventForwarder) BroadcastEvent(Event) {}

func (f *selectiveEventForwarder) wantsEvent(event Event) bool {
	return event.Type == f.typeName
}

func TestHubHasEventInterest_RespectsClientAndForwarderFilters(t *testing.T) {
	hub := NewHub()
	event := Event{Type: "view.patch", SessionID: "session-1"}
	if hub.hasEventInterest(event) {
		t.Fatal("empty hub reported event interest")
	}

	missionClient := hub.register(&fakeConn{writeCount: &atomic.Int32{}, closeCount: &atomic.Int32{}}, func(event Event) bool {
		return event.Type == "mission.update"
	})
	if hub.hasEventInterest(event) {
		t.Fatal("filtered client reported interest in view.patch")
	}
	hub.removeClient(missionClient)

	forwarder := &selectiveEventForwarder{typeName: "telemetry.tool"}
	hub.AddForwarder(forwarder)
	if hub.hasEventInterest(event) {
		t.Fatal("selective forwarder reported interest in view.patch")
	}
	forwarder.typeName = event.Type
	if !hub.hasEventInterest(event) {
		t.Fatal("matching forwarder did not report event interest")
	}
}
