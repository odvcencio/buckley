package model

import (
	"strings"
	"testing"
)

func TestReasoningIsSplitPerTokenCountsLinesWithoutChangingThresholds(t *testing.T) {
	tests := []struct {
		name string
		text string
		want bool
	}{
		{name: "empty first and last", text: "\na\nb\nc\nd\ne\nf\ng\nh\n", want: false},
		{name: "empty threshold below", text: strings.Repeat("a\n", 8) + strings.Repeat("\n", 4) + "a", want: false},
		{name: "empty threshold met", text: strings.Repeat("a\n", 8) + strings.Repeat("\n", 5) + "a", want: true},
		{name: "unicode rune length at limit", text: strings.Repeat("界\n", 8) + strings.Repeat("\n", 8), want: true},
		{name: "unicode rune length over limit", text: strings.Repeat(strings.Repeat("界", 17)+"\n", 8) + strings.Repeat("\n", 8), want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := reasoningIsSplitPerToken(tt.text); got != tt.want {
				t.Fatalf("reasoningIsSplitPerToken() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestFilterToolCallTokensAdjacentAndNestedMarkers(t *testing.T) {
	input := "before" + toolCallBegin + toolCallArgBegin + toolCallEnd + "after <|<|tool_call_begin|>"
	got := FilterToolCallTokens(input)
	if got != "beforeafter" {
		t.Fatalf("FilterToolCallTokens() = %q, want %q", got, "beforeafter")
	}
}

func TestFilterToolCallTokensRemovesKnownMarkersTogether(t *testing.T) {
	input := "before" + toolCallSectionBegin + "functions.lookup:0" + toolCallSectionEnd + "after"
	if got := FilterToolCallTokens(input); got != "beforeafter" {
		t.Fatalf("FilterToolCallTokens() = %q, want %q", got, "beforeafter")
	}
}

func FuzzFilterToolCallTokens(f *testing.F) {
	for _, seed := range []string{
		toolCallBegin + toolCallEnd,
		"<|<|tool_call_begin|>|>",
		"<|tool_" + toolCallSectionBegin + "call_begin|>",
		toolCallSectionBegin + toolCallBegin + toolCallEnd + toolCallSectionEnd,
		"ordinary content",
	} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, input string) {
		want := input
		for _, token := range [...]string{toolCallSectionBegin, toolCallSectionEnd, toolCallBegin, toolCallEnd, toolCallArgBegin} {
			want = strings.ReplaceAll(want, token, "")
		}
		if got := stripToolCallMarkers(input); got != want {
			t.Fatalf("markers = %q, want %q", got, want)
		}
	})
}
