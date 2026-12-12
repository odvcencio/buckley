package graft

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/odvcencio/graft/pkg/coord"
	"github.com/odvcencio/graft/pkg/repo"
)

// Worker is a Graft coordination participant for one Buckley run.
type Worker struct {
	c       *coord.Coordinator
	root    string
	runID   string
	group   string
	targets map[string]map[string]bool

	mu            sync.Mutex
	closed        bool
	owns          bool
	stopHeartbeat chan struct{}
	heartbeatDone chan struct{}
}

func openWorkerCoordinator(root string) (*coord.Coordinator, string, error) {
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return nil, "", fmt.Errorf("resolving graft workspace root: %w", err)
	}
	absRoot = filepath.Clean(absRoot)
	r, err := repo.Open(absRoot)
	if err != nil {
		return nil, "", fmt.Errorf("opening graft workspace %q: %w", absRoot, err)
	}
	if absRoot != filepath.Clean(r.RootDir) {
		return nil, "", fmt.Errorf("graft workspace root mismatch: got %q, want %q", absRoot, filepath.Clean(r.RootDir))
	}
	cfg := coord.DefaultConfig
	cfg.ConflictMode = "hard_block"
	return coord.New(r, cfg), absRoot, nil
}

func validateWorkerIdentity(runID, group string) error {
	if runID == "" {
		return fmt.Errorf("runID is required")
	}
	if group == "" {
		return fmt.Errorf("group is required")
	}
	return nil
}

// BeginWorker registers a parent-owned worker and acquires claims for resources.
func BeginWorker(root, runID, group string, resources []string) (*Worker, error) {
	if err := validateWorkerIdentity(runID, group); err != nil {
		return nil, err
	}
	c, absRoot, err := openWorkerCoordinator(root)
	if err != nil {
		return nil, err
	}
	targets, err := parseTargets(resources)
	if err != nil {
		return nil, fmt.Errorf("parsing graft targets: %w", err)
	}
	w := &Worker{c: c, root: absRoot, runID: runID, group: group, targets: targets, owns: true}
	if err := w.checkTargets(); err != nil {
		return nil, fmt.Errorf("checking graft targets: %w", err)
	}
	hostname, err := os.Hostname()
	if err != nil {
		return nil, fmt.Errorf("getting hostname: %w", err)
	}
	agentID, err := c.RegisterAgent(coord.AgentInfo{Name: workerPrefix(group) + runID, Workspace: filepath.Base(absRoot), Host: hostname})
	if err != nil {
		return nil, fmt.Errorf("registering graft agent: %w", err)
	}
	c.AgentID = agentID
	rollback := func(cause error) (*Worker, error) {
		if derr := c.DeregisterAgent(agentID); derr != nil {
			return nil, fmt.Errorf("%w (rolling back graft agent registration: %v)", cause, derr)
		}
		return nil, cause
	}
	seen := make(map[string]string, len(targets))
	for _, file := range slices.Sorted(maps.Keys(targets)) {
		for _, key := range slices.Sorted(maps.Keys(targets[file])) {
			if prev, ok := seen[key]; ok {
				return rollback(fmt.Errorf("duplicate graft entity key %q in %q and %q", key, prev, file))
			}
			seen[key] = file
			if err := c.AcquireClaim(agentID, coord.ClaimRequest{EntityKey: key, File: file, Mode: coord.ClaimEditing}); err != nil {
				return rollback(fmt.Errorf("acquiring graft claim for %q in %q: %w", key, file, err))
			}
		}
	}
	w.startHeartbeat(agentID)
	return w, nil
}

// AttachWorker attaches to an existing worker without taking ownership of it.
func AttachWorker(root, runID, group, agentID string, resources []string) (*Worker, error) {
	if err := validateWorkerIdentity(runID, group); err != nil {
		return nil, err
	}
	if agentID == "" {
		return nil, fmt.Errorf("agentID is required")
	}
	c, absRoot, err := openWorkerCoordinator(root)
	if err != nil {
		return nil, err
	}
	targets, err := parseTargets(resources)
	if err != nil {
		return nil, fmt.Errorf("parsing graft targets: %w", err)
	}
	info, err := c.GetAgent(agentID)
	if err != nil {
		return nil, fmt.Errorf("getting graft agent %q: %w", agentID, err)
	}
	wantName := workerPrefix(group) + runID
	if info.Name != wantName {
		return nil, fmt.Errorf("graft agent %q has name %q, want %q", agentID, info.Name, wantName)
	}
	c.AgentID = agentID
	return &Worker{c: c, root: absRoot, runID: runID, group: group, targets: targets}, nil
}

func (w *Worker) startHeartbeat(agentID string) {
	stop := make(chan struct{})
	done := make(chan struct{})
	w.stopHeartbeat = stop
	w.heartbeatDone = done
	go func() {
		defer close(done)
		ticker := time.NewTicker(30 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
				_ = w.c.Heartbeat(agentID)
			}
		}
	}()
}

// ID returns the registered Graft agent ID.
func (w *Worker) ID() string {
	if w == nil || w.c == nil {
		return ""
	}
	return w.c.AgentID
}

// Close stops the parent heartbeat and deregisters a parent-owned worker.
// It is idempotent; attached workers do not deregister the parent agent.
func (w *Worker) Close() error {
	if w == nil {
		return nil
	}
	w.mu.Lock()
	if w.closed {
		w.mu.Unlock()
		return nil
	}
	w.closed = true
	owns := w.owns
	stop := w.stopHeartbeat
	done := w.heartbeatDone
	id := ""
	if w.c != nil {
		id = w.c.AgentID
	}
	w.mu.Unlock()
	if stop != nil {
		close(stop)
	}
	if done != nil {
		<-done
	}
	if !owns || w.c == nil || id == "" {
		return nil
	}
	if err := w.c.DeregisterAgent(id); err != nil {
		return fmt.Errorf("deregistering graft agent %q: %w", id, err)
	}
	return nil
}
