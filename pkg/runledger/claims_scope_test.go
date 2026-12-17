package runledger

import (
	"context"
	"path/filepath"
	"testing"
)

func TestAcquireScopedClaims_IsolatesAcrossRepositories(t *testing.T) {
	ctx := context.Background()
	store := newTestStore(t)

	repoA := t.TempDir()
	repoB := t.TempDir()

	if _, err := store.StartRun(ctx, AgentRun{RunID: "run-eusocia", SessionID: "s1"}); err != nil {
		t.Fatalf("start run-eusocia: %v", err)
	}
	if _, err := store.StartRun(ctx, AgentRun{RunID: "run-cells", SessionID: "s2"}); err != nil {
		t.Fatalf("start run-cells: %v", err)
	}
	if _, err := store.StartRun(ctx, AgentRun{RunID: "run-eusocia-2", SessionID: "s3"}); err != nil {
		t.Fatalf("start run-eusocia-2: %v", err)
	}

	raw := []string{"types.go", "cmd"}
	claimsA, err := store.AcquireScopedClaims(ctx, "run-eusocia", repoA, raw)
	if err != nil {
		t.Fatalf("AcquireScopedClaims repoA: %v", err)
	}
	if raw[0] != "types.go" || raw[1] != "cmd" {
		t.Fatalf("caller slice mutated: %#v", raw)
	}
	if len(claimsA) != 2 || claimsA[0].Resource != "cmd" || claimsA[1].Resource != "types.go" {
		t.Fatalf("unexpected repoA claims: %+v", claimsA)
	}

	// Same relative paths in a separate repository MUST succeed concurrently.
	claimsB, err := store.AcquireScopedClaims(ctx, "run-cells", repoB, []string{"types.go", "cmd"})
	if err != nil {
		t.Fatalf("AcquireScopedClaims repoB failed across repos: %v", err)
	}
	if len(claimsB) != 2 {
		t.Fatalf("expected 2 repoB claims, got %+v", claimsB)
	}

	// Same repository overlap (including symlink/relative path aliases and "." root claim) MUST conflict.
	if _, err := store.AcquireScopedClaims(ctx, "run-eusocia-2", repoA, []string{"."}); err == nil {
		t.Fatalf("expected same-repo root '.' claim to conflict with active repoA claims")
	}
	if _, err := store.AcquireScopedClaims(ctx, "run-eusocia-2", filepath.Join(repoA, "."), []string{"cmd/main.go"}); err == nil {
		t.Fatalf("expected same-repo subpath claim to conflict with repoA 'cmd'")
	}

	// Querying by scope returns only that repo's claims cleanly unscoped.
	listedA, err := store.ListClaims(ctx, ClaimQuery{Scope: repoA})
	if err != nil {
		t.Fatalf("ListClaims(repoA): %v", err)
	}
	if len(listedA) != 2 || listedA[0].RunID != "run-eusocia" {
		t.Fatalf("unexpected ListClaims(repoA): %+v", listedA)
	}

	// Unscoped "." must NOT collide with scoped claims.
	if _, err := store.StartRun(ctx, AgentRun{RunID: "run-unscoped", SessionID: "s4"}); err != nil {
		t.Fatalf("start run-unscoped: %v", err)
	}
	if _, err := store.AcquireClaims(ctx, "run-unscoped", []string{"."}); err != nil {
		t.Fatalf("unscoped AcquireClaims collided with scoped repo claims: %v", err)
	}

	// Releasing scoped resources frees only that scope.
	if err := store.ReleaseScopedClaims(ctx, "run-eusocia", repoA, []string{"cmd", "types.go"}, "done"); err != nil {
		t.Fatalf("ReleaseScopedClaims: %v", err)
	}
	if _, err := store.AcquireScopedClaims(ctx, "run-eusocia-2", repoA, []string{"cmd/main.go"}); err != nil {
		t.Fatalf("expected repoA to be claimable after release: %v", err)
	}
}
