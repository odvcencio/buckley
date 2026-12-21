package builtin

import (
	"strings"
	"testing"
	"time"
)

func TestSwarmAutoContinue_EligibleErrors(t *testing.T) {
	cases := []struct {
		errText string
		want    bool
	}{
		{"inproc worker incomplete (tool_call_limit): tool loop reached the 28-call harness limit", true},
		{"model_request_limit exceeded", true},
		{"tool loop reached the 32-call harness limit", true},
		{"syntax error in file.go", false},
		{"", false},
	}
	for _, tc := range cases {
		if got := isAutoContinueEligibleError(tc.errText); got != tc.want {
			t.Errorf("isAutoContinueEligibleError(%q) = %v, want %v", tc.errText, got, tc.want)
		}
	}
}

func TestSwarmAutoContinue_FormatPartialContinuationFeedback(t *testing.T) {
	got := formatPartialContinuationFeedback(1, 2, "tool_call_limit", []string{"pkg/a.go", "pkg/a_test.go"})
	for _, want := range []string{"(1/2)", "tool_call_limit", "pkg/a.go", "pkg/a_test.go", "Do not re-read unchanged files"} {
		if !strings.Contains(got, want) {
			t.Fatalf("feedback missing %q:\n%s", want, got)
		}
	}
}

func TestSwarmParams_CommitVerifyTimeout(t *testing.T) {
	if got := commitVerifyTimeout(90, 2); got != 90*time.Second {
		t.Fatalf("explicit override = %v, want 90s", got)
	}
	if got := commitVerifyTimeout(0, 1); got != 3*time.Minute {
		t.Fatalf("floor = %v, want 3m", got)
	}
	if got := commitVerifyTimeout(0, 30); got != 10*time.Minute {
		t.Fatalf("cap = %v, want 10m", got)
	}
}
