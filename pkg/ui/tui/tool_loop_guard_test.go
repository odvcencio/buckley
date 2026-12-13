package tui

import (
	"fmt"
	"strings"
	"testing"

	"m31labs.dev/buckley/pkg/config"
	"m31labs.dev/buckley/pkg/conversation"
	"m31labs.dev/fluffyui/backend/sim"
)

func TestInteractiveToolLoopGovernorUsesConfiguredEmergencyFuse(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.AgentController.EmergencyFuse.ModelRequests = 40
	governor := newInteractiveToolLoopGovernor(cfg)

	for round := 1; round <= 40; round++ {
		if decision := governor.BeginRound(); decision.Stop {
			t.Fatalf("round %d stopped early: %+v", round, decision)
		}
	}
	decision := governor.BeginRound()
	if !decision.Stop || !strings.Contains(decision.Reason, "40-round") {
		t.Fatalf("round 41 decision = %+v, want configured 40-round stop", decision)
	}
}

func TestInteractiveToolLoopGovernorAllowsTranscriptSizedProgress(t *testing.T) {
	governor := newInteractiveToolLoopGovernor(config.DefaultConfig())
	for round := 1; round <= 40; round++ {
		if decision := governor.BeginRound(); decision.Stop {
			t.Fatalf("productive round %d stopped: %+v", round, decision)
		}
		decision := governor.Observe(
			"read_file",
			fmt.Sprintf(`{"path":"file-%d.go"}`, round),
			fmt.Sprintf("new evidence %d", round),
			true,
		)
		if decision.Stop {
			t.Fatalf("productive tool call %d stopped: %+v", round, decision)
		}
	}
}

func TestInteractiveProgressControllerHonorsRolloutMode(t *testing.T) {
	cfg := config.DefaultConfig()
	if got := newInteractiveProgressController(cfg); got != nil {
		t.Fatalf("legacy progress controller = %+v, want nil", got)
	}
	cfg.AgentController.Mode = "shadow"
	cfg.AgentController.PolicyVersion = "progress-v2"
	cfg.AgentController.EmergencyFuse.ModelRequests = 41
	got := newInteractiveProgressController(cfg)
	if got == nil || got.Mode != "shadow" || got.PolicyVersion != "progress-v2" || got.Fuses.ModelRequests != 41 {
		t.Fatalf("interactive progress controller = %+v", got)
	}
}

func TestHandleToolLoopContextErrorRetriesTwice(t *testing.T) {
	app, err := NewWidgetApp(WidgetAppConfig{Backend: sim.New(80, 24)})
	if err != nil {
		t.Fatal(err)
	}
	ctrl := &Controller{app: app}
	state := &toolLoopState{contextScale: 1}
	contextErr := fmt.Errorf("maximum context length exceeded")

	if !ctrl.handleToolLoopContextError(contextErr, state) {
		t.Fatal("first context error should be retried")
	}
	firstScale := state.contextScale
	if firstScale >= 1 || state.contextRetries != 1 {
		t.Fatalf("state after first retry = %+v", state)
	}
	if !ctrl.handleToolLoopContextError(contextErr, state) {
		t.Fatal("second context error should be retried")
	}
	if state.contextScale >= firstScale || state.contextRetries != 2 {
		t.Fatalf("state after second retry = %+v", state)
	}
	if ctrl.handleToolLoopContextError(contextErr, state) {
		t.Fatal("third context error must be returned to caller")
	}
	if ctrl.handleToolLoopContextError(fmt.Errorf("provider unavailable"), &toolLoopState{contextScale: 1}) {
		t.Fatal("unrelated provider error must not be consumed")
	}
}

func TestContextProjectionStatus(t *testing.T) {
	if got := contextProjectionStatus(conversation.ContextProjectionStats{}); got != "" {
		t.Fatalf("empty projection status = %q", got)
	}
	got := contextProjectionStatus(conversation.ContextProjectionStats{
		Compacted: true, OriginalTokens: 120_000, ProjectedTokens: 60_000,
		ToolResultsCompacted: 3, HistoryCollapsed: true,
	})
	if !strings.Contains(got, "120.0k→60.0k") || !strings.Contains(got, "compacted") ||
		!strings.Contains(got, "pruned 3 tool result(s)") || !strings.Contains(got, "history folded") {
		t.Fatalf("projection status = %q", got)
	}
}
