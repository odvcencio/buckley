package runledger

import (
	"context"
	"path/filepath"
	"testing"
)

func TestSQLiteStore_ReleaseScopedClaimsEmptyResourcesStaysInScope(t *testing.T) {
	ctx := context.Background()
	store, err := New(filepath.Join(t.TempDir(), "claims.db"))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer store.Close()

	const runID = "run-scoped"
	if _, err := store.StartRun(ctx, AgentRun{RunID: runID, SessionID: "sess-scoped"}); err != nil {
		t.Fatalf("StartRun: %v", err)
	}
	scopeA := filepath.Join(t.TempDir(), "repo-a")
	scopeB := filepath.Join(t.TempDir(), "repo-b")
	if _, err := store.AcquireScopedClaims(ctx, runID, scopeA, []string{"pkg/a.go"}); err != nil {
		t.Fatalf("AcquireScopedClaims scopeA: %v", err)
	}
	if _, err := store.AcquireScopedClaims(ctx, runID, scopeB, []string{"pkg/b.go"}); err != nil {
		t.Fatalf("AcquireScopedClaims scopeB: %v", err)
	}
	if err := store.ReleaseScopedClaims(ctx, runID, scopeA, nil, "scope-a-done"); err != nil {
		t.Fatalf("ReleaseScopedClaims scopeA: %v", err)
	}
	active, err := store.ListClaims(ctx, ClaimQuery{RunID: runID})
	if err != nil {
		t.Fatalf("ListClaims: %v", err)
	}
	if len(active) != 1 || active[0].Resource != "pkg/b.go" {
		t.Fatalf("expected only scopeB claim to remain active, got %+v", active)
	}
}
