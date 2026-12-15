package capabilities

// Feature flags - server capabilities that clients can query
type Feature string

const (
	FeatureStreamingTasks     Feature = "streaming_tasks"
	FeatureToolApproval       Feature = "tool_approval"
	FeatureContextSharing     Feature = "context_sharing"
	FeatureP2PMesh            Feature = "p2p_mesh"
	FeatureEventSourcing      Feature = "event_sourcing"
	FeaturePubSubBroadcast    Feature = "pubsub_broadcast"
	FeatureDistributedTracing Feature = "distributed_tracing"
)

// Capability types - permissions granted to agents
type Capability string

const (
	CapReadFiles      Capability = "read_files"
	CapWriteFiles     Capability = "write_files"
	CapExecuteTools   Capability = "execute_tools"
	CapExecuteShell   Capability = "execute_shell"
	CapSpawnAgents    Capability = "spawn_agents"
	CapP2PMesh        Capability = "p2p_mesh"
	CapContextSharing Capability = "context_sharing"
	CapStreamingTasks Capability = "streaming_tasks"
)
