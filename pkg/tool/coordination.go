package tool

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"

	"m31labs.dev/buckley/pkg/graft"
	"m31labs.dev/buckley/pkg/tool/builtin"
)

// StartCoordination binds a graft worker as the edit guard for all
// registered tools and optionally exposes graft_coord. It is expected
// to be called once at setup; the Registry owns the worker thereafter.
func (r *Registry) StartCoordination(root, runID, group, agentID string, resources []string, expose bool) error {
	if r == nil {
		return fmt.Errorf("start coordination: nil registry")
	}
	if runID == "" {
		var b [16]byte
		if _, err := rand.Read(b[:]); err != nil {
			return fmt.Errorf("start coordination: generate run ID: %w", err)
		}
		runID = hex.EncodeToString(b[:])
	}
	if group == "" {
		group = runID
	}
	var w *graft.Worker
	var err error
	if agentID == "" {
		w, err = graft.BeginWorker(root, runID, group, resources)
	} else {
		w, err = graft.AttachWorker(root, runID, group, agentID, resources)
	}
	if err != nil {
		return fmt.Errorf("start coordination: %w", err)
	}
	r.mu.Lock()
	if r.coordination != nil {
		r.mu.Unlock()
		_ = w.Close()
		return fmt.Errorf("start coordination: already configured")
	}
	r.coordination = w
	r.coordinationGroup = group
	r.coordinationRoot = root
	r.coordinationScoped = len(resources) > 0
	r.mu.Unlock()
	for _, t := range r.snapshotTools() {
		if setter, ok := t.(interface{ SetEditGuard(builtin.EditGuard) }); ok {
			setter.SetEditGuard(w)
		}
		if et, ok := t.(*builtin.EditFileTool); ok {
			et.Guard = w
		}
	}
	if expose {
		r.Register(&builtin.GraftCoordTool{Worker: w})
	}
	return nil
}

// CoordinationGroup returns the coordination group bound at StartCoordination.
func (r *Registry) CoordinationGroup() string {
	if r == nil {
		return ""
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.coordinationGroup
}

// CloseCoordination closes the owned graft worker, if any. It is safe
// to call multiple times or on a Registry without coordination.
func (r *Registry) CloseCoordination() error {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	w := r.coordination
	r.coordination = nil
	r.mu.Unlock()
	if w == nil {
		return nil
	}
	return w.Close()
}
