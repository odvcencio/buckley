package builtin

import (
	"time"

	"m31labs.dev/buckley/pkg/agentcoord"
	"m31labs.dev/buckley/pkg/overlay"
)

type swarmAttemptRecord struct {
	Attempt    int                     `json:"attempt"`
	RunID      string                  `json:"run_id,omitempty"`
	Model      string                  `json:"model"`
	State      string                  `json:"state,omitempty"`
	Error      string                  `json:"error,omitempty"`
	DurationMS int64                   `json:"duration_ms,omitempty"`
	Usage      *agentcoord.WorkerUsage `json:"usage,omitempty"`
}

// WorkerCostSummary is the per-worker USD cost aggregation across all attempts.
type WorkerCostSummary struct {
	Index            int      `json:"index"`
	ID               string   `json:"id,omitempty"`
	Model            string   `json:"model"`
	Attempts         int      `json:"attempts"`
	CostUSD          float64  `json:"cost_usd"`
	EstimatedCostUSD float64  `json:"estimated_cost_usd"`
	ProviderCostUSD  *float64 `json:"provider_cost_usd,omitempty"`
	CostKnown        bool     `json:"cost_known"`
	CostSource       string   `json:"cost_source"`
	BilledTo         string   `json:"billed_to,omitempty"`
}

// SwarmCostSummary aggregates USD costs across all workers in a swarm.
type SwarmCostSummary struct {
	TotalCostUSD          float64             `json:"total_cost_usd"`
	TotalEstimatedCostUSD float64             `json:"total_estimated_cost_usd"`
	TotalProviderCostUSD  *float64            `json:"total_provider_cost_usd,omitempty"`
	CostKnown             bool                `json:"cost_known"`
	CostSource            string              `json:"cost_source"`
	BilledTo              string              `json:"billed_to,omitempty"`
	Workers               []WorkerCostSummary `json:"workers"`
}

type swarmCommitSummary struct {
	WorkerIndex int      `json:"worker_index"`
	WorkerID    string   `json:"worker_id,omitempty"`
	RunID       string   `json:"run_id,omitempty"`
	Model       string   `json:"model,omitempty"`
	CommitSHA   string   `json:"commit_sha,omitempty"`
	Paths       []string `json:"paths,omitempty"`
	Error       string   `json:"error,omitempty"`
}

type swarmResumeSnapshot struct {
	Version          int                  `json:"version"`
	SwarmID          string               `json:"swarm_id"`
	WorkDir          string               `json:"work_dir"`
	Params           map[string]any       `json:"params"`
	CompletedRecords []swarmRecord        `json:"completed_records,omitempty"`
	RemainingIndices []int                `json:"remaining_indices,omitempty"`
	StagedChanges    []overlay.FileChange `json:"staged_changes,omitempty"`
	SavedAt          time.Time            `json:"saved_at"`
}

type swarmControlEvent struct {
	Timestamp string         `json:"timestamp"`
	SwarmID   string         `json:"swarm_id"`
	Type      string         `json:"type"`
	WorkerID  string         `json:"worker_id,omitempty"`
	Index     int            `json:"index,omitempty"`
	RunID     string         `json:"run_id,omitempty"`
	Message   string         `json:"message,omitempty"`
	Data      map[string]any `json:"data,omitempty"`
}

// SwarmFaultDigest records a compact fault trap emitted by a worker.
type SwarmFaultDigest struct {
	WorkerID           string    `json:"worker_id"`
	Kind               string    `json:"kind,omitempty"`
	Reason             string    `json:"reason"`
	RequestedResources []string  `json:"requested_resources,omitempty"`
	PausedDependents   []string  `json:"paused_dependents,omitempty"`
	Timestamp          time.Time `json:"timestamp"`
}

// SwarmStateSnapshot is the live state persisted to state.json and served over
// GET /v1/status by the swarm control server.
type SwarmStateSnapshot struct {
	SwarmID        string                  `json:"swarm_id"`
	WorkDir        string                  `json:"work_dir"`
	ControlDir     string                  `json:"control_dir,omitempty"`
	ExecutionMode  string                  `json:"execution_mode,omitempty"`
	ScratchBackend string                  `json:"scratch_backend,omitempty"`
	SocketPath     string                  `json:"socket_path,omitempty"`
	State          string                  `json:"state"`
	Paused         bool                    `json:"paused"`
	PauseReason    string                  `json:"pause_reason,omitempty"`
	StartedAt      time.Time               `json:"started_at"`
	UpdatedAt      time.Time               `json:"updated_at"`
	FinishedAt     *time.Time              `json:"finished_at,omitempty"`
	PID            int                     `json:"pid"`
	Error          string                  `json:"error,omitempty"`
	Workers        []swarmRecord           `json:"workers"`
	Usage          agentcoord.WorkerUsage  `json:"usage"`
	Cost           *SwarmCostSummary       `json:"cost,omitempty"`
	Overlay        *overlay.OverlayReceipt `json:"overlay,omitempty"`
	Commits        []swarmCommitSummary    `json:"commits,omitempty"`
	Faults         []SwarmFaultDigest      `json:"faults,omitempty"`

	ElasticScaling         bool `json:"elastic_scaling"`
	MinConcurrency         int  `json:"min_concurrency"`
	MaxConcurrency         int  `json:"max_concurrency"`
	ActiveConcurrencyLimit int  `json:"active_concurrency_limit"`
	ScaleUpCount           int  `json:"scale_up_count"`
	ScaleDownCount         int  `json:"scale_down_count"`
}

// SwarmSummary describes a discovered live or recent swarm under the user cache.
type SwarmSummary struct {
	SwarmID    string    `json:"swarm_id"`
	WorkDir    string    `json:"work_dir"`
	ControlDir string    `json:"control_dir"`
	SocketPath string    `json:"socket_path,omitempty"`
	State      string    `json:"state"`
	Paused     bool      `json:"paused,omitempty"`
	PID        int       `json:"pid,omitempty"`
	Workers    int       `json:"workers"`
	StartedAt  time.Time `json:"started_at"`
	UpdatedAt  time.Time `json:"updated_at"`
}
