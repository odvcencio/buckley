package builtin

import (
	"context"
	"testing"

	"m31labs.dev/buckley/pkg/overlay"
)

func TestSwarmVerifyTrainSetCellIsolation(t *testing.T) {
	allowlist := []string{"example.com"}
	opts := overlay.CellSessionOptions{GatewaySocket: "/tmp/gateway.sock", Allowlist: allowlist}
	calls := 0
	train := &swarmVerifyTrain{
		execCombined: func(_ context.Context, cmd string, changes []overlay.FileChange) (string, int, error) {
			calls++
			if cmd != "go test ./..." {
				t.Errorf("command = %q, want go test ./...", cmd)
			}
			if len(changes) != 0 {
				t.Errorf("changes = %v, want none", changes)
			}
			return "ok", 0, nil
		},
	}

	train.SetCellIsolation(true, opts)
	allowlist[0] = "mutated.example"
	train.mu.Lock()
	if !train.useCells {
		t.Error("cell isolation was not enabled")
	}
	if train.cellOpts.GatewaySocket != "/tmp/gateway.sock" || len(train.cellOpts.Allowlist) != 1 || train.cellOpts.Allowlist[0] != "example.com" {
		t.Errorf("stored cell options = %#v, want original options", train.cellOpts)
	}
	train.mu.Unlock()

	for _, enabled := range []bool{true, false} {
		train.SetCellIsolation(enabled, overlay.CellSessionOptions{})
		out, code, err := train.runCombined(context.Background(), "go test ./...", nil)
		if err != nil || code != 0 || out != "ok" {
			t.Errorf("runCombined(enabled=%v) = (%q, %d, %v), want (ok, 0, nil)", enabled, out, code, err)
		}
	}
	if calls != 2 {
		t.Errorf("execCombined calls = %d, want 2", calls)
	}
}
