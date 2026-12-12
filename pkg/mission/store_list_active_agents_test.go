package mission

import (
	"testing"
	"time"

	"m31labs.dev/buckley/pkg/storage"
)

func TestStore_ListActiveAgents_SingleQueryTieBreakCutoffCounts(t *testing.T) {
	missionStore, store := setupTestStore(t)
	defer store.Close()
	store.DB().SetMaxOpenConns(1)

	session := &storage.Session{ID: "session-list-active-single", CreatedAt: time.Now(), LastActive: time.Now(), Status: storage.SessionStatusActive}
	if err := store.CreateSession(session); err != nil {
		t.Fatalf("create session: %v", err)
	}
	base := time.Now().Add(-time.Minute)
	old := time.Now().Add(-2 * time.Hour)
	activities := []*AgentActivity{
		{AgentID: "agent-b", SessionID: session.ID, AgentType: "builder", Action: "b-first", Status: "working", Timestamp: base},
		{AgentID: "agent-a", SessionID: session.ID, AgentType: "reviewer", Action: "a-first", Status: "working", Timestamp: base},
		{AgentID: "agent-a", SessionID: session.ID, AgentType: "reviewer", Action: "a-latest", Status: "idle", Timestamp: base},
		{AgentID: "agent-old", SessionID: session.ID, AgentType: "builder", Action: "old", Status: "working", Timestamp: old},
	}
	for _, activity := range activities {
		if err := missionStore.RecordAgentActivity(activity); err != nil {
			t.Fatalf("record activity for %s: %v", activity.AgentID, err)
		}
	}
	for _, change := range []*PendingChange{
		{ID: "pc-a-pending", AgentID: "agent-a", SessionID: session.ID, FilePath: "a.go", Diff: "diff", Status: "pending", CreatedAt: base},
		{ID: "pc-a-approved", AgentID: "agent-a", SessionID: session.ID, FilePath: "b.go", Diff: "diff", Status: "approved", CreatedAt: base},
		{ID: "pc-b-pending", AgentID: "agent-b", SessionID: session.ID, FilePath: "c.go", Diff: "diff", Status: "pending", CreatedAt: base},
	} {
		if err := missionStore.CreatePendingChange(change); err != nil {
			t.Fatalf("create pending change %s: %v", change.ID, err)
		}
	}

	statuses, err := missionStore.ListActiveAgents(time.Hour)
	if err != nil {
		t.Fatalf("list active agents: %v", err)
	}
	if len(statuses) != 2 {
		t.Fatalf("expected 2 active agents (cutoff excludes agent-old), got %d: %+v", len(statuses), statuses)
	}
	// Equal timestamps: latest activity id wins, so agent-a (recorded after agent-b at same base) sorts first.
	if statuses[0].AgentID != "agent-a" || statuses[1].AgentID != "agent-b" {
		t.Fatalf("unexpected order: %s, %s", statuses[0].AgentID, statuses[1].AgentID)
	}
	if statuses[0].CurrentAction != "a-latest" || statuses[0].Status != "idle" || statuses[0].AgentType != "reviewer" {
		t.Errorf("agent-a latest activity mismatch: %+v", statuses[0])
	}
	if statuses[0].ActivityCount != 2 || statuses[0].PendingChanges != 1 {
		t.Errorf("agent-a counts = activity %d pending %d, want 2/1", statuses[0].ActivityCount, statuses[0].PendingChanges)
	}
	if statuses[1].ActivityCount != 1 || statuses[1].PendingChanges != 1 {
		t.Errorf("agent-b counts = activity %d pending %d, want 1/1", statuses[1].ActivityCount, statuses[1].PendingChanges)
	}
	if !statuses[0].LastActivity.Equal(base) || !statuses[1].LastActivity.Equal(base) {
		t.Errorf("last activity = %v/%v, want %v", statuses[0].LastActivity, statuses[1].LastActivity, base)
	}

	status, err := missionStore.GetAgentStatus("agent-a")
	if err != nil {
		t.Fatalf("get agent status: %v", err)
	}
	if status.CurrentAction != "a-latest" {
		t.Errorf("GetAgentStatus action = %q, want a-latest", status.CurrentAction)
	}
}
