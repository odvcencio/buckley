package conversation

import (
	"strings"
	"testing"
)

func excerptLines(t *testing.T, summary string) []string {
	t.Helper()
	idx := strings.Index(summary, "Key turns:\n")
	if idx < 0 {
		return nil
	}
	rest := strings.TrimSpace(summary[idx+len("Key turns:\n"):])
	if rest == "" {
		return nil
	}
	return strings.Split(rest, "\n")
}

func TestBuildHeuristicSummary_RootAndLateCorrectionWithNewerAssistants(t *testing.T) {
	msgs := []Message{{Role: "user", Content: "root objective"}}
	for i := 0; i < 8; i++ {
		msgs = append(msgs, Message{Role: "assistant", Content: "newer assistant turn"})
	}
	msgs = append(msgs, Message{Role: "user", Content: "late correction"})
	summary := buildHeuristicSummary(msgs, compactionDecision{})
	lines := excerptLines(t, summary)
	if len(lines) > 6 {
		t.Fatalf("got %d excerpt lines, want <=6: %q", len(lines), summary)
	}
	if len(lines) != 6 {
		t.Fatalf("got %d excerpt lines, want 6: %q", len(lines), summary)
	}
	if !strings.Contains(summary, "root objective") {
		t.Fatalf("missing pinned root objective: %q", summary)
	}
	if !strings.Contains(summary, "late correction") {
		t.Fatalf("missing pinned late correction: %q", summary)
	}
	rootIdx := strings.Index(summary, "root objective")
	correctionIdx := strings.Index(summary, "late correction")
	if rootIdx > correctionIdx {
		t.Fatalf("excerpts not chronological, root after correction: %q", summary)
	}
	if !strings.HasPrefix(lines[0], "- user: root objective") {
		t.Fatalf("first excerpt line = %q, want pinned root", lines[0])
	}
	if !strings.HasSuffix(lines[len(lines)-1], "late correction") {
		t.Fatalf("last excerpt line = %q, want pinned correction", lines[len(lines)-1])
	}
}

func TestBuildHeuristicSummary_ChronologicalOrder(t *testing.T) {
	msgs := []Message{
		{Role: "user", Content: "turn one"},
		{Role: "assistant", Content: "turn two"},
		{Role: "assistant", Content: "turn three"},
		{Role: "user", Content: "turn four"},
	}
	summary := buildHeuristicSummary(msgs, compactionDecision{})
	lines := excerptLines(t, summary)
	want := []string{"- user: turn one", "- assistant: turn two", "- assistant: turn three", "- user: turn four"}
	if len(lines) != len(want) {
		t.Fatalf("got lines %v, want %v", lines, want)
	}
	for i := range want {
		if lines[i] != want[i] {
			t.Fatalf("line %d = %q, want %q (all: %v)", i, lines[i], want[i], lines)
		}
	}
}

func TestBuildHeuristicSummary_EmptyAndShortInputs(t *testing.T) {
	for _, msgs := range [][]Message{
		nil,
		{},
		{{Role: "user", Content: "   "}, {Role: "assistant", Content: ""}},
		{{Role: "system", Content: "ignored"}},
	} {
		summary := buildHeuristicSummary(msgs, compactionDecision{})
		if lines := excerptLines(t, summary); len(lines) != 0 {
			t.Fatalf("msgs %v: got excerpt lines %v, want none (%q)", msgs, lines, summary)
		}
	}
	short := buildHeuristicSummary([]Message{{Role: "user", Content: "hi"}}, compactionDecision{})
	lines := excerptLines(t, short)
	if len(lines) != 1 || lines[0] != "- user: hi" {
		t.Fatalf("short input lines = %v, want single user excerpt", lines)
	}
}

func TestBuildHeuristicSummary_NoDuplicates(t *testing.T) {
	msgs := []Message{{Role: "user", Content: "only user turn"}, {Role: "assistant", Content: "reply"}}
	summary := buildHeuristicSummary(msgs, compactionDecision{})
	lines := excerptLines(t, summary)
	if len(lines) != 2 {
		t.Fatalf("got %d lines, want 2: %q", len(lines), summary)
	}
	seen := map[string]bool{}
	for _, l := range lines {
		if seen[l] || strings.Count(summary, l) != 1 {
			t.Fatalf("duplicate excerpt line %q in %q", l, summary)
		}
		seen[l] = true
	}
	if strings.Count(summary, "only user turn") != 1 {
		t.Fatalf("single user turn duplicated when first==last pin: %q", summary)
	}
}

func TestBuildHeuristicSummary_AtMostSixLines(t *testing.T) {
	var msgs []Message
	for i := 0; i < 20; i++ {
		role := "assistant"
		if i%2 == 0 {
			role = "user"
		}
		msgs = append(msgs, Message{Role: role, Content: strings.Repeat("x", 500)})
	}
	summary := buildHeuristicSummary(msgs, compactionDecision{})
	lines := excerptLines(t, summary)
	if len(lines) > 6 {
		t.Fatalf("got %d lines, want <=6", len(lines))
	}
	for _, l := range lines {
		if runes := len([]rune(l)); runes > 200 {
			t.Fatalf("excerpt line too long (%d runes): %q", runes, l)
		}
	}
}
