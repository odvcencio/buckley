package overlay

import (
	"context"
	"strings"
	"testing"

	"github.com/odvcencio/cells"
)

func TestProbeCellCapabilities(t *testing.T) {
	caps, err := ProbeCellCapabilities(context.Background(), t.TempDir())
	if err != nil {
		t.Fatalf("ProbeCellCapabilities: %v", err)
	}
	if strings.TrimSpace(caps.Backend) == "" {
		t.Fatalf("expected non-empty backend, got %+v", caps)
	}
	if strings.TrimSpace(caps.TrustBoundary) == "" {
		t.Fatalf("expected non-empty trust_boundary, got %+v", caps)
	}
}

func TestPrepareCellSessionWithOptions_TierDedicatedVMFailsClosed(t *testing.T) {
	dir := t.TempDir()
	caps, err := ProbeCellCapabilities(context.Background(), dir)
	if err != nil {
		t.Fatalf("ProbeCellCapabilities: %v", err)
	}
	if caps.MaxTier >= uint8(cells.TierDedicatedVM) {
		t.Skip("host provides Tier-2 dedicated VM isolation")
	}

	sess, err := PrepareCellSessionWithOptions(dir, nil, nil, CellSessionOptions{
		MinimumTier: cells.TierDedicatedVM,
	})
	if sess != nil {
		_ = sess.Close()
		t.Fatal("expected Tier-2 VM request to fail closed when VM backend is unavailable")
	}
	if err == nil {
		t.Fatal("expected error for unavailable Tier-2 hardware VM isolation")
	}
	msg := err.Error()
	for _, want := range []string{"Tier-2 hardware VM", "CELLS_VM_HYPERVISOR", "CELLS_VZ_HELPER"} {
		if !strings.Contains(msg, want) {
			t.Errorf("error %q missing %q", msg, want)
		}
	}
}
