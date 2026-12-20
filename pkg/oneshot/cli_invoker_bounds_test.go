package oneshot

import (
	"context"
	"strings"
	"testing"
)

func TestRunCLICommandWithLimit_BoundsStdoutAndStderr(t *testing.T) {
	ctx := context.Background()

	// Oversized stdout returns error and caps captured bytes.
	res, err := runCLICommandWithLimit(ctx, CLICommand{
		Name: "sh",
		Args: []string{"-c", "printf '%0.sA' $(seq 1 200)"},
	}, 64)
	if err == nil || !strings.Contains(err.Error(), "stdout exceeded") {
		t.Fatalf("expected stdout exceeded error, got err=%v", err)
	}
	if len(res.Stdout) != 64 {
		t.Fatalf("stdout len = %d, want 64", len(res.Stdout))
	}

	// Oversized stderr is capped without failing when exit code is 0.
	res, err = runCLICommandWithLimit(ctx, CLICommand{
		Name: "sh",
		Args: []string{"-c", "printf '%0.sB' $(seq 1 200) >&2"},
	}, 32)
	if err != nil {
		t.Fatalf("unexpected error for oversized stderr: %v", err)
	}
	if len(res.Stderr) != 32 {
		t.Fatalf("stderr len = %d, want 32", len(res.Stderr))
	}
}
