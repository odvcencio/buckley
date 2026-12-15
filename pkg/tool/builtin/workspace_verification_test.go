package builtin

import (
	"fmt"
	"strings"
	"testing"
)

func TestCompactVerificationOutput_Scenarios(t *testing.T) {
	var b strings.Builder
	for i := 0; i < 60; i++ {
		fmt.Fprintf(&b, "=== RUN   TestPass%02d\n--- PASS: TestPass%02d (0.00s)\n", i, i)
	}
	b.WriteString("=== RUN   TestBroken\n    widget_test.go:42: expected 7, got 3\n--- FAIL: TestBroken (0.01s)\nFAIL\tm31labs.dev/demo\t0.120s\n")
	noisyStdout := b.String()

	res := &Result{
		Success: false,
		Data:    map[string]any{"stdout": noisyStdout},
		DisplayData: map[string]any{
			"stdout": noisyStdout,
		},
	}
	compactVerificationOutput(res)
	got, _ := res.Data["stdout"].(string)
	if !strings.Contains(got, "[... 120 passing test lines omitted ...]") {
		t.Fatalf("expected omitted passing block summary, got:\n%s", got)
	}
	for _, keep := range []string{"=== RUN   TestBroken", "widget_test.go:42: expected 7, got 3", "--- FAIL: TestBroken", "FAIL\tm31labs.dev/demo"} {
		if !strings.Contains(got, keep) {
			t.Fatalf("compacted output dropped failure line %q:\n%s", keep, got)
		}
	}
	if res.DisplayData["stdout"] != got {
		t.Fatalf("DisplayData stdout not synced")
	}

	// Passing runs and short failures stay untouched.
	okRes := &Result{Success: true, Data: map[string]any{"stdout": noisyStdout}}
	compactVerificationOutput(okRes)
	if okRes.Data["stdout"] != noisyStdout {
		t.Fatalf("passing verification stdout should remain unchanged")
	}
	shortFail := &Result{Success: false, Data: map[string]any{"stdout": "=== RUN   TestOne\n--- FAIL: TestOne\n"}}
	compactVerificationOutput(shortFail)
	if shortFail.Data["stdout"] != "=== RUN   TestOne\n--- FAIL: TestOne\n" {
		t.Fatalf("short failing stdout should remain unchanged")
	}
}
