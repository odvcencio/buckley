package telemetry

import (
	"sync"
	"sync/atomic"
	"time"
)

// EventType identifies the kind of telemetry event.
type EventType string

const (
	EventPlanCreated                EventType = "plan.created"
	EventPlanUpdated                EventType = "plan.updated"
	EventTaskStarted                EventType = "task.started"
	EventTaskCompleted              EventType = "task.completed"
	EventTaskFailed                 EventType = "task.failed"
	EventResearchStarted            EventType = "research.started"
	EventResearchCompleted          EventType = "research.completed"
	EventResearchFailed             EventType = "research.failed"
	EventBuilderStarted             EventType = "builder.started"
	EventBuilderCompleted           EventType = "builder.completed"
	EventBuilderFailed              EventType = "builder.failed"
	EventCostUpdated                EventType = "cost.updated"
	EventTokenUsageUpdated          EventType = "tokens.updated"
	EventShellCommandStarted        EventType = "shell.started"
	EventShellCommandCompleted      EventType = "shell.completed"
	EventShellCommandFailed         EventType = "shell.failed"
	EventToolStarted                EventType = "tool.started"
	EventToolCompleted              EventType = "tool.completed"
	EventToolFailed                 EventType = "tool.failed"
	EventModelStreamStarted         EventType = "model.stream_start"
	EventModelStreamEnded           EventType = "model.stream_end"
	EventIndexStarted               EventType = "index.started"
	EventIndexCompleted             EventType = "index.completed"
	EventIndexFailed                EventType = "index.failed"
	EventEditorInline               EventType = "editor.inline"
	EventEditorPropose              EventType = "editor.propose"
	EventEditorApply                EventType = "editor.apply"
	EventUICommand                  EventType = "ui.command"
	EventExperimentStarted          EventType = "experiment.started"
	EventExperimentCompleted        EventType = "experiment.completed"
	EventExperimentFailed           EventType = "experiment.failed"
	EventExperimentVariantStarted   EventType = "experiment.variant.started"
	EventExperimentVariantCompleted EventType = "experiment.variant.completed"
	EventExperimentVariantFailed    EventType = "experiment.variant.failed"
	EventRLMIteration               EventType = "rlm.iteration"
	EventCircuitFailure             EventType = "circuit.failure"
	EventCircuitStateChange         EventType = "circuit.state_change"
	EventSubagentSpawned            EventType = "subagent.spawned"
	EventSubagentState              EventType = "subagent.state"
	EventSubagentCompleted          EventType = "subagent.completed"
	EventSubagentFailed             EventType = "subagent.failed"
	EventSubagentCancelled          EventType = "subagent.cancelled"

	// RLM transparency events.
	EventRLMEscalation    EventType = "rlm.escalation"
	EventRLMToolCall      EventType = "rlm.tool_call"
	EventRLMReasoning     EventType = "rlm.reasoning"
	EventRLMBudgetWarning EventType = "rlm.budget_warning"

	// Browser runtime events.
	EventBrowserSessionCreated EventType = "browser.session_created"
	EventBrowserSessionClosed  EventType = "browser.session_closed"
	EventBrowserNavigate       EventType = "browser.navigate"
	EventBrowserObserve        EventType = "browser.observe"
	EventBrowserAction         EventType = "browser.action"
	EventBrowserActionFailed   EventType = "browser.action_failed"
	EventBrowserFrameDelivered EventType = "browser.frame_delivered"
	EventBrowserStreamEvent    EventType = "browser.stream_event"

	// Machine state events.
	EventMachineSpawned   EventType = "machine.spawned"
	EventMachineState     EventType = "machine.state"
	EventMachineCompleted EventType = "machine.completed"
	EventMachineFailed    EventType = "machine.failed"
	EventMachineSteering  EventType = "machine.steering"

	// Machine lock events.
	EventMachineLockAcquired EventType = "machine.lock.acquired"
	EventMachineLockWaiting  EventType = "machine.lock.waiting"
	EventMachineLockReleased EventType = "machine.lock.released"
	EventMachineLockStale    EventType = "machine.lock.stale"

	// Machine tool events.
	EventMachineToolStart    EventType = "machine.tool.start"
	EventMachineToolComplete EventType = "machine.tool.complete"

	// Machine review events.
	EventMachineReview    EventType = "machine.review"
	EventMachineIteration EventType = "machine.iteration"

	// Agent-loop lifecycle events are the live, metadata-only projection of
	// pkg/agentloop.Controller transitions. Durable bodies remain in the
	// runledger/evidence stores; these events are for TUI, GoSX, and ACP views.
	EventAgentTurnStarted    EventType = "agent.turn.started"
	EventAgentAttemptStarted EventType = "agent.turn.attempt.started"
	EventAgentAttemptEnded   EventType = "agent.turn.attempt.ended"
	EventAgentStepStarted    EventType = "agent.step.started"
	EventAgentModelRequest   EventType = "agent.model.request"
	EventAgentModelResponse  EventType = "agent.model.response"
	EventAgentModelError     EventType = "agent.model.error"
	EventAgentToolCall       EventType = "agent.tool.call"
	EventAgentToolStarted    EventType = "agent.tool.started"
	EventAgentToolResult     EventType = "agent.tool.result"
	EventAgentToolError      EventType = "agent.tool.error"
	EventAgentTurnStopping   EventType = "agent.turn.stopping"
	EventAgentTurnEnded      EventType = "agent.turn.ended"
	EventDebug               EventType = "debug"
)

// Event describes workflow telemetry that UIs and IPC clients can consume.
type Event struct {
	Type      EventType      `json:"type"`
	Timestamp time.Time      `json:"timestamp"`
	SessionID string         `json:"sessionId,omitempty"`
	PlanID    string         `json:"planId,omitempty"`
	TaskID    string         `json:"taskId,omitempty"`
	Data      map[string]any `json:"data,omitempty"`
}

// Hub fan-outs telemetry events to any number of subscribers.
type Hub struct {
	mu            sync.RWMutex
	subscribers   map[chan Event]struct{}
	closed        bool
	droppedEvents atomic.Uint64
	nextHookID    uint64
	eventHooks    map[uint64]func(Event)
	eventSnapshot []func(Event)
	dropHooks     map[uint64]func(Event)
	dropSnapshot  []func(Event)
	attachedKeys  map[any]struct{}
}

// NewHub constructs a telemetry hub.
func NewHub() *Hub {
	return &Hub{subscribers: make(map[chan Event]struct{})}
}

// DroppedEvents returns the total number of subscriber deliveries dropped
// because a subscriber channel buffer was full.
func (h *Hub) DroppedEvents() uint64 {
	if h == nil {
		return 0
	}
	return h.droppedEvents.Load()
}

// AddEventHook registers a synchronous observer invoked on every published
// event (even when no channel subscribers are attached). The returned function
// unregisters the hook.
func (h *Hub) AddEventHook(fn func(Event)) func() {
	if h == nil || fn == nil {
		return func() {}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return func() {}
	}
	if h.eventHooks == nil {
		h.eventHooks = make(map[uint64]func(Event))
	}
	h.nextHookID++
	id := h.nextHookID
	h.eventHooks[id] = fn
	h.eventSnapshot = append([]func(Event){}, h.eventSnapshot...)
	h.eventSnapshot = append(h.eventSnapshot, fn)
	return func() {
		h.mu.Lock()
		delete(h.eventHooks, id)
		h.eventSnapshot = make([]func(Event), 0, len(h.eventHooks))
		for _, hook := range h.eventHooks {
			h.eventSnapshot = append(h.eventSnapshot, hook)
		}
		h.mu.Unlock()
	}
}

// AddDropHook registers a callback invoked whenever Publish drops an event on a
// full subscriber channel. The returned function unregisters the hook.
func (h *Hub) AddDropHook(fn func(Event)) func() {
	if h == nil || fn == nil {
		return func() {}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return func() {}
	}
	if h.dropHooks == nil {
		h.dropHooks = make(map[uint64]func(Event))
	}
	h.nextHookID++
	id := h.nextHookID
	h.dropHooks[id] = fn
	h.dropSnapshot = append([]func(Event){}, h.dropSnapshot...)
	h.dropSnapshot = append(h.dropSnapshot, fn)
	return func() {
		h.mu.Lock()
		delete(h.dropHooks, id)
		h.dropSnapshot = make([]func(Event), 0, len(h.dropHooks))
		for _, hook := range h.dropHooks {
			h.dropSnapshot = append(h.dropSnapshot, hook)
		}
		h.mu.Unlock()
	}
}

func (h *Hub) claimAttachment(key any) bool {
	if h == nil || key == nil {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return false
	}
	if h.attachedKeys == nil {
		h.attachedKeys = make(map[any]struct{})
	}
	if _, exists := h.attachedKeys[key]; exists {
		return false
	}
	h.attachedKeys[key] = struct{}{}
	return true
}

// Publish notifies all subscribers on a best-effort basis. It never blocks the
// workflow: an event is dropped when a subscriber buffer is full or Close wins
// a race with an in-flight publication.
func (h *Hub) Publish(event Event) {
	if h == nil {
		return
	}
	if event.Timestamp.IsZero() {
		event.Timestamp = time.Now()
	}

	h.mu.RLock()
	if h.closed {
		h.mu.RUnlock()
		return
	}
	eventHooks := h.eventSnapshot
	var dropCount int
	for ch := range h.subscribers {
		select {
		case ch <- event:
		default:
			// Drop if subscriber can't keep up; prevents blocking workflow.
			h.droppedEvents.Add(1)
			dropCount++
		}
	}
	dropHooks := h.dropSnapshot
	h.mu.RUnlock()

	for _, fn := range eventHooks {
		fn(event)
	}
	if dropCount > 0 {
		for _, fn := range dropHooks {
			for range dropCount {
				fn(event)
			}
		}
	}
}

// Subscribe returns a channel that will receive future events and a cleanup func.
func (h *Hub) Subscribe() (<-chan Event, func()) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		empty := make(chan Event)
		close(empty)
		return empty, func() {}
	}
	ch := make(chan Event, 64)
	h.subscribers[ch] = struct{}{}
	unsubscribe := func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		if _, ok := h.subscribers[ch]; ok {
			delete(h.subscribers, ch)
			close(ch)
		}
	}
	return ch, unsubscribe
}

// Close unsubscribes all listeners and prevents future publications. The hub
// does not drain or acknowledge delivery, so shutdown may drop racing events.
func (h *Hub) Close() {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return
	}
	h.closed = true
	for ch := range h.subscribers {
		close(ch)
		delete(h.subscribers, ch)
	}
	h.eventHooks = nil
	h.eventSnapshot = nil
	h.dropHooks = nil
	h.dropSnapshot = nil
	h.attachedKeys = nil
}
