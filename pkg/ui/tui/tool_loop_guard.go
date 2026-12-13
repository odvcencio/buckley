package tui

import (
	"fmt"

	"m31labs.dev/buckley/pkg/agentloop"
	"m31labs.dev/buckley/pkg/config"
	"m31labs.dev/buckley/pkg/conversation"
	"m31labs.dev/buckley/pkg/model"
)

// newInteractiveToolLoopGovernor builds the shared loop governor
// (pkg/agentloop) an interactive turn consults every round: it is passed
// directly as agentloop.ControllerConfig.Governor (see
// Controller.newToolLoopController) so the round-ceiling check and every
// tool-call Observe() consultation run through the one shared engine
// instance, matching how pkg/headless and other Controller-driven callers
// consult it.
func newInteractiveToolLoopGovernor(cfg *config.Config) *agentloop.Governor {
	governorConfig := agentloop.DefaultConfig()
	if cfg != nil {
		if limit := cfg.AgentController.EmergencyFuse.ModelRequests; limit > 0 {
			governorConfig.MaxRounds = limit
		}
		if limit := cfg.AgentController.EmergencyFuse.ToolExecutions; limit > 0 {
			governorConfig.MaxToolCalls = limit
		}
	}
	return agentloop.New(governorConfig)
}

// newInteractiveProgressController opts interactive turns into the shared
// progress projection only when the configured rollout mode says so. The
// Governor remains the distant hard backstop in every mode.
func newInteractiveProgressController(cfg *config.Config) *agentloop.ProgressController {
	if cfg == nil {
		return nil
	}
	return agentloop.NewProgressController(
		cfg.AgentController.Mode,
		cfg.AgentController.PolicyVersion,
		agentloop.Fuses{
			ModelRequests:  cfg.AgentController.EmergencyFuse.ModelRequests,
			ToolExecutions: cfg.AgentController.EmergencyFuse.ToolExecutions,
			WallTime:       cfg.AgentController.EmergencyFuse.WallTime,
		},
	)
}

func (c *Controller) handleToolLoopContextError(err error, state *toolLoopState) bool {
	if c == nil || state == nil || !model.IsContextLengthError(err) || state.contextRetries >= 2 {
		return false
	}
	state.contextRetries++
	state.contextScale = nextContextProjectionScale(state.contextScale)
	if c.app != nil {
		c.app.SetStatus(fmt.Sprintf("Context limit reached; retrying with %.0f%% projection", state.contextScale*100))
	}
	return true
}

func nextContextProjectionScale(current float64) float64 {
	if current <= 0 || current > 1 {
		current = 1
	}
	next := current * 0.55
	if next < 0.25 {
		next = 0.25
	}
	return next
}

func contextProjectionStatus(stats conversation.ContextProjectionStats) string {
	var label string
	if stats.Compacted && stats.OriginalTokens > 0 && stats.ProjectedTokens > 0 {
		label = fmt.Sprintf("context ~%.1fk→%.1fk", float64(stats.OriginalTokens)/1000, float64(stats.ProjectedTokens)/1000)
		if stats.Emergency {
			label += " emergency"
		} else {
			label += " compacted"
		}
		if stats.ToolResultsCompacted > 0 {
			label += fmt.Sprintf(", pruned %d tool result(s)", stats.ToolResultsCompacted)
		}
		if stats.HistoryCollapsed {
			label += ", history folded"
		}
	}
	if stats.ContinuationActive {
		continuationLabel := "continuation: reset"
		if stats.ContinuationHit {
			continuationLabel = "continuation: hit"
		}
		if label != "" {
			label += ", "
		}
		label += continuationLabel
	}
	return label
}
