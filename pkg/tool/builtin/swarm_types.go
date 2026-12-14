package builtin

import (
	"time"

	"m31labs.dev/buckley/pkg/agentcoord"
	"m31labs.dev/buckley/pkg/overlay"
)

type swarmAttemptRecord struct {
	Attempt    int    `json:"attempt"`
	RunID      string `json:"run_id,omitempty"`
	Model      string `json:"model"`
	State      string `json:"state,omitempty"`
	Error      string `json:"error,omitempty"`
	DurationMS int64  `json:"duration_ms,omitempty"`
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
	Overlay        *overlay.OverlayReceipt `json:"overlay,omitempty"`
	Commits        []swarmCommitSummary    `json:"commits,omitempty"`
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
