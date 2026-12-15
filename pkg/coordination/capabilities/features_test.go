package capabilities

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestFeatureConstants(t *testing.T) {
	// Feature flags should be well-defined strings
	assert.Equal(t, Feature("streaming_tasks"), FeatureStreamingTasks)
	assert.Equal(t, Feature("tool_approval"), FeatureToolApproval)
	assert.Equal(t, Feature("context_sharing"), FeatureContextSharing)
	assert.Equal(t, Feature("p2p_mesh"), FeatureP2PMesh)
	assert.Equal(t, Feature("event_sourcing"), FeatureEventSourcing)
	assert.Equal(t, Feature("pubsub_broadcast"), FeaturePubSubBroadcast)
	assert.Equal(t, Feature("distributed_tracing"), FeatureDistributedTracing)
}

func TestCapabilityConstants(t *testing.T) {
	assert.Equal(t, Capability("read_files"), CapReadFiles)
	assert.Equal(t, Capability("write_files"), CapWriteFiles)
	assert.Equal(t, Capability("execute_tools"), CapExecuteTools)
	assert.Equal(t, Capability("execute_shell"), CapExecuteShell)
	assert.Equal(t, Capability("spawn_agents"), CapSpawnAgents)
	assert.Equal(t, Capability("p2p_mesh"), CapP2PMesh)
	assert.Equal(t, Capability("context_sharing"), CapContextSharing)
	assert.Equal(t, Capability("streaming_tasks"), CapStreamingTasks)
}
