package events

import "time"

const (
	EventTypeAgentRegistered       = "agent.registered"
	EventTypeAgentUnregistered     = "agent.unregistered"
	EventTypeTaskCreated           = "task.created"
	EventTypeTaskProgress          = "task.progress"
	EventTypeTaskCompleted         = "task.completed"
	EventTypeContextHandleCreated  = "context.handle_created"
	EventTypeSessionContextUpdated = "session.context_updated"
	EventTypeCapabilityGranted     = "capability.granted"
)

// NewAgentRegisteredEvent creates an agent registered event
func NewAgentRegisteredEvent(agentID string, capabilities []string, endpoint string) Event {
	return Event{
		Type: EventTypeAgentRegistered,
		Data: map[string]interface{}{
			"agent_id":     agentID,
			"capabilities": capabilities,
			"endpoint":     endpoint,
		},
		Timestamp: time.Now(),
	}
}

// NewAgentUnregisteredEvent creates an agent unregistered event
func NewAgentUnregisteredEvent(agentID string, reason string) Event {
	return Event{
		Type: EventTypeAgentUnregistered,
		Data: map[string]interface{}{
			"agent_id": agentID,
			"reason":   reason,
		},
		Timestamp: time.Now(),
	}
}
