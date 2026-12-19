package builtin

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestSwarmWorkerDefaultTimeout(t *testing.T) {
	worker, err := parseSwarmWorker(map[string]any{
		"initial_task": "task",
		"model":        "model",
	}, 0, 0, swarmDefaults{})
	if err != nil {
		t.Fatal(err)
	}
	if worker.timeoutSeconds != 1800 {
		t.Fatalf("timeoutSeconds = %d, want 1800", worker.timeoutSeconds)
	}
}

func TestSwarmWorkerDefaultTimeoutErrorMessage(t *testing.T) {
	err := swarmWorkerTimeoutError(defaultSwarmTimeoutSeconds)
	if err == nil {
		t.Fatal("swarmWorkerTimeoutError() = nil, want error")
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("swarmWorkerTimeoutError() = %v, want it to wrap context.DeadlineExceeded", err)
	}

	message := err.Error()
	for _, want := range []string{
		"1800 seconds",
		"timeout",
		"set `timeout` on the swarm or worker in the .eus file",
		"`timeout_seconds` in swarm JSON",
	} {
		if !strings.Contains(message, want) {
			t.Errorf("timeout error %q does not contain %q", message, want)
		}
	}
}

func TestSwarmWorkerDefaultTimeoutExplicitOverrides(t *testing.T) {
	tests := []struct {
		name          string
		groupTimeout  int
		workerTimeout any
		want          int
	}{
		{name: "worker timeout", workerTimeout: 240, want: 240},
		{name: "group timeout", groupTimeout: 300, want: 300},
		{name: "worker timeout clamped to group", groupTimeout: 300, workerTimeout: 600, want: 300},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			raw := map[string]any{"initial_task": "task", "model": "model"}
			if tt.workerTimeout != nil {
				raw["timeout_seconds"] = tt.workerTimeout
			}
			worker, err := parseSwarmWorker(raw, 0, tt.groupTimeout, swarmDefaults{})
			if err != nil {
				t.Fatal(err)
			}
			if worker.timeoutSeconds != tt.want {
				t.Fatalf("timeoutSeconds = %d, want %d", worker.timeoutSeconds, tt.want)
			}
		})
	}
}
