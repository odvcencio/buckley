package subagent

import (
	"context"
	"path/filepath"
	"testing"

	"m31labs.dev/buckley/pkg/agentcoord"
	"m31labs.dev/buckley/pkg/evidence"
	"m31labs.dev/buckley/pkg/runledger"
)

func TestCoordinatorClaim_ScopedByWorkspaceRoot(t *testing.T) {
	ctx := context.Background()
	evStore, err := evidence.New(filepath.Join(t.TempDir(), "ledger.db"))
	if err != nil {
		t.Fatalf("evidence.New: %v", err)
	}
	t.Cleanup(func() { _ = evStore.Close() })
	store, err := runledger.NewWithDB(evStore.DB())
	if err != nil {
		t.Fatalf("runledger.NewWithDB: %v", err)
	}

	block := make(chan struct{})
	t.Cleanup(func() { close(block) })
	runner := runnerFunc(func(ctx context.Context, _ Request, _ func(int)) (string, error) {
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-block:
			return "ok", nil
		}
	})
	mgrA := NewManager(runner, 4)
	t.Cleanup(func() { _ = mgrA.Close() })
	mgrB := NewManager(runner, 4)
	t.Cleanup(func() { _ = mgrB.Close() })

	repoA := t.TempDir()
	repoB := t.TempDir()
	coordA := NewCoordinator(mgrA, WithRunLedger(store), WithEvidence(evStore), WithWorkspaceRoot(repoA))
	coordB := NewCoordinator(mgrB, WithRunLedger(store), WithEvidence(evStore), WithWorkspaceRoot(repoB))

	if _, err := coordA.Spawn(ctx, agentcoord.TaskSpec{RunID: "run-a", ID: "task-a", ParentSessionID: "s1", Agent: "worker", Task: "claim a"}); err != nil {
		t.Fatalf("spawn run-a: %v", err)
	}
	if _, err := coordB.Spawn(ctx, agentcoord.TaskSpec{RunID: "run-b", ID: "task-b", ParentSessionID: "s2", Agent: "worker", Task: "claim b"}); err != nil {
		t.Fatalf("spawn run-b: %v", err)
	}
	if _, err := coordA.Spawn(ctx, agentcoord.TaskSpec{RunID: "run-a2", ID: "task-a2", ParentSessionID: "s3", Agent: "worker", Task: "claim a2"}); err != nil {
		t.Fatalf("spawn run-a2: %v", err)
	}

	resA, err := coordA.Claim(ctx, agentcoord.AgentClaimRequest{RunID: "run-a", Resources: []string{"types.go", "cmd"}})
	if err != nil {
		t.Fatalf("coordA.Claim: %v", err)
	}
	if len(resA.Resources) != 2 || resA.Resources[0] != "cmd" || resA.Resources[1] != "types.go" {
		t.Fatalf("expected unscoped display resources, got %#v", resA.Resources)
	}

	if _, err := coordB.Claim(ctx, agentcoord.AgentClaimRequest{RunID: "run-b", Resources: []string{"types.go", "cmd"}}); err != nil {
		t.Fatalf("coordB.Claim across repos conflicted: %v", err)
	}
	if _, err := coordA.Claim(ctx, agentcoord.AgentClaimRequest{RunID: "run-a2", Resources: []string{"cmd/sub"}}); err == nil {
		t.Fatalf("expected same-repo overlap to conflict")
	}

	if err := coordA.Release(ctx, agentcoord.AgentClaimRequest{RunID: "run-a", Resources: []string{"cmd", "types.go"}}, "done"); err != nil {
		t.Fatalf("coordA.Release: %v", err)
	}
	if _, err := coordA.Claim(ctx, agentcoord.AgentClaimRequest{RunID: "run-a2", Resources: []string{"cmd/sub"}}); err != nil {
		t.Fatalf("expected claim to succeed after Release: %v", err)
	}
}
