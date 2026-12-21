package agentloop

import (
	"encoding/json"
	"strings"
	"sync"

	"m31labs.dev/buckley/pkg/model"
	"m31labs.dev/buckley/pkg/types"
)

// WatchdogDecision describes the Arbiter-evaluated spin-loop / compaction action.
type WatchdogDecision struct {
	Action  string // "allow", "nudge", "fold_context", or "escalate"
	Message string
}

// LoopWatchdog tracks repeated identical file reads across compactions and
// consecutive zero-diff rounds, consulting runtime/watchdog.arb when available.
type LoopWatchdog struct {
	mu             sync.Mutex
	readCounts     map[string]int
	zeroDiffRounds int
	compactions    int
	maxReads       int
	nudgedAt       int
	foldedAt       int
}

// NewLoopWatchdog constructs an empty watchdog.
func NewLoopWatchdog() *LoopWatchdog {
	return &LoopWatchdog{readCounts: make(map[string]int)}
}

// RecordCompaction notes that conversation history was compacted.
func (w *LoopWatchdog) RecordCompaction() {
	if w == nil {
		return
	}
	w.mu.Lock()
	w.compactions++
	w.mu.Unlock()
}

// ObserveRound records tool calls for one round and returns the watchdog decision.
func (w *LoopWatchdog) ObserveRound(rules types.RuleEvaluator, calls []model.ToolCall, hasDiff bool, toolCalls int) WatchdogDecision {
	if w == nil {
		return WatchdogDecision{Action: "allow"}
	}
	w.mu.Lock()
	if w.readCounts == nil {
		w.readCounts = make(map[string]int)
	}
	madeEdit := false
	for _, call := range calls {
		name := strings.ToLower(strings.TrimSpace(call.Function.Name))
		switch name {
		case "read_file":
			var args struct {
				Path string `json:"Path"`
			}
			if err := json.Unmarshal([]byte(call.Function.Arguments), &args); err == nil {
				key := strings.TrimSpace(args.Path)
				if key == "" {
					var lower struct {
						Path string `json:"path"`
					}
					if json.Unmarshal([]byte(call.Function.Arguments), &lower) == nil {
						key = strings.TrimSpace(lower.Path)
					}
				}
				if key != "" {
					w.readCounts[key]++
					if w.readCounts[key] > w.maxReads {
						w.maxReads = w.readCounts[key]
					}
				}
			}
		case "edit_file", "write_file", "apply_patch", "structural_edit", "edit_decl":
			madeEdit = true
		}
	}
	if madeEdit {
		w.zeroDiffRounds = 0
	} else if len(calls) > 0 {
		w.zeroDiffRounds++
	}
	repReads := w.maxReads
	zeroRounds := w.zeroDiffRounds
	comps := w.compactions
	nudgedAt := w.nudgedAt
	foldedAt := w.foldedAt
	w.mu.Unlock()

	dec := WatchdogDecision{Action: "allow"}
	if rules != nil {
		res, err := rules.EvalStrategy("runtime/watchdog", "on_round", map[string]any{
			"watchdog.repeated_reads":   repReads,
			"watchdog.zero_diff_rounds": zeroRounds,
			"watchdog.compactions":      comps,
			"watchdog.tool_calls":       toolCalls,
			"watchdog.has_diff":         hasDiff,
		})
		if err == nil {
			action := strings.ToLower(strings.TrimSpace(res.String("action")))
			if action != "" {
				dec.Action = action
				dec.Message = boundedGuidance(res.String("message"))
			}
		}
	} else {
		// Deterministic fallback when no Arbiter engine is attached.
		switch {
		case repReads >= 6 && zeroRounds >= 3:
			dec = WatchdogDecision{
				Action:  "escalate",
				Message: "Spin-loop watchdog escalated: repeated identical file reads without workspace changes.",
			}
		case comps >= 1 && repReads >= 3 && hasDiff:
			dec = WatchdogDecision{
				Action:  "fold_context",
				Message: "Compaction watchdog: fold conversation into current overlay diff and latest failing diagnostic.",
			}
		case repReads >= 3 && zeroRounds >= 2:
			dec = WatchdogDecision{
				Action:  "nudge",
				Message: "Watchdog reminder: you have re-read the same file multiple times without making an edit. Apply your smallest concrete change now or report the blocker.",
			}
		}
	}

	w.mu.Lock()
	defer w.mu.Unlock()
	switch dec.Action {
	case "nudge":
		if repReads == nudgedAt {
			return WatchdogDecision{Action: "allow"}
		}
		w.nudgedAt = repReads
	case "fold_context":
		if comps == foldedAt && repReads == nudgedAt {
			return WatchdogDecision{Action: "allow"}
		}
		w.foldedAt = comps
		w.nudgedAt = repReads
	}
	return dec
}
