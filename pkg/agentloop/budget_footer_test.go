package agentloop

import (
	"context"
	"strings"
	"testing"

	"m31labs.dev/buckley/pkg/model"
)

func TestFormatBudgetFooter(t *testing.T) {
	for _, tc := range []struct {
		name string
		got  string
		want string
	}{
		{
			name: "unbounded quiet",
			got:  formatBudgetFooter(3, 0, 5, 0.1, 0, 2, true),
			want: "",
		},
		{
			name: "request bounded",
			got:  formatBudgetFooter(3, 10, 5, 0, 0, 2, true),
			want: "\n\n[budget: requests 3/10 (7 left), tool_calls 5, dirty_files 2, verified: true]",
		},
		{
			name: "cost bounded",
			got:  formatBudgetFooter(3, 0, 5, 0.1234, 1.5, 0, false),
			want: "\n\n[budget: tool_calls 5, dirty_files 0, verified: false, cost $0.1234/$1.5000]",
		},
		{
			name: "clamped remaining",
			got:  formatBudgetFooter(15, 10, 5, 0, 0, 1, false),
			want: "\n\n[budget: requests 15/10 (0 left), tool_calls 5, dirty_files 1, verified: false]",
		},
		{
			name: "request and cost bounded",
			got:  formatBudgetFooter(1, 4, 2, 0.25, 2, 3, true),
			want: "\n\n[budget: requests 1/4 (3 left), tool_calls 2, dirty_files 3, verified: true, cost $0.2500/$2.0000]",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.got != tc.want {
				t.Fatalf("formatBudgetFooter() = %q, want %q", tc.got, tc.want)
			}
		})
	}
}

func TestController_ObserveToolRoundAppendsBudgetFooter(t *testing.T) {
	history := &recordingHistory{}
	ctrl := &Controller{cfg: ControllerConfig{
		Governor:         New(Config{MaxToolCalls: 10}),
		History:          history,
		MaxModelRequests: 8,
	}}
	ctrl.totals.modelRequests = 2
	calls := []model.ToolCall{
		{ID: "read", Function: model.FunctionCall{Name: "read_file", Arguments: `{}`}},
		{ID: "write", Function: model.FunctionCall{Name: "write_file", Arguments: `{"path":"a.txt"}`}},
	}
	state := newToolRoundState(calls)
	state.outcomes[0] = ToolOutcome{Content: "source evidence", Success: true, StateObserved: true}
	state.outcomes[1] = ToolOutcome{Content: "edited evidence", Success: true, StateObserved: true, StateChanged: true}
	for i := range state.known {
		state.known[i] = true
	}
	var progress progressTracker
	if _, err := ctrl.observeToolRound(context.Background(), state, &progress); err != nil {
		t.Fatal(err)
	}
	if len(history.messages) != 2 {
		t.Fatalf("history messages = %d, want 2: %+v", len(history.messages), history.messages)
	}
	first, _ := history.messages[0].Content.(string)
	if strings.Contains(first, "[budget:") {
		t.Fatalf("footer should only appear on last batch call, first message: %q", first)
	}
	last, _ := history.messages[1].Content.(string)
	wantFooter := "[budget: requests 2/8 (6 left), tool_calls 2, dirty_files 1, verified: false]"
	if !strings.HasPrefix(last, "edited evidence") || !strings.Contains(last, wantFooter) {
		t.Fatalf("last message = %q, want prefix %q and footer %q", last, "edited evidence", wantFooter)
	}
}

func TestController_ObserveToolRoundUnboundedStaysQuiet(t *testing.T) {
	history := &recordingHistory{}
	ctrl := &Controller{cfg: ControllerConfig{
		Governor: New(Config{MaxToolCalls: 10}),
		History:  history,
	}}
	state := newToolRoundState([]model.ToolCall{{ID: "read", Function: model.FunctionCall{Name: "read_file", Arguments: `{}`}}})
	state.outcomes[0] = ToolOutcome{Content: "source evidence", Success: true, StateChanged: true}
	state.known[0] = true
	var progress progressTracker
	if _, err := ctrl.observeToolRound(context.Background(), state, &progress); err != nil {
		t.Fatal(err)
	}
	if len(history.messages) != 1 {
		t.Fatalf("history messages = %d, want 1", len(history.messages))
	}
	content, _ := history.messages[0].Content.(string)
	if content != "source evidence" {
		t.Fatalf("unbounded content = %q, want unadorned %q", content, "source evidence")
	}
}

func TestFormatBudgetPacingNudge_Scenarios(t *testing.T) {
	for _, tc := range []struct {
		name             string
		reqs, maxReqs    int
		changed          int
		verified, mutate bool
		wantSubstr       string
	}{
		{"small_budget_quiet", 3, 4, 0, false, true, ""},
		{"early_turn_quiet", 2, 10, 0, false, true, ""},
		{"readonly_quiet", 8, 10, 0, false, false, ""},
		{"mid_turn_stall_nudge", 6, 10, 0, false, true, ">60% of request budget used with 0 file edits"},
		{"unverified_tail_nudge", 8, 10, 2, false, true, "2 requests left with unverified edits"},
		{"verified_tail_nudge", 9, 10, 2, true, true, "edits verified with 1 requests left"},
		{"exhausted_quiet", 10, 10, 2, false, true, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := formatBudgetPacingNudge(tc.reqs, tc.maxReqs, tc.changed, tc.verified, tc.mutate)
			if tc.wantSubstr == "" && got != "" {
				t.Fatalf("formatBudgetPacingNudge() = %q, want empty", got)
			}
			if tc.wantSubstr != "" && !strings.Contains(got, tc.wantSubstr) {
				t.Fatalf("formatBudgetPacingNudge() = %q, want substring %q", got, tc.wantSubstr)
			}
		})
	}
}
