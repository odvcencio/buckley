package builtin

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"m31labs.dev/buckley/pkg/agentcoord"
	"m31labs.dev/buckley/pkg/overlay"
)

// SwarmWorkerDetail is an exported projection of one swarm worker record.
type SwarmWorkerDetail struct {
	Index         int                    `json:"index"`
	ID            string                 `json:"id,omitempty"`
	RunID         string                 `json:"run_id,omitempty"`
	Model         string                 `json:"model"`
	Profile       string                 `json:"profile,omitempty"`
	Role          string                 `json:"role,omitempty"`
	ExecutionMode string                 `json:"execution_mode,omitempty"`
	State         string                 `json:"state,omitempty"`
	Attempts      int                    `json:"attempts,omitempty"`
	Answer        string                 `json:"answer,omitempty"`
	Error         string                 `json:"error,omitempty"`
	Promoted      bool                   `json:"promoted,omitempty"`
	DependsOn     []string               `json:"depends_on,omitempty"`
	EvidenceRefs  []string               `json:"evidence_refs,omitempty"`
	Usage         agentcoord.WorkerUsage `json:"usage"`
	CostUSD       float64                `json:"cost_usd"`
	CacheHitRate  float64                `json:"cache_hit_rate"`
}

// SwarmCommitDetail is an exported projection of one swarm worker commit summary.
type SwarmCommitDetail struct {
	WorkerIndex int      `json:"worker_index"`
	WorkerID    string   `json:"worker_id,omitempty"`
	RunID       string   `json:"run_id,omitempty"`
	Model       string   `json:"model,omitempty"`
	CommitSHA   string   `json:"commit_sha,omitempty"`
	Paths       []string `json:"paths,omitempty"`
	Error       string   `json:"error,omitempty"`
}

// SwarmEventDetail is an exported projection of one swarm control event.
type SwarmEventDetail struct {
	Timestamp string `json:"timestamp"`
	SwarmID   string `json:"swarm_id"`
	Type      string `json:"type"`
	WorkerID  string `json:"worker_id,omitempty"`
	Index     int    `json:"index,omitempty"`
	RunID     string `json:"run_id,omitempty"`
	Message   string `json:"message,omitempty"`
}

// SwarmDetailSnapshot is the full exported inspection view for a swarm directory.
type SwarmDetailSnapshot struct {
	SwarmID                string                  `json:"swarm_id"`
	WorkDir                string                  `json:"work_dir"`
	ControlDir             string                  `json:"control_dir,omitempty"`
	ExecutionMode          string                  `json:"execution_mode,omitempty"`
	ScratchBackend         string                  `json:"scratch_backend,omitempty"`
	SocketPath             string                  `json:"socket_path,omitempty"`
	State                  string                  `json:"state"`
	Paused                 bool                    `json:"paused"`
	PauseReason            string                  `json:"pause_reason,omitempty"`
	Stale                  bool                    `json:"stale"`
	StartedAt              time.Time               `json:"started_at"`
	UpdatedAt              time.Time               `json:"updated_at"`
	FinishedAt             *time.Time              `json:"finished_at,omitempty"`
	PID                    int                     `json:"pid"`
	Error                  string                  `json:"error,omitempty"`
	ElasticScaling         bool                    `json:"elastic_scaling"`
	MinConcurrency         int                     `json:"min_concurrency"`
	MaxConcurrency         int                     `json:"max_concurrency"`
	ActiveConcurrencyLimit int                     `json:"active_concurrency_limit"`
	ScaleUpCount           int                     `json:"scale_up_count"`
	ScaleDownCount         int                     `json:"scale_down_count"`
	Usage                  agentcoord.WorkerUsage  `json:"usage"`
	TotalCostUSD           float64                 `json:"total_cost_usd"`
	CacheHitRate           float64                 `json:"cache_hit_rate"`
	Overlay                *overlay.OverlayReceipt `json:"overlay,omitempty"`
	Workers                []SwarmWorkerDetail     `json:"workers"`
	Commits                []SwarmCommitDetail     `json:"commits,omitempty"`
	Faults                 []SwarmFaultDigest      `json:"faults,omitempty"`
	Events                 []SwarmEventDetail      `json:"events,omitempty"`
}

func computeCacheHitRate(u agentcoord.WorkerUsage) float64 {
	if u.CacheReadTokens <= 0 {
		return 0
	}
	if denom := u.CacheReadTokens + u.CacheWriteTokens; denom > 0 {
		return float64(u.CacheReadTokens) / float64(denom)
	}
	if u.InputTokens > 0 {
		r := float64(u.CacheReadTokens) / float64(u.InputTokens)
		if r > 1 {
			return 1
		}
		return r
	}
	return 0
}

func swarmStateIsStale(snap SwarmStateSnapshot) bool {
	if snap.State != "running" && snap.State != "starting" {
		return false
	}
	if snap.PID > 0 && !swarmInspectPIDAlive(snap.PID) {
		return true
	}
	return false
}

func swarmStateActiveRank(state string) int {
	switch strings.ToLower(strings.TrimSpace(state)) {
	case "running", "starting":
		return 0
	case "paused":
		return 1
	case "stale":
		return 2
	default:
		return 3
	}
}

func swarmDiscoveryRoots() []string {
	if override := strings.TrimSpace(os.Getenv("BUCKLEY_SWARM_CONTROL_DIR")); override != "" {
		if abs, err := filepath.Abs(override); err == nil {
			return []string{abs}
		}
		return []string{override}
	}
	cacheDir, err := os.UserCacheDir()
	if err != nil {
		cacheDir = os.TempDir()
	}
	return []string{filepath.Join(cacheDir, "buckley", "swarms")}
}

// ListAllSwarms discovers swarms across all repositories under the cache root
// (or BUCKLEY_SWARM_CONTROL_DIR), placing active swarms first and newest updates first.
func ListAllSwarms(limit int) ([]SwarmSummary, error) {
	if limit <= 0 {
		limit = 50
	}
	seen := make(map[string]struct{})
	var out []SwarmSummary
	addDir := func(dir string) {
		if _, ok := seen[dir]; ok {
			return
		}
		snap, err := ReadSwarmStateFile(filepath.Join(dir, "state.json"))
		if err != nil || strings.TrimSpace(snap.SwarmID) == "" {
			return
		}
		seen[dir] = struct{}{}
		state := snap.State
		if swarmStateIsStale(snap) {
			state = "stale"
		}
		out = append(out, SwarmSummary{
			SwarmID:    snap.SwarmID,
			WorkDir:    snap.WorkDir,
			ControlDir: dir,
			SocketPath: snap.SocketPath,
			State:      state,
			Paused:     snap.Paused,
			PID:        snap.PID,
			Workers:    len(snap.Workers),
			StartedAt:  snap.StartedAt,
			UpdatedAt:  snap.UpdatedAt,
		})
	}

	for _, root := range swarmDiscoveryRoots() {
		entries, err := os.ReadDir(root)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return nil, err
		}
		for _, e := range entries {
			if !e.IsDir() {
				continue
			}
			child := filepath.Join(root, e.Name())
			if _, statErr := os.Stat(filepath.Join(child, "state.json")); statErr == nil {
				addDir(child)
				continue
			}
			nested, rerr := os.ReadDir(child)
			if rerr != nil {
				continue
			}
			for _, ne := range nested {
				if !ne.IsDir() {
					continue
				}
				addDir(filepath.Join(child, ne.Name()))
			}
		}
	}

	slices.SortFunc(out, func(a, b SwarmSummary) int {
		ra, rb := swarmStateActiveRank(a.State), swarmStateActiveRank(b.State)
		if ra != rb {
			return ra - rb
		}
		if !a.UpdatedAt.Equal(b.UpdatedAt) {
			if a.UpdatedAt.After(b.UpdatedAt) {
				return -1
			}
			return 1
		}
		return strings.Compare(a.SwarmID, b.SwarmID)
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// InspectSwarm loads full telemetry, worker details, faults, commits, and the
// tail of control events for one swarm control directory.
func InspectSwarm(controlDir string) (SwarmDetailSnapshot, error) {
	snap, err := ReadSwarmStateFile(filepath.Join(controlDir, "state.json"))
	if err != nil {
		return SwarmDetailSnapshot{}, err
	}
	stale := swarmStateIsStale(snap)
	state := snap.State
	if stale {
		state = "stale"
	}

	totalCost := snap.Usage.CostUSD
	if snap.Cost != nil && snap.Cost.TotalCostUSD > totalCost {
		totalCost = snap.Cost.TotalCostUSD
	}

	workerCosts := make(map[int]float64, len(snap.Workers))
	if snap.Cost != nil {
		for _, wc := range snap.Cost.Workers {
			workerCosts[wc.Index] = wc.CostUSD
		}
	}

	workers := make([]SwarmWorkerDetail, 0, len(snap.Workers))
	var aggUsage agentcoord.WorkerUsage
	for _, w := range snap.Workers {
		var u agentcoord.WorkerUsage
		if w.Usage != nil {
			u = *w.Usage
		}
		costUSD := u.CostUSD
		if c, ok := workerCosts[w.Index]; ok && c > costUSD {
			costUSD = c
		}
		aggUsage.InputTokens += u.InputTokens
		aggUsage.OutputTokens += u.OutputTokens
		aggUsage.CacheReadTokens += u.CacheReadTokens
		aggUsage.CacheWriteTokens += u.CacheWriteTokens
		aggUsage.ModelRequests += u.ModelRequests
		aggUsage.ToolCalls += u.ToolCalls
		workers = append(workers, SwarmWorkerDetail{
			Index:         w.Index,
			ID:            w.ID,
			RunID:         w.RunID,
			Model:         w.Model,
			Profile:       w.Profile,
			Role:          w.Role,
			ExecutionMode: w.ExecutionMode,
			State:         w.State,
			Attempts:      w.Attempts,
			Answer:        w.Answer,
			Error:         w.Error,
			Promoted:      w.Promoted,
			DependsOn:     slices.Clone(w.DependsOn),
			EvidenceRefs:  slices.Clone(w.EvidenceRefs),
			Usage:         u,
			CostUSD:       costUSD,
			CacheHitRate:  computeCacheHitRate(u),
		})
	}

	totalUsage := snap.Usage
	if totalUsage.InputTokens == 0 && aggUsage.InputTokens > 0 {
		totalUsage.InputTokens = aggUsage.InputTokens
		totalUsage.OutputTokens = aggUsage.OutputTokens
		totalUsage.CacheReadTokens = aggUsage.CacheReadTokens
		totalUsage.CacheWriteTokens = aggUsage.CacheWriteTokens
		totalUsage.ModelRequests = aggUsage.ModelRequests
		totalUsage.ToolCalls = aggUsage.ToolCalls
	}

	commits := make([]SwarmCommitDetail, 0, len(snap.Commits))
	for _, c := range snap.Commits {
		commits = append(commits, SwarmCommitDetail{
			WorkerIndex: c.WorkerIndex,
			WorkerID:    c.WorkerID,
			RunID:       c.RunID,
			Model:       c.Model,
			CommitSHA:   c.CommitSHA,
			Paths:       slices.Clone(c.Paths),
			Error:       c.Error,
		})
	}

	var events []SwarmEventDetail
	if rawEvents, _, eerr := TailSwarmEvents(filepath.Join(controlDir, "events.jsonl"), 0); eerr == nil && len(rawEvents) > 0 {
		start := 0
		if len(rawEvents) > 40 {
			start = len(rawEvents) - 40
		}
		events = make([]SwarmEventDetail, 0, len(rawEvents)-start)
		for _, ev := range rawEvents[start:] {
			events = append(events, SwarmEventDetail{
				Timestamp: ev.Timestamp,
				SwarmID:   ev.SwarmID,
				Type:      ev.Type,
				WorkerID:  ev.WorkerID,
				Index:     ev.Index,
				RunID:     ev.RunID,
				Message:   ev.Message,
			})
		}
	}

	return SwarmDetailSnapshot{
		SwarmID:                snap.SwarmID,
		WorkDir:                snap.WorkDir,
		ControlDir:             controlDir,
		ExecutionMode:          snap.ExecutionMode,
		ScratchBackend:         snap.ScratchBackend,
		SocketPath:             snap.SocketPath,
		State:                  state,
		Paused:                 snap.Paused,
		PauseReason:            snap.PauseReason,
		Stale:                  stale,
		StartedAt:              snap.StartedAt,
		UpdatedAt:              snap.UpdatedAt,
		FinishedAt:             snap.FinishedAt,
		PID:                    snap.PID,
		Error:                  snap.Error,
		ElasticScaling:         snap.ElasticScaling,
		MinConcurrency:         snap.MinConcurrency,
		MaxConcurrency:         snap.MaxConcurrency,
		ActiveConcurrencyLimit: snap.ActiveConcurrencyLimit,
		ScaleUpCount:           snap.ScaleUpCount,
		ScaleDownCount:         snap.ScaleDownCount,
		Usage:                  totalUsage,
		TotalCostUSD:           totalCost,
		CacheHitRate:           computeCacheHitRate(totalUsage),
		Overlay:                snap.Overlay,
		Workers:                workers,
		Commits:                commits,
		Faults:                 slices.Clone(snap.Faults),
		Events:                 events,
	}, nil
}
