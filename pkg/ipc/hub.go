package ipc

import (
	"context"
	"encoding/json"
	"log"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/oklog/ulid/v2"
	"nhooyr.io/websocket"
)

// Event represents a message sent to WebSocket clients.
type Event struct {
	EventID   string    `json:"eventId"`
	Type      string    `json:"type"`
	SessionID string    `json:"sessionId,omitempty"`
	Payload   any       `json:"payload,omitempty"`
	Timestamp time.Time `json:"timestamp"`
	Transient bool      `json:"-"`
}

// EventForwarder receives events from the hub.
type EventForwarder interface {
	BroadcastEvent(event Event)
}

type eventInterest interface {
	wantsEvent(event Event) bool
}

// Hub fan-outs events to connected WebSocket clients and gRPC subscribers.
type Hub struct {
	mu         sync.RWMutex
	clients    map[*client]struct{}
	forwarders []EventForwarder
	recorder   func(Event) error
}

// SetRecorder installs durable event recording before fan-out.
func (h *Hub) SetRecorder(recorder func(Event) error) {
	if h == nil {
		return
	}
	h.mu.Lock()
	h.recorder = recorder
	h.mu.Unlock()
}

// NewHub creates a Hub.
func NewHub() *Hub {
	return &Hub{
		clients:    make(map[*client]struct{}),
		forwarders: nil,
	}
}

// AddForwarder registers an EventForwarder to receive all events.
func (h *Hub) AddForwarder(f EventForwarder) {
	h.mu.Lock()
	h.forwarders = append(h.forwarders, f)
	h.mu.Unlock()
}

// RemoveForwarder unregisters a previously added EventForwarder.
func (h *Hub) RemoveForwarder(f EventForwarder) {
	if h == nil || f == nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	for i, existing := range h.forwarders {
		if existing == f {
			h.forwarders = append(h.forwarders[:i], h.forwarders[i+1:]...)
			return
		}
	}
}

func (h *Hub) hasEventInterest(event Event) bool {
	if h == nil {
		return false
	}
	h.mu.RLock()
	defer h.mu.RUnlock()
	for client := range h.clients {
		if client.closed.Load() {
			continue
		}
		if client.filter == nil || client.filter(event) {
			return true
		}
	}
	for _, forwarder := range h.forwarders {
		interest, ok := forwarder.(eventInterest)
		if !ok || interest.wantsEvent(event) {
			return true
		}
	}
	return false
}

// Broadcast sends an event to all clients, dropping slow consumers.
func (h *Hub) Broadcast(event Event) {
	if event.Timestamp.IsZero() {
		event.Timestamp = time.Now()
	}
	if strings.TrimSpace(event.EventID) == "" {
		event.EventID = strings.ToLower(ulid.Make().String())
	}
	h.mu.RLock()
	recorder := h.recorder
	h.mu.RUnlock()
	if recorder != nil && !event.Transient {
		if err := recorder(event); err != nil {
			log.Printf("ipc: recording event %s: %v", event.Type, err)
		}
	}

	// Snapshot subscribers under the read lock, then fan out without
	// holding it: evicting a slow consumer needs the write lock, and
	// spawning a goroutine per failed enqueue would pile up unboundedly
	// under a broadcast flood (each one blocked on that write lock).
	h.mu.RLock()
	var clients []*client
	if len(h.clients) > 0 {
		clients = make([]*client, 0, len(h.clients))
		for c := range h.clients {
			clients = append(clients, c)
		}
	}
	var forwarders []EventForwarder
	if len(h.forwarders) > 0 {
		forwarders = append([]EventForwarder(nil), h.forwarders...)
	}
	h.mu.RUnlock()

	// Forward to WebSocket clients, evicting slow/full consumers
	// synchronously before returning.
	var slow []*client
	for _, c := range clients {
		if !c.enqueue(event) {
			slow = append(slow, c)
		}
	}
	for _, c := range slow {
		h.removeClient(c)
	}

	// Forward to gRPC/other subscribers
	for _, f := range forwarders {
		f.BroadcastEvent(event)
	}
}

// register adds a new client to the hub.
func (h *Hub) register(conn wsConn, filter func(Event) bool) *client {
	c := &client{
		conn:   conn,
		send:   make(chan Event, 64),
		filter: filter,
	}
	h.mu.Lock()
	h.clients[c] = struct{}{}
	h.mu.Unlock()
	return c
}

// removeClient disconnects and removes a client.
func (h *Hub) removeClient(c *client) {
	c.closed.Store(true)
	h.mu.Lock()
	if _, ok := h.clients[c]; ok {
		delete(h.clients, c)
		// Close send under sendMu so a concurrent enqueue cannot send
		// on the closed channel: enqueue holds the read side while it
		// sends, and checks closed under that same lock.
		c.sendMu.Lock()
		close(c.send)
		c.sendMu.Unlock()
	}
	h.mu.Unlock()
}

type wsConn interface {
	Write(ctx context.Context, msgType websocket.MessageType, data []byte) error
	Close(status websocket.StatusCode, reason string) error
	Read(ctx context.Context) (websocket.MessageType, []byte, error)
}

type client struct {
	conn   wsConn
	send   chan Event
	filter func(Event) bool
	// sendMu guards send against closure: enqueue holds RLock while
	// sending, removeClient holds Lock while closing the channel.
	sendMu  sync.RWMutex
	dropped atomic.Int64
	closed  atomic.Bool
}

func (c *client) enqueue(event Event) bool {
	c.sendMu.RLock()
	defer c.sendMu.RUnlock()
	if c.closed.Load() {
		return false
	}
	if c.filter != nil && !c.filter(event) {
		return true
	}
	select {
	case c.send <- event:
		return true
	default:
		n := c.dropped.Add(1)
		if n%100 == 1 {
			log.Printf("ipc: dropping event %s for slow websocket client (total dropped: %d)", event.Type, n)
		}
		return false
	}
}

func (c *client) writeLoop(ctx context.Context) error {
	for {
		select {
		case event, ok := <-c.send:
			if !ok {
				return nil
			}
			data, err := json.Marshal(event)
			if err != nil {
				continue
			}
			writeCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
			err = c.conn.Write(writeCtx, websocket.MessageText, data)
			cancel()
			if err != nil {
				return err
			}
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

func (c *client) close(status websocket.StatusCode, reason string) {
	_ = c.conn.Close(status, reason)
}
