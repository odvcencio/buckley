package builtin

import (
	"fmt"
	"math"
	"slices"
	"strings"
	"time"
)

func swarmIntParam(value any, name string) (int, bool, error) {
	if value == nil {
		return 0, false, nil
	}
	f, ok := value.(float64)
	if !ok || math.IsNaN(f) || math.IsInf(f, 0) || f != math.Trunc(f) {
		return 0, true, fmt.Errorf("%s must be an integer", name)
	}
	if f < 0 || f >= float64(math.MaxInt) {
		return 0, true, fmt.Errorf("%s must be a non-negative integer", name)
	}
	return int(f), true, nil
}

func swarmIntValue(value any, name string) (int, bool, error) {
	switch v := value.(type) {
	case int:
		return v, true, nil
	case int64:
		return int(v), true, nil
	case float64:
		return swarmIntParam(v, name)
	default:
		return 0, value != nil, fmt.Errorf("%s must be an integer", name)
	}
}

func swarmFloatValue(value any, name string) (float64, error) {
	var f float64
	switch v := value.(type) {
	case int:
		f = float64(v)
	case int64:
		f = float64(v)
	case float64:
		f = v
	default:
		return 0, fmt.Errorf("%s must be a finite non-negative number", name)
	}
	if math.IsNaN(f) || math.IsInf(f, 0) || f < 0 {
		return 0, fmt.Errorf("%s must be a finite non-negative number", name)
	}
	return f, nil
}

// commitVerifyTimeout returns the budget for final or incremental overlay verification.
func commitVerifyTimeout(verifyTimeoutSeconds float64, stagedCount int) time.Duration {
	if verifyTimeoutSeconds > 0 && !math.IsNaN(verifyTimeoutSeconds) && !math.IsInf(verifyTimeoutSeconds, 0) {
		return time.Duration(verifyTimeoutSeconds * float64(time.Second))
	}
	d := time.Duration(max(stagedCount, 0)) * 30 * time.Second
	if d < 3*time.Minute {
		return 3 * time.Minute
	}
	if d > 10*time.Minute {
		return 10 * time.Minute
	}
	return d
}

func swarmStringSlice(value any, name string) ([]string, error) {
	if value == nil {
		return nil, nil
	}
	if strs, ok := value.([]string); ok {
		return slices.Clone(strs), nil
	}
	arr, ok := value.([]any)
	if !ok {
		return nil, fmt.Errorf("%s must be an array of strings", name)
	}
	out := make([]string, 0, len(arr))
	for _, item := range arr {
		s, ok := item.(string)
		if !ok {
			return nil, fmt.Errorf("%s must be an array of strings", name)
		}
		out = append(out, s)
	}
	return out, nil
}

type swarmDefaults struct {
	model                string
	effort               string
	profile              string
	verificationCommand  string
	strategy             string
	tournamentN          int
	tournamentModels     []string
	verifyMode           string
	turnWindow           int
	contextFoldToolCalls *int
	onScopeFault         string
	autoContext          *bool
}

func isAutoContinueEligibleError(errText string) bool {
	lower := strings.ToLower(strings.TrimSpace(errText))
	if lower == "" {
		return false
	}
	return strings.Contains(lower, "tool_call_limit") ||
		strings.Contains(lower, "model_request_limit") ||
		strings.Contains(lower, "tool loop reached") ||
		strings.Contains(lower, "harness limit")
}

func formatPartialContinuationFeedback(attempt, maxContinuations int, errText string, partialFiles []string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Automatic fresh-context continuation (%d/%d) after budget stop.\n", attempt, maxContinuations)
	if msg := strings.TrimSpace(errText); msg != "" {
		fmt.Fprintf(&b, "Previous stop reason: %s\n", msg)
	}
	if len(partialFiles) > 0 {
		fmt.Fprintf(&b, "Your overlay is pre-seeded with your previous partial edits: %s\n", strings.Join(partialFiles, ", "))
	}
	b.WriteString("Do not re-read unchanged files from scratch. Inspect only what remains, complete any missing tests/edits, run verification, and finish.")
	return b.String()
}
