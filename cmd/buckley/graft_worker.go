package main

import (
	"fmt"
	"slices"
	"strings"

	"m31labs.dev/buckley/pkg/graft"
	"m31labs.dev/buckley/pkg/tool"
	"m31labs.dev/buckley/pkg/tool/builtin"
)

func configureGraftWorker(registry *tool.Registry, cwd string, limits acpLoopLimits, allowed []string) error {
	if registry == nil {
		return fmt.Errorf("graft worker: nil registry")
	}
	w, err := graft.AttachWorker(cwd, limits.RunID, limits.ParentSessionID, limits.GraftAgentID, limits.GraftResources)
	if err != nil {
		return fmt.Errorf("graft worker: %w", err)
	}
	if !slices.Contains(allowed, "graft_coord") {
		return fmt.Errorf("graft worker: graft_coord must be in allowed tools")
	}
	for _, name := range allowed {
		switch strings.TrimSpace(name) {
		case "read_file", "edit_file", "graft_coord", "run_verification", "submit_artifact":
		default:
			return fmt.Errorf("graft worker: tool %q is not allowed for a graft worker", name)
		}
	}
	registry.Register(&builtin.GraftCoordTool{Worker: w})
	if slices.Contains(allowed, "edit_file") {
		if len(limits.GraftResources) == 0 {
			return fmt.Errorf("graft worker: edit_file requires owned resources")
		}
		candidate, ok := registry.Get("edit_file")
		if !ok {
			return fmt.Errorf("graft worker: edit_file is not registered")
		}
		editTool, ok := candidate.(*builtin.EditFileTool)
		if !ok {
			return fmt.Errorf("graft worker: edit_file has unexpected type %T", candidate)
		}
		editTool.Guard = w
	}
	return nil
}
