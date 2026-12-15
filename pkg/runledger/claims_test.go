package runledger

import (
	"context"
	"strings"
	"testing"
	"time"

	"m31labs.dev/buckley/pkg/agentcoord"
)

func TestSQLiteStore_ClaimsRejectPrefixOverlapAndRelease(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()
	first, err := store.StartRun(ctx, AgentRun{RunID: "run-first", SessionID: "claims"})
	if err != nil {
		t.Fatalf("start first run: %v", err)
	}
	second, err := store.StartRun(ctx, AgentRun{RunID: "run-second", SessionID: "claims"})
	if err != nil {
		t.Fatalf("start second run: %v", err)
	}
	claims, err := store.AcquireClaims(ctx, first.RunID, []string{"pkg", "pkg"})
	if err != nil {
		t.Fatalf("AcquireClaims first: %v", err)
	}
	if len(claims) != 1 || claims[0].Resource != "pkg" || claims[0].RunID != first.RunID {
		t.Fatalf("first claims = %+v", claims)
	}
	if _, err := store.AcquireClaims(ctx, second.RunID, []string{"pkg/subagent"}); err == nil || !strings.Contains(err.Error(), "workspace claim conflict") {
		t.Fatalf("prefix conflict error = %v", err)
	}
	if err := store.ReleaseClaims(ctx, first.RunID, nil, "parent complete"); err != nil {
		t.Fatalf("ReleaseClaims: %v", err)
	}
	claims, err = store.AcquireClaims(ctx, second.RunID, []string{"pkg/subagent"})
	if err != nil {
		t.Fatalf("AcquireClaims after release: %v", err)
	}
	if len(claims) != 1 || claims[0].Resource != "pkg/subagent" {
		t.Fatalf("second claims = %+v", claims)
	}
	all, err := store.ListClaims(ctx, ClaimQuery{IncludeReleased: true})
	if err != nil {
		t.Fatalf("ListClaims: %v", err)
	}
	if len(all) != 2 || all[0].ReleasedAt == nil || all[0].ReleaseReason != "parent complete" {
		t.Fatalf("all claims = %+v", all)
	}
}

func TestSQLiteStore_ClaimsWorkspaceRootConflictsWithAnyPath(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()
	if _, err := store.StartRun(ctx, AgentRun{RunID: "run-root", SessionID: "claims"}); err != nil {
		t.Fatalf("start root run: %v", err)
	}
	if _, err := store.StartRun(ctx, AgentRun{RunID: "run-child", SessionID: "claims"}); err != nil {
		t.Fatalf("start child run: %v", err)
	}
	if _, err := store.AcquireClaims(ctx, "run-root", []string{"."}); err != nil {
		t.Fatalf("acquire root: %v", err)
	}
	if _, err := store.AcquireClaims(ctx, "run-child", []string{"pkg/tool"}); err == nil {
		t.Fatal("expected workspace root conflict")
	}
}

func claimTestAttach(t *testing.T, store *SQLiteStore, sessionID, runID string) agentcoord.AttachmentLease {
	t.Helper()
	lease, err := store.Attach(context.Background(), agentcoord.AttachmentRequest{
		SessionID: sessionID, RunID: runID, LeaseDuration: time.Hour,
	})
	if err != nil {
		t.Fatalf("attach %s: %v", runID, err)
	}
	return lease
}

func claimTestReaped(t *testing.T, store *SQLiteStore, runID string) {
	t.Helper()
	all, err := store.ListClaims(context.Background(), ClaimQuery{RunID: runID, IncludeReleased: true})
	if err != nil {
		t.Fatalf("list claims: %v", err)
	}
	if len(all) != 1 || all[0].ReleasedAt == nil || all[0].ReleaseReason != "stale expired/terminal run auto-reap" {
		t.Fatalf("expected auto-reaped claim for %s, got %+v", runID, all)
	}
}

func TestSQLiteStore_ClaimsReapExpiredLease(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()
	if _, err := store.StartRun(ctx, AgentRun{RunID: "run-expired", SessionID: "claims-reap"}); err != nil {
		t.Fatalf("start expired run: %v", err)
	}
	if _, err := store.StartRun(ctx, AgentRun{RunID: "run-reaper", SessionID: "claims-reap"}); err != nil {
		t.Fatalf("start reaper run: %v", err)
	}
	claimTestAttach(t, store, "claims-reap", "run-expired")
	if _, err := store.AcquireClaims(ctx, "run-expired", []string{"pkg"}); err != nil {
		t.Fatalf("acquire expired: %v", err)
	}
	if _, err := store.db.ExecContext(ctx, `UPDATE agent_run_attempts SET lease_expires_at = ? WHERE run_id = ?`, sqliteTimestamp(time.Now().UTC().Add(-time.Hour)), "run-expired"); err != nil {
		t.Fatalf("expire lease: %v", err)
	}
	if _, err := store.AcquireClaims(ctx, "run-reaper", []string{"pkg/tool"}); err != nil {
		t.Fatalf("acquire after expired lease reap: %v", err)
	}
	claimTestReaped(t, store, "run-expired")
}

func TestSQLiteStore_ClaimsUnexpiredLeaseStillConflicts(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()
	if _, err := store.StartRun(ctx, AgentRun{RunID: "run-live", SessionID: "claims-live"}); err != nil {
		t.Fatalf("start live run: %v", err)
	}
	if _, err := store.StartRun(ctx, AgentRun{RunID: "run-other", SessionID: "claims-live"}); err != nil {
		t.Fatalf("start other run: %v", err)
	}
	claimTestAttach(t, store, "claims-live", "run-live")
	if _, err := store.AcquireClaims(ctx, "run-live", []string{"pkg"}); err != nil {
		t.Fatalf("acquire live: %v", err)
	}
	if _, err := store.AcquireClaims(ctx, "run-other", []string{"pkg/tool"}); err == nil || !strings.Contains(err.Error(), "workspace claim conflict") {
		t.Fatalf("expected conflict for unexpired lease, got %v", err)
	}
	all, err := store.ListClaims(ctx, ClaimQuery{RunID: "run-live"})
	if err != nil || len(all) != 1 || all[0].ReleasedAt != nil {
		t.Fatalf("live claim was reaped: %+v, %v", all, err)
	}
}

func TestSQLiteStore_ClaimsReapTerminalRun(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(t *testing.T, store *SQLiteStore)
	}{
		{
			name: "failed status and ended_at",
			mutate: func(t *testing.T, store *SQLiteStore) {
				t.Helper()
				if err := store.EndRun(context.Background(), "run-terminal", "failed", time.Now().UTC(), nil); err != nil {
					t.Fatalf("end terminal run: %v", err)
				}
			},
		},
		{
			name: "failed status only",
			mutate: func(t *testing.T, store *SQLiteStore) {
				t.Helper()
				if _, err := store.db.ExecContext(context.Background(), `UPDATE agent_runs SET status = 'failed' WHERE run_id = ?`, "run-terminal"); err != nil {
					t.Fatalf("fail terminal run: %v", err)
				}
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := newTestStore(t)
			ctx := context.Background()
			if _, err := store.StartRun(ctx, AgentRun{RunID: "run-terminal", SessionID: "claims-terminal"}); err != nil {
				t.Fatalf("start terminal run: %v", err)
			}
			if _, err := store.StartRun(ctx, AgentRun{RunID: "run-next", SessionID: "claims-terminal"}); err != nil {
				t.Fatalf("start next run: %v", err)
			}
			if _, err := store.AcquireClaims(ctx, "run-terminal", []string{"pkg"}); err != nil {
				t.Fatalf("acquire terminal: %v", err)
			}
			tc.mutate(t, store)
			if _, err := store.AcquireClaims(ctx, "run-next", []string{"pkg/tool"}); err != nil {
				t.Fatalf("acquire after terminal reap: %v", err)
			}
			claimTestReaped(t, store, "run-terminal")
		})
	}
}

func TestSQLiteStore_ClaimsLeaselessRunStillConflicts(t *testing.T) {
	store := newTestStore(t)
	ctx := context.Background()
	if _, err := store.StartRun(ctx, AgentRun{RunID: "run-leaseless", SessionID: "claims-leaseless"}); err != nil {
		t.Fatalf("start leaseless run: %v", err)
	}
	if _, err := store.StartRun(ctx, AgentRun{RunID: "run-blocked", SessionID: "claims-leaseless"}); err != nil {
		t.Fatalf("start blocked run: %v", err)
	}
	if _, err := store.AcquireClaims(ctx, "run-leaseless", []string{"pkg"}); err != nil {
		t.Fatalf("acquire leaseless: %v", err)
	}
	if _, err := store.AcquireClaims(ctx, "run-blocked", []string{"pkg/tool"}); err == nil || !strings.Contains(err.Error(), "workspace claim conflict") {
		t.Fatalf("expected conflict for lease-less run, got %v", err)
	}
}
