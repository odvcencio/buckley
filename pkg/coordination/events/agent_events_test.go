package events

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestAgentRegisteredEvent(t *testing.T) {
	event := NewAgentRegisteredEvent("agent-1", []string{"read_files"}, "localhost:50051")

	assert.Equal(t, "agent.registered", event.Type)
	assert.Equal(t, "agent-1", event.Data["agent_id"])
	assert.Equal(t, []string{"read_files"}, event.Data["capabilities"])
	assert.Equal(t, "localhost:50051", event.Data["endpoint"])
	assert.NotZero(t, event.Timestamp)
}

func TestAgentUnregisteredEvent(t *testing.T) {
	event := NewAgentUnregisteredEvent("agent-1", "shutdown")

	assert.Equal(t, "agent.unregistered", event.Type)
	assert.Equal(t, "agent-1", event.Data["agent_id"])
	assert.Equal(t, "shutdown", event.Data["reason"])
	assert.NotZero(t, event.Timestamp)
}
