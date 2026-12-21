package agentloop

import (
	"testing"

	"m31labs.dev/buckley/pkg/model"
)

func readCall(path string) model.ToolCall {
	return model.ToolCall{Function: model.FunctionCall{Name: "read_file", Arguments: `{"Path":"` + path + `"}`}}
}

func editCall(path string) model.ToolCall {
	return model.ToolCall{Function: model.FunctionCall{Name: "edit_file", Arguments: `{"Path":"` + path + `"}`}}
}

func TestLoopWatchdog_Decisions(t *testing.T) {
	t.Run("nudge_then_escalate_on_spin_loop", func(t *testing.T) {
		wd := NewLoopWatchdog()
		if got := wd.ObserveRound(nil, []model.ToolCall{readCall("a.go")}, false, 1); got.Action != "allow" {
			t.Fatalf("round 1 = %+v, want allow", got)
		}
		if got := wd.ObserveRound(nil, []model.ToolCall{readCall("a.go")}, false, 2); got.Action != "allow" {
			t.Fatalf("round 2 = %+v, want allow", got)
		}
		if got := wd.ObserveRound(nil, []model.ToolCall{readCall("a.go")}, false, 3); got.Action != "nudge" {
			t.Fatalf("round 3 = %+v, want nudge", got)
		}
		// Repeat at same read count shouldn't spam nudge.
		if got := wd.ObserveRound(nil, []model.ToolCall{editCall("a.go")}, true, 4); got.Action != "allow" {
			t.Fatalf("edit round = %+v, want allow", got)
		}
		wd.ObserveRound(nil, []model.ToolCall{readCall("a.go")}, false, 5)
		wd.ObserveRound(nil, []model.ToolCall{readCall("a.go")}, false, 6)
		if got := wd.ObserveRound(nil, []model.ToolCall{readCall("a.go")}, false, 7); got.Action != "escalate" {
			t.Fatalf("round 7 = %+v, want escalate", got)
		}
	})

	t.Run("fold_context_after_compaction_with_diff", func(t *testing.T) {
		wd := NewLoopWatchdog()
		wd.RecordCompaction()
		wd.ObserveRound(nil, []model.ToolCall{readCall("b.go")}, true, 1)
		wd.ObserveRound(nil, []model.ToolCall{readCall("b.go")}, true, 2)
		if got := wd.ObserveRound(nil, []model.ToolCall{readCall("b.go")}, true, 3); got.Action != "fold_context" {
			t.Fatalf("after compaction = %+v, want fold_context", got)
		}
	})
}
