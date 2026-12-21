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
