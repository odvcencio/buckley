package tui

import (
	"testing"
	"time"

	"m31labs.dev/buckley/pkg/telemetry"
	"m31labs.dev/buckley/pkg/ui/widgets"
)

func TestTelemetryBridgeDelayedTaskCompletionSidebarUpdateRace(t *testing.T) {
	bridge := &TelemetryUIBridge{
		runningTools:       make(map[string]widgets.RunningTool),
		activities:         make(map[string]widgets.ActivityRecord),
		activeTouches:      make(map[string]touchEntry),
		experimentVariants: make(map[string]widgets.ExperimentVariant),
	}

	bridge.handleEvent(telemetry.Event{Type: telemetry.EventTaskCompleted, TaskID: "task"})

	// Keep mutating the state read by updateSidebar across the delayed refresh.
	// The bridge mutex serializes these changes with its sidebar snapshots.
	deadline := time.Now().Add(750 * time.Millisecond)
	for time.Now().Before(deadline) {
		bridge.mu.Lock()
		bridge.runningTools["tool"] = widgets.RunningTool{ID: "tool", Name: "shell"}
		bridge.activities["tool"] = widgets.ActivityRecord{ID: "tool", Status: widgets.ActivityRunning}
		delete(bridge.runningTools, "tool")
		bridge.mu.Unlock()
	}
}
