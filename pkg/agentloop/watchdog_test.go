package agentloop

import (
	"fmt"
	"strings"
	"testing"

	"m31labs.dev/buckley/pkg/model"
)

func readCall(path string) model.ToolCall {
	return model.ToolCall{Function: model.FunctionCall{Name: "read_file", Arguments: `{"Path":"` + path + `"}`}}
}

func readPageCall(path string, start, end int) model.ToolCall {
	return model.ToolCall{Function: model.FunctionCall{Name: "read_file", Arguments: fmt.Sprintf(`{"path":%q,"start_line":%d,"end_line":%d}`, path, start, end)}}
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

	// read_file returns at most 100 lines, so a long file takes many calls.
	t.Run("paging_through_a_long_file_is_allowed", func(t *testing.T) {
		wd := NewLoopWatchdog()
		for page := range 20 {
			call := readPageCall("long.go", page*100+1, page*100+100)
			if got := wd.ObserveRound(nil, []model.ToolCall{call}, false, page+1); got.Action != "allow" {
				t.Fatalf("page %d = %+v, want allow", page+1, got)
			}
		}
	})

	t.Run("different_anchors_are_different_reads", func(t *testing.T) {
		wd := NewLoopWatchdog()
		for i := range 10 {
			call := model.ToolCall{Function: model.FunctionCall{Name: "read_file", Arguments: fmt.Sprintf(`{"path":"a.go","anchor":"func f%d("}`, i)}}
			if got := wd.ObserveRound(nil, []model.ToolCall{call}, false, i+1); got.Action != "allow" {
				t.Fatalf("anchor %d = %+v, want allow", i, got)
			}
		}
	})

	t.Run("same_lines_repeated_between_other_pages_escalate", func(t *testing.T) {
		wd := NewLoopWatchdog()
		var actions []string
		for i := range 6 {
			calls := []model.ToolCall{readPageCall("a.go", 101, 200), readPageCall("a.go", 1000+i*100, 1099+i*100)}
			got := wd.ObserveRound(nil, calls, false, 2*i+2)
			actions = append(actions, got.Action)
			if got.Action == "nudge" && !strings.Contains(got.Message, "answer") {
				t.Fatalf("nudge %q tells a read-only worker only to edit", got.Message)
			}
		}
		want := "allow allow nudge nudge nudge escalate"
		if got := strings.Join(actions, " "); got != want {
			t.Fatalf("actions = %q, want %q", got, want)
		}
	})
}
