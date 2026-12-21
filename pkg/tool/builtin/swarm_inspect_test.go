package builtin

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"m31labs.dev/buckley/pkg/agentcoord"
)

func TestListAllSwarmsAndInspectSwarm(t *testing.T) {
	root := t.TempDir()
	t.Setenv("BUCKLEY_SWARM_CONTROL_DIR", root)

	now := time.Now().UTC()
	staleDir := filepath.Join(root, "repoA", "swarm_stale")
	doneDir := filepath.Join(root, "repoB", "swarm_done")
	for _, d := range []string{staleDir, doneDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}

	writeState := func(dir string, snap SwarmStateSnapshot) {
		t.Helper()
		b, err := json.Marshal(snap)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "state.json"), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	writeState(staleDir, SwarmStateSnapshot{
		SwarmID:   "swarm_stale",
		WorkDir:   "/tmp/repoA",
		State:     "running",
		PID:       99999999,
		StartedAt: now.Add(-5 * time.Minute),
		UpdatedAt: now.Add(-1 * time.Minute),
		Workers: []swarmRecord{{
			Index: 0, ID: "w1", Model: "openai/gpt-6-luna", State: "running",
			Usage: &agentcoord.WorkerUsage{InputTokens: 100, CacheReadTokens: 80, CacheWriteTokens: 20, CostUSD: 0.01},
		}},
		Usage: agentcoord.WorkerUsage{InputTokens: 100, CacheReadTokens: 80, CacheWriteTokens: 20, CostUSD: 0.01},
	})
	writeState(doneDir, SwarmStateSnapshot{
		SwarmID:   "swarm_done",
		WorkDir:   "/tmp/repoB",
		State:     "completed",
		StartedAt: now.Add(-2 * time.Minute),
		UpdatedAt: now,
		Workers: []swarmRecord{{
			Index: 0, ID: "w_ok", Model: "openai/gpt-6-luna", State: "completed", Promoted: true,
			Usage: &agentcoord.WorkerUsage{InputTokens: 200, CacheReadTokens: 150, CacheWriteTokens: 50, CostUSD: 0.02},
		}},
		Usage: agentcoord.WorkerUsage{InputTokens: 200, CacheReadTokens: 150, CacheWriteTokens: 50, CostUSD: 0.02},
	})

	eventLine := `{"timestamp":"2026-12-21T10:00:00Z","swarm_id":"swarm_done","type":"worker_done","worker_id":"w_ok","message":"promoted"}` + "\n"
	if err := os.WriteFile(filepath.Join(doneDir, "events.jsonl"), []byte(eventLine), 0o600); err != nil {
		t.Fatal(err)
	}

	list, err := ListAllSwarms(10)
	if err != nil {
		t.Fatalf("ListAllSwarms: %v", err)
	}
	if len(list) != 2 {
		t.Fatalf("expected 2 swarms, got %d", len(list))
	}
	if list[0].SwarmID != "swarm_stale" || list[0].State != "stale" {
		t.Fatalf("expected stale swarm first with state=stale, got %+v", list[0])
	}

	detail, err := InspectSwarm(doneDir)
	if err != nil {
		t.Fatalf("InspectSwarm: %v", err)
	}
	if detail.CacheHitRate != 0.75 {
		t.Fatalf("CacheHitRate = %v, want 0.75", detail.CacheHitRate)
	}
	if detail.TotalCostUSD != 0.02 {
		t.Fatalf("TotalCostUSD = %v, want 0.02", detail.TotalCostUSD)
	}
	if len(detail.Events) != 1 || detail.Events[0].WorkerID != "w_ok" {
		t.Fatalf("unexpected events: %+v", detail.Events)
	}
}

func TestSwarmController_ResolveFault(t *testing.T) {
	ctrl := &swarmController{
		swarmID: "sw_fault_test",
		workers: []swarmWorker{
			{id: "w1", resources: []string{"pkg/a.go"}},
			{id: "w2", resources: []string{"pkg/b.go"}},
		},
		records:       make([]swarmRecord, 2),
		done:          make([]bool, 2),
		launched:      make([]bool, 2),
		pausedByFault: map[int]string{1: "w1"},
		faults:        []SwarmFaultDigest{{WorkerID: "w1", Kind: "scope_fault", Reason: "needs extra file", RequestedResources: []string{"pkg/c.go"}, PausedDependents: []string{"w2"}}},
	}

	// Reject traversal paths.
	if _, err := ctrl.ResolveFault(t.Context(), SwarmFaultResolveRequest{
		WorkerID:         "w1",
		ApproveResources: []string{"../escape.go"},
		ResumeDependents: true,
	}); err == nil {
		t.Fatal("expected traversal path to be rejected")
	}

	res, err := ctrl.ResolveFault(t.Context(), SwarmFaultResolveRequest{
		WorkerID:         "w1",
		ApproveResources: []string{"pkg/c.go"},
		ResumeDependents: true,
	})
	if err != nil {
		t.Fatalf("ResolveFault: %v", err)
	}
	if !res.Success || len(res.Added) != 1 || res.Added[0] != "pkg/c.go" {
		t.Fatalf("unexpected result: %+v", res)
	}
	if len(ctrl.pausedByFault) != 0 {
		t.Fatalf("pausedByFault not cleared: %+v", ctrl.pausedByFault)
	}
	if len(ctrl.faults) != 0 {
		t.Fatalf("faults not cleared: %+v", ctrl.faults)
	}
	if len(ctrl.pending) != 1 || ctrl.pending[0] != 1 {
		t.Fatalf("expected dependent w2 (idx 1) re-enqueued, got %+v", ctrl.pending)
	}
}
