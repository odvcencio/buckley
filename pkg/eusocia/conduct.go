package eusocia

import (
	"fmt"
	"strings"
)

// ConductorConfig controls how a failed worker wave is continued.
type ConductorConfig struct {
	MaxWaves             int
	ToolCallBump         int
	MaxToolCallsCap      int
	EscalationModel      string
	TournamentOnRetry    bool
	VerifyTimeoutSeconds float64
}

// WaveWorkerOutcome describes the result of a worker in the preceding wave.
type WaveWorkerOutcome struct {
	WorkerID       string
	Succeeded      bool
	Error          string
	PartialFiles   []string
	EscalatedPaths []string
	ToolCalls      int
	Model          string
}

// RecoverySummary reports the synthesized recovery wave.
type RecoverySummary struct {
	Wave             int
	RecoveredWorkers []string
	SkippedSucceeded int
	EscalatedModel   string
}

// BuildRecoveryWaveEUS compiles a swarm, removes workers that already succeeded,
// adjusts remaining workers for a continuation attempt, and renders valid EUS.
func BuildRecoveryWaveEUS(origEUS []byte, outcomes []WaveWorkerOutcome, cfg ConductorConfig) ([]byte, RecoverySummary, error) {
	compiled, err := CompileSwarm("recovery.eus", origEUS, CompileOptions{})
	if err != nil {
		return nil, RecoverySummary{}, fmt.Errorf("compile original swarm: %w", err)
	}
	params := make(map[string]any, len(compiled.Params)+2)
	for key, value := range compiled.Params {
		params[key] = value
	}

	outcomeByID := make(map[string]WaveWorkerOutcome, len(outcomes))
	succeeded := make(map[string]bool, len(outcomes))
	summary := RecoverySummary{Wave: 1}
	for _, outcome := range outcomes {
		if outcome.Succeeded {
			summary.SkippedSucceeded++
			succeeded[outcome.WorkerID] = true
		}
		outcomeByID[outcome.WorkerID] = outcome
	}

	workers, _, err := extractWorkerMaps(params["workers"])
	if err != nil {
		return nil, RecoverySummary{}, fmt.Errorf("read original workers: %w", err)
	}
	recovered := make([]map[string]any, 0, len(workers))
	toolCallBump := cfg.ToolCallBump
	if toolCallBump <= 0 {
		toolCallBump = 12
	}
	toolCallCap := cfg.MaxToolCallsCap
	if toolCallCap <= 0 {
		toolCallCap = 60
	}
	maxWaves := cfg.MaxWaves
	if maxWaves <= 0 {
		maxWaves = 3
	}
	for _, original := range workers {
		id, _ := original["id"].(string)
		if succeeded[id] {
			continue
		}
		worker := make(map[string]any, len(original)+5)
		for key, value := range original {
			worker[key] = value
		}
		outcome := outcomeByID[id]
		deps := stringValues(worker["depends_on"])
		remainingDeps := make([]string, 0, len(deps))
		for _, dep := range deps {
			if !succeeded[dep] {
				remainingDeps = append(remainingDeps, dep)
			}
		}
		if len(remainingDeps) > 0 {
			worker["depends_on"] = remainingDeps
		} else {
			delete(worker, "depends_on")
		}

		resources := stringValues(worker["resources"])
		seenResources := make(map[string]bool, len(resources)+len(outcome.EscalatedPaths))
		for _, resource := range resources {
			seenResources[resource] = true
		}
		for _, path := range outcome.EscalatedPaths {
			path = strings.TrimSpace(path)
			if path != "" && !seenResources[path] {
				resources = append(resources, path)
				seenResources[path] = true
			}
		}
		if len(resources) > 0 {
			worker["resources"] = resources
		}

		currentBudget := intValue(worker["max_tool_calls"])
		if outcome.ToolCalls > currentBudget {
			currentBudget = outcome.ToolCalls
		}
		newBudget := currentBudget + toolCallBump
		if newBudget > toolCallCap {
			newBudget = toolCallCap
		}
		worker["max_tool_calls"] = newBudget

		if len(outcome.PartialFiles) > 0 {
			files := uniqueStrings(outcome.PartialFiles)
			context := fmt.Sprintf("Continuation context (recovery wave 1 of %d): continue and verify the partial work in %s.", maxWaves, strings.Join(files, ", "))
			if msg := strings.TrimSpace(outcome.Error); msg != "" {
				context += " Previous attempt reported: " + msg + "."
			}
			if task, ok := worker["initial_task"].(string); ok && strings.TrimSpace(task) != "" {
				worker["initial_task"] = context + "\n\nOriginal task: " + task
			} else {
				worker["initial_task"] = context
			}
		}
		if model := strings.TrimSpace(cfg.EscalationModel); model != "" {
			worker["model"] = model
			summary.EscalatedModel = model
		}
		if cfg.TournamentOnRetry {
			worker["strategy"] = "tournament"
			worker["tournament_n"] = 2
		}
		recovered = append(recovered, worker)
		if id != "" {
			summary.RecoveredWorkers = append(summary.RecoveredWorkers, id)
		}
	}
	params["workers"] = recovered
	params["promote_incremental"] = true
	if cfg.VerifyTimeoutSeconds > 0 {
		params["verify_timeout_seconds"] = cfg.VerifyTimeoutSeconds
	}

	generated, err := RenderSwarmEUS("", params)
	if err != nil {
		return nil, RecoverySummary{}, fmt.Errorf("render recovery wave: %w", err)
	}
	if _, err := CompileSwarm("recovery-wave.eus", generated, CompileOptions{}); err != nil {
		return nil, RecoverySummary{}, fmt.Errorf("validate recovery wave: %w", err)
	}
	return generated, summary, nil
}

func stringValues(value any) []string {
	switch values := value.(type) {
	case []string:
		return append([]string(nil), values...)
	case []any:
		result := make([]string, 0, len(values))
		for _, value := range values {
			if text, ok := value.(string); ok {
				result = append(result, text)
			}
		}
		return result
	default:
		return nil
	}
}

func intValue(value any) int {
	switch value := value.(type) {
	case int:
		return value
	case int64:
		return int(value)
	case float64:
		return int(value)
	default:
		return 0
	}
}

func uniqueStrings(values []string) []string {
	seen := make(map[string]bool, len(values))
	result := make([]string, 0, len(values))
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value != "" && !seen[value] {
			seen[value] = true
			result = append(result, value)
		}
	}
	return result
}
